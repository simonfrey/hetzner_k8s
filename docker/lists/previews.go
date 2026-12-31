package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
)

// The first link of an item gets a card: picture, short summary, name of the
// site. Previews are stored per address and never change the item. The table
// is also the queue: rows with done=0 are still to be looked up.

type Preview struct {
	URL     string `json:"url"`
	Title   string `json:"title"`
	Site    string `json:"site"`
	Summary string `json:"summary"`
	Image   string `json:"image"` // shown at /previews/IMAGE
	Rev     int64  `json:"rev"`
}

// Same rule as firstLink in web/app.js.
var reFirstLink = regexp.MustCompile("`[^`]+`" + `|\[[^\]]+\]\((https?://(?:[^\s()]|\([^\s()]*\))+)\)|(https?://[^\s<>]*[^\s<>.,:;!?"')\]])`)

func firstLink(text string) string {
	for _, m := range reFirstLink.FindAllStringSubmatch(text, -1) {
		if l := m[1] + m[2]; l != "" {
			return strings.NewReplacer("(", "%28", ")", "%29").Replace(l) // as addTitle writes it
		}
	}
	return ""
}

// previewable returns the address to look up for a text, or "".
func previewable(text, ownHost string) string {
	l := firstLink(text)
	u, err := url.Parse(l)
	if l == "" || len(l) > 2000 || err != nil || u.Host == "" || u.Host == ownHost || u.User != nil {
		return ""
	}
	return l
}

// wantPreview queues the first link of a text unless it was looked up before.
func (a *App) wantPreview(text, ownHost string) {
	l := previewable(text, ownHost)
	if l == "" {
		return
	}
	if _, err := a.st.db.Exec(`INSERT OR IGNORE INTO previews(url,created_at) VALUES(?,?)`, l, now()); err != nil {
		log.Printf("preview: %v", err)
	}
	a.wakePreviews()
}

func (a *App) wakePreviews() {
	select {
	case a.previews <- struct{}{}:
	default:
	}
}

// previewLoop works on one link at a time, which keeps memory use low.
func (a *App) previewLoop(ctx context.Context) {
	for {
		var link string
		err := a.st.db.QueryRowContext(ctx, `SELECT url FROM previews WHERE done=0 ORDER BY rowid DESC LIMIT 1`).Scan(&link)
		if err == nil {
			c, cancel := context.WithTimeout(ctx, 3*time.Minute)
			err = a.makePreview(c, link)
			cancel()
			if err == nil {
				continue
			}
		}
		if ctx.Err() != nil {
			return
		}
		if err != sql.ErrNoRows {
			log.Printf("preview: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-a.previews:
		case <-time.After(time.Minute):
		}
	}
}

// makePreview looks up one link and stores what was found, even if that is
// nothing. An error means that storing failed and the link stays in the queue.
func (a *App) makePreview(ctx context.Context, link string) error {
	p, img := a.lookUp(ctx, link)
	if ctx.Err() == context.Canceled { // shutting down
		return ctx.Err()
	}
	if img != nil && a.blobs != nil {
		key := randomToken()
		if err := a.blobs.Put(ctx, "previews/"+key, bytes.NewReader(img), int64(len(img)), "image/jpeg"); err != nil {
			log.Printf("preview picture: %v", err)
		} else {
			p.Image = key
		}
	}
	err := a.st.tx(func(tx *sql.Tx) error {
		rev, err := nextRev(tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO orphans SELECT 'previews/'||image FROM previews WHERE url=? AND image<>'' AND ?<>''`, link, p.Image); err != nil {
			return err
		}
		// What an earlier try has found stays if this one found nothing.
		_, err = tx.Exec(`UPDATE previews SET title=ifnull(nullif(?,''),title),site=?,summary=ifnull(nullif(?,''),summary),image=ifnull(nullif(?,''),image),rev=?,done=1 WHERE url=?`,
			p.Title, p.Site, p.Summary, p.Image, rev, link)
		return err
	})
	if err == nil {
		a.notify()
	}
	return err
}

// lookUp collects title, summary and picture. It first reads the page itself
// and asks Chrome only for what is missing.
func (a *App) lookUp(ctx context.Context, link string) (*Preview, []byte) {
	u, err := url.Parse(link)
	if err != nil {
		return &Preview{URL: link}, nil
	}
	p := &Preview{URL: link, Site: siteOf(u)}
	note := func(what string, err error) { log.Printf("preview of a page on %s: %s: %v", p.Site, what, err) }
	pg, err := a.loadPage(ctx, link)
	if err != nil {
		note("page", err)
		pg = &page{}
	}
	pic := pg.picture
	if pic == nil && pg.image != "" {
		if pic, err = a.loadPicture(ctx, pg.image); err != nil {
			note("picture", err)
		}
	}
	if a.chrome != "" && !pg.final && (pic == nil || len(pg.text) < enoughText) {
		c, cancel := context.WithTimeout(ctx, 60*time.Second)
		b, shot, err := a.browse(c, link)
		cancel()
		if err != nil {
			note("browser", err)
		} else {
			if len(b.text) > len(pg.text) {
				pg.text, pg.lang = b.text, b.lang
			}
			if pg.title == "" {
				pg.title = b.title
			}
			if pg.about == "" {
				pg.about = b.about
			}
			if pic == nil && b.image != "" {
				pic, _ = a.loadPicture(ctx, b.image)
			}
			if pic == nil {
				if pic, err = shrink(shot, 0); err != nil {
					note("screenshot", err)
				}
			}
		}
	}
	p.Title = pg.title
	if len(pg.text) >= enoughText {
		if p.Summary, err = a.summarize(ctx, pg); err != nil {
			note("summary", err)
		}
		if err != nil || a.llm.key == "" || a.llm.off { // left empty, so that fp tries again
			return p, pic
		}
	}
	if p.Summary == "" && len(pg.about) >= 40 {
		p.Summary = shorten(pg.about, 300)
	}
	return p, pic
}

func siteOf(u *url.URL) string { return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.") }

// ---------- reading a page ----------

const (
	enoughText = 400   // bytes; less is a menu or a cookie notice
	maxText    = 10000 // characters for the summary, about 3,000 tokens
)

type page struct {
	title, about, image, text string
	lang                      string // as the page declares it, e.g. de
	picture                   []byte // the link is a picture itself
	final                     bool   // Chrome would not find more

	// For the reader only.
	doc   *html.Node
	base  *url.URL
	plain string // a text file
}

func (a *App) get(ctx context.Context, address, accept string) (*http.Response, error) {
	r, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return nil, err
	}
	r.Header.Set("User-Agent", "Mozilla/5.0 (compatible; LinkTitle/1.0)")
	r.Header.Set("Accept", accept)
	r.Header.Set("Accept-Language", "en,de;q=0.7")
	res, err := a.fetch.Do(r)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) { // without the address, which may be private
			err = ue.Err
		}
		return nil, err
	}
	if res.StatusCode != 200 {
		res.Body.Close()
		return nil, fmt.Errorf("the server answered %d", res.StatusCode)
	}
	return res, nil
}

func (a *App) loadPage(ctx context.Context, link string) (*page, error) {
	u, err := url.Parse(link)
	if err != nil {
		return nil, err
	}
	if isVideo(u) { // the page itself is only a consent form
		res, err := a.get(ctx, oembed(link), "application/json")
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		return videoPage(res.Body)
	}
	res, err := a.get(ctx, link, "text/html,application/xhtml+xml,image/*;q=0.8,*/*;q=0.5")
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	ct := res.Header.Get("Content-Type")
	mt, _, _ := mime.ParseMediaType(ct)
	if strings.HasPrefix(mt, "image/") {
		pic, err := readPicture(res.Body, 0)
		return &page{picture: pic, final: true}, err
	}
	if mt != "text/html" && mt != "application/xhtml+xml" {
		p := &page{final: true} // a download
		if strings.HasPrefix(mt, "text/") || strings.HasSuffix(mt, "json") || strings.HasSuffix(mt, "xml") || strings.HasSuffix(mt, "yaml") {
			b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
			if err != nil {
				return nil, err
			}
			p.plain = strings.ToValidUTF8(string(b), "")
		}
		return p, nil
	}
	r, err := charset.NewReader(io.LimitReader(res.Body, 3<<20), ct)
	if err != nil {
		return nil, err
	}
	return readPage(r, u, res.Request.URL)
}

var reLang = regexp.MustCompile(`^[a-z]{2,3}$`)

// readPage takes the parts of a page that a card needs. asked is the address of
// the link, final the one it led to.
func readPage(r io.Reader, asked, final *url.URL) (*page, error) {
	doc, err := html.Parse(r)
	if err != nil {
		return nil, err
	}
	meta, title, lang := map[string]string{}, "", ""
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.DataAtom {
			case atom.Html:
				lang, _, _ = strings.Cut(strings.ToLower(attr(n, "lang")), "-")
			case atom.Title:
				if title == "" && n.FirstChild != nil && n.Namespace == "" {
					title = n.FirstChild.Data
				}
			case atom.Meta:
				k, v := attr(n, "property"), strings.TrimSpace(attr(n, "content"))
				if k == "" {
					k = attr(n, "name")
				}
				if k = strings.ToLower(k); meta[k] == "" {
					meta[k] = v
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	first := func(ks ...string) string {
		for _, k := range ks {
			if meta[k] != "" {
				return meta[k]
			}
		}
		return ""
	}
	t := cleanTitle(first("og:title", "twitter:title"))
	if t == "" {
		t = cleanTitle(title)
	}
	host, fh := siteOf(asked), siteOf(final)
	for _, p := range []string{"consent.", "accounts.", "login.", "signin."} {
		if strings.HasPrefix(fh, p) && !strings.HasPrefix(host, p) {
			return nil, errors.New("the page wants a login or consent")
		}
	}
	if reWall.MatchString(strings.ToLower(t)) {
		return nil, errors.New("the page is not shown to programs")
	}
	if !reLang.MatchString(lang) {
		lang = ""
	}
	p := &page{doc: doc, base: final, title: t, lang: lang, about: cleanTitle(first("og:description", "description", "twitter:description"))}
	if i := first("og:image:secure_url", "og:image", "og:image:url", "twitter:image", "twitter:image:src"); i != "" {
		if iu, err := final.Parse(i); err == nil && (iu.Scheme == "http" || iu.Scheme == "https") {
			p.image = iu.String()
		}
	}
	// The article if there is one, otherwise everything.
	for _, a := range []atom.Atom{atom.Article, atom.Main, atom.Body} {
		if s := longest(doc, a); len(s) > len(p.text) {
			if p.text = s; len(s) >= 1000 {
				break
			}
		}
	}
	return p, nil
}

func attr(n *html.Node, k string) string {
	for _, a := range n.Attr {
		if a.Key == k {
			return a.Val
		}
	}
	return ""
}

func longest(doc *html.Node, a atom.Atom) (best string) {
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.DataAtom == a {
			var b strings.Builder
			textOf(n, &b)
			if s := b.String(); len(s) > len(best) {
				best = s
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return shorten(best, maxText)
}

var skipTags = map[atom.Atom]bool{atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Template: true, atom.Svg: true, atom.Nav: true,
	atom.Header: true, atom.Footer: true, atom.Aside: true, atom.Form: true, atom.Iframe: true, atom.Button: true, atom.Select: true, atom.Dialog: true, atom.Head: true}

func textOf(n *html.Node, b *strings.Builder) {
	if b.Len() > maxText*6 || (n.Type == html.ElementNode && skipTags[n.DataAtom]) {
		return
	}
	if n.Type == html.TextNode {
		if s := strings.Join(strings.Fields(strings.ToValidUTF8(n.Data, "")), " "); s != "" {
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(s)
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		textOf(c, b)
	}
}

func shorten(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n])) + "…"
	}
	return s
}

// ---------- pictures ----------

func (a *App) loadPicture(ctx context.Context, address string) ([]byte, error) {
	res, err := a.get(ctx, address, "image/webp,image/jpeg,image/png,image/gif")
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	return readPicture(res.Body, 100)
}

func readPicture(r io.Reader, min int) ([]byte, error) {
	const max = 8 << 20
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if len(b) > max {
		return nil, errors.New("the picture is too large")
	}
	return shrink(b, min)
}

// shrink makes a small JPEG, which also drops everything that is not picture.
// Pictures with a side below min pixels are icons or trackers.
func shrink(b []byte, min int) ([]byte, error) {
	c, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	if c.Width < min || c.Height < min || c.Width < 1 || c.Height < 1 {
		return nil, errors.New("the picture is too small")
	}
	if c.Width*c.Height > 12e6 { // up to 4 bytes per pixel in memory
		return nil, errors.New("the picture has too many pixels")
	}
	src, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	if f := max(float64(w)/480, float64(h)/480); f > 1 {
		w, h = max(1, int(float64(w)/f)), max(1, int(float64(h)/f))
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Over, nil)
	var out bytes.Buffer
	err = jpeg.Encode(&out, dst, &jpeg.Options{Quality: 78})
	return out.Bytes(), err
}

// ---------- API ----------

// getPreviews is only for keys that may read all lists.
func (a *App) getPreviews(q *req) (any, error) {
	since, err := q.p.num("since")
	if err != nil {
		return nil, err
	}
	if since == nil {
		since = new(int64)
	}
	rows, err := a.st.db.Query(`SELECT url,title,site,summary,image,rev FROM previews WHERE rev>? ORDER BY rev`, *since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Preview{}
	for rows.Next() {
		p := &Preview{}
		if err := rows.Scan(&p.URL, &p.Title, &p.Site, &p.Summary, &p.Image, &p.Rev); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (a *App) getPreviewImage(q *req) (any, error) {
	var url string
	key := q.r.PathValue("image")
	err := a.st.db.QueryRow(`SELECT url FROM previews WHERE image=? AND image<>''`, key).Scan(&url)
	if err == sql.ErrNoRows || a.blobs == nil {
		return nil, errNotFound
	} else if err != nil {
		return nil, err
	}
	f, err := a.blobs.Get(q.r.Context(), "previews/"+key)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	q.w.Header().Set("Content-Type", "image/jpeg")
	q.w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	http.ServeContent(q.w, q.r, "", time.Time{}, f)
	return nil, nil
}

// postPreviews looks up the links of a list, or only of the items in task_ids
// and those below them. Complete previews are kept, except when asked for a
// single one.
func (a *App) postPreviews(q *req) (any, error) {
	l, err := a.readable(q)
	if err != nil {
		return nil, err
	}
	cond, err := below(q)
	if err != nil {
		return nil, err
	}
	links := map[string]bool{}
	rows, err := a.st.db.Query(`SELECT content FROM tasks WHERE list_id=? AND deleted_at=0 AND status=0 AND content LIKE '%http%'`+cond, l.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			rows.Close()
			return nil, err
		}
		if l := previewable(text, q.r.Host); l != "" {
			links[l] = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	n := int64(0)
	again := cond != "" && len(links) == 1
	err = a.st.tx(func(tx *sql.Tx) error {
		for l := range links {
			r, err := tx.Exec(`INSERT INTO previews(url,created_at) VALUES(?,?) ON CONFLICT(url) DO UPDATE SET done=0 WHERE ? OR summary='' OR image=''`, l, now(), again)
			if err != nil {
				return err
			}
			c, _ := r.RowsAffected()
			n += c
		}
		return nil
	})
	a.wakePreviews()
	return map[string]int64{"queued": n}, err
}

// dropPreviews forgets links that no item has any more, not even in the trash.
func (s *Store) dropPreviews() error {
	return s.tx(func(tx *sql.Tx) error {
		used := map[string]bool{}
		rows, err := tx.Query(`SELECT content FROM tasks WHERE content LIKE '%http%'`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var text string
			if err := rows.Scan(&text); err != nil {
				rows.Close()
				return err
			}
			used[firstLink(text)] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		var gone []string
		if rows, err = tx.Query(`SELECT url FROM previews WHERE created_at<?`, now()-86400); err != nil {
			return err
		}
		for rows.Next() {
			var l string
			if err := rows.Scan(&l); err != nil {
				rows.Close()
				return err
			}
			if !used[l] {
				gone = append(gone, l)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, l := range gone {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO orphans SELECT 'previews/'||image FROM previews WHERE url=? AND image<>''`, l); err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM previews WHERE url=?`, l); err != nil {
				return err
			}
		}
		return nil
	})
}
