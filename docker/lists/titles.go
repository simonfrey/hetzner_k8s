package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

// Items that are only an address become [title of the page](address).

var reBareURL = regexp.MustCompile(`^https?://\S+$`)

type titleJob struct {
	id   int64
	text string
}

// wantTitle puts an item in the queue. The queue is only in memory: what gets
// lost in a restart keeps its address and can be asked for again.
func (a *App) wantTitle(id int64, text, ownHost string) bool {
	u, err := url.Parse(text)
	if len(text) > 2000 || !reBareURL.MatchString(text) || err != nil || u.Host == "" || u.Host == ownHost || u.User != nil {
		return false
	}
	select {
	case a.titles <- titleJob{id, text}:
		return true
	default:
		return false
	}
}

func (a *App) titleLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-a.titles:
			if err := a.addTitle(ctx, j); err != nil {
				log.Printf("title for item %d: %v", j.id, err)
			}
		}
	}
}

func (a *App) addTitle(ctx context.Context, j titleJob) error {
	unchanged := func(q querier) (list int64, err error) {
		err = q.QueryRow(`SELECT list_id FROM tasks WHERE id=? AND content=? AND deleted_at=0`, j.id, j.text).Scan(&list)
		return
	}
	if _, err := unchanged(a.st.db); err != nil {
		return ignoreNoRows(err)
	}
	title, err := pageTitle(ctx, a.fetch, j.text)
	if err != nil {
		return err
	}
	err = a.st.tx(func(tx *sql.Tx) error {
		list, err := unchanged(tx) // it may have been edited in the meantime
		if err != nil {
			return ignoreNoRows(err)
		}
		text := "[" + title + "](" + strings.NewReplacer("(", "%28", ")", "%29").Replace(j.text) + ")"
		return a.st.updateTask(tx, list, j.id, taskFields{content: &text})
	})
	if err == nil {
		a.notify()
	}
	return err
}

func ignoreNoRows(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

// newFetcher returns a client for addresses that others have chosen. It reaches
// only web servers on the internet, never anything inside the cluster. The check
// is on the address that is really dialled, so DNS and redirects cannot get
// around it.
func newFetcher() *http.Client {
	d := &net.Dialer{Timeout: 8 * time.Second, Control: func(_, addr string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(addr)
		if err != nil {
			return err
		}
		if !publicAddr(ap.Addr()) || (ap.Port() != 80 && ap.Port() != 443) {
			return errors.New("this address is not allowed")
		}
		return nil
	}}
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: &http.Transport{DialContext: d.DialContext, DisableKeepAlives: true, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 8 * time.Second, MaxResponseHeaderBytes: 1 << 18},
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) > 6 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
}

var notPublic = func() (out []netip.Prefix) {
	for _, s := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "198.18.0.0/15", "240.0.0.0/4",
		"64:ff9b::/96", "64:ff9b:1::/48", "2001::/32", "2002::/16", "fec0::/10"} { // the IPv6 ones can hide an IPv4 address
		out = append(out, netip.MustParsePrefix(s))
	}
	return
}()

func publicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, p := range notPublic {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

func pageTitle(ctx context.Context, c *http.Client, address string) (string, error) {
	u, err := url.Parse(address)
	if err != nil {
		return "", err
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	// YouTube shows a consent page instead of the video, but has an API for titles.
	video := isVideo(u)
	if video {
		address = oembed(address)
	}
	r, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return "", err
	}
	r.Header.Set("User-Agent", "Mozilla/5.0 (compatible; LinkTitle/1.0)")
	r.Header.Set("Accept", "text/html,application/xhtml+xml,application/json;q=0.5")
	r.Header.Set("Accept-Language", "en,de;q=0.7")
	res, err := c.Do(r)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) { // without the address, which may be private
			err = ue.Err
		}
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", fmt.Errorf("the page answered %d", res.StatusCode)
	}
	body := io.LimitReader(res.Body, 2<<20)
	title := ""
	if video {
		var v struct{ Title string }
		if err := json.NewDecoder(body).Decode(&v); err != nil {
			return "", err
		}
		title = v.Title
	} else {
		ct := res.Header.Get("Content-Type")
		if mt, _, _ := mime.ParseMediaType(ct); mt != "text/html" && mt != "application/xhtml+xml" {
			return "", errors.New("not a web page")
		}
		if body, err = charset.NewReader(body, ct); err != nil {
			return "", err
		}
		title = htmlTitle(body)
	}
	title = cleanTitle(title)
	final := strings.ToLower(res.Request.URL.Hostname())
	for _, p := range []string{"consent.", "accounts.", "login.", "signin."} {
		if strings.HasPrefix(final, p) && !strings.HasPrefix(host, p) {
			return "", errors.New("the page wants a login or consent")
		}
	}
	low := strings.ToLower(title)
	// Only the name of the site, for one page of it: "Reddit".
	siteOnly := len(u.Path) > 1 && slices.Contains(strings.Split(host, "."), low)
	if low == "" || low == host || low == "www."+host || siteOnly || reWall.MatchString(low) {
		return "", errors.New("the page has no useful title")
	}
	return title, nil
}

// Titles of pages that are shown to programs instead of the real one.
var reWall = regexp.MustCompile(`^(just a moment|attention required|access denied|access to this page|robot check|are you a robot|security check|verify you|checking your browser|before you continue|one moment, please|403 |404 |forbidden|not found|page not found|error|untitled|log ?in$|sign ?in$)|please wait|are not a robot|human verification`)

// htmlTitle prefers og:title, which usually leaves out the name of the site.
func htmlTitle(r io.Reader) string {
	z := html.NewTokenizer(r)
	title := ""
	for {
		switch z.Next() {
		case html.ErrorToken:
			return title
		case html.StartTagToken, html.SelfClosingTagToken:
			t := z.Token()
			switch t.Data {
			case "title":
				if title == "" && z.Next() == html.TextToken {
					title = z.Token().Data
				}
			case "meta":
				at := map[string]string{}
				for _, x := range t.Attr {
					at[x.Key] = x.Val
				}
				if (at["property"] == "og:title" || at["name"] == "og:title") && strings.TrimSpace(at["content"]) != "" {
					return at["content"]
				}
			case "body":
				if title != "" {
					return title
				}
			}
		}
	}
}

var reSmartMark = regexp.MustCompile(`(^|\s)[#^]+(\S)`)

// cleanTitle makes a title safe inside [title](address): no brackets, and
// nothing that would be read as a tag or date when the item is edited.
func cleanTitle(s string) string {
	s = strings.Join(strings.Fields(strings.ToValidUTF8(s, "")), " ")
	s = strings.NewReplacer("[", "(", "]", ")").Replace(s)
	s = reSmartMark.ReplaceAllString(s, "$1$2")
	if r := []rune(s); len(r) > 200 {
		s = strings.TrimSpace(string(r[:200])) + "…"
	}
	return s
}

// postTitles looks up the titles of all bare addresses in a list, or only of
// the items in task_ids and those below them.
func (a *App) postTitles(q *req) (any, error) {
	l, err := a.readable(q)
	if err != nil {
		return nil, err
	}
	cond, err := below(q)
	if err != nil {
		return nil, err
	}
	rows, err := a.st.db.Query(`SELECT id,content FROM tasks WHERE list_id=? AND deleted_at=0 AND status=0 AND content LIKE 'http%'`+cond+` ORDER BY parent_id,ord`, l.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id int64
		var text string
		if err := rows.Scan(&id, &text); err != nil {
			return nil, err
		}
		if a.wantTitle(id, text, q.r.Host) {
			n++
		}
	}
	return map[string]int{"queued": n}, rows.Err()
}

// below limits a query on tasks to the items in task_ids and those below them.
func below(q *req) (string, error) {
	v := q.p.str("task_ids")
	if v == nil {
		return "", nil
	}
	ids, err := parseIDs(*v)
	if err != nil || len(ids) == 0 {
		return "", badRequest("task_ids must be item ids")
	}
	return ` AND id IN (WITH RECURSIVE sub(id) AS (SELECT id FROM tasks WHERE id IN (` + joinIDs(ids) + `) UNION SELECT t.id FROM tasks t JOIN sub ON t.parent_id=sub.id) SELECT id FROM sub)`, nil
}

func isVideo(u *url.URL) bool {
	host := siteOf(u)
	return host == "youtu.be" || (strings.TrimPrefix(host, "m.") == "youtube.com" && (u.Path == "/watch" || u.Path == "/playlist" || strings.HasPrefix(u.Path, "/shorts/")))
}

func oembed(address string) string {
	return "https://www.youtube.com/oembed?format=json&url=" + url.QueryEscape(address)
}

func videoPage(r io.Reader) (*page, error) {
	var v struct {
		Title     string
		Thumbnail string `json:"thumbnail_url"`
	}
	if err := json.NewDecoder(io.LimitReader(r, 1<<20)).Decode(&v); err != nil {
		return nil, err
	}
	return &page{title: cleanTitle(v.Title), image: v.Thumbnail, final: true}, nil
}
