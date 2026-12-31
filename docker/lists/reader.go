package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// The reader gives the text of web pages to other apps in the cluster, so that
// they need no Chrome of their own. It speaks the "external web loader" protocol
// of Open WebUI: POST {"urls": [...]}, answered with one document per address.
//
// It has no login. Only LISTS_READER_ADDR serves it, never the public port, and
// a network policy decides who gets there (gitops/apps/lists/chrome.yaml).

const maxReader = 100000 // characters per page

type readerDoc struct {
	Text string            `json:"page_content"`
	Meta map[string]string `json:"metadata"`
}

func (a *App) reader() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /read", func(w http.ResponseWriter, r *http.Request) {
		var q struct{ URLs []string }
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&q); err != nil || len(q.URLs) == 0 || len(q.URLs) > 20 {
			http.Error(w, "expected 1 to 20 urls", 400)
			return
		}
		out := []readerDoc{}
		for _, link := range q.URLs {
			d := readerDoc{Meta: map[string]string{"source": link}}
			c, cancel := context.WithTimeout(r.Context(), 75*time.Second)
			title, text, err := a.readLink(c, link)
			cancel()
			if err != nil {
				// As text, because Open WebUI hides errors from the model.
				if u, e := url.Parse(link); e == nil {
					log.Printf("reader: page on %s: %v", siteOf(u), err)
				}
				text = "This page could not be read: " + err.Error()
			} else if title != "" {
				d.Meta["title"] = title
				text = title + "\n\n" + text
			}
			d.Text = text
			out = append(out, d)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	})
	return mux
}

// readLink reads the page itself and asks Chrome only if there is hardly any
// text without scripts, or if the server does not answer programs.
func (a *App) readLink(ctx context.Context, link string) (title, text string, err error) {
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return "", "", errors.New("not a web address")
	}
	p, err := a.loadPage(ctx, link)
	if err == nil {
		title, text = p.title, p.plain
		if p.doc != nil {
			text = pageText(p.doc, p.base)
		}
		if text != "" && (p.final || len(text) >= enoughText) {
			return title, shorten(text, maxReader), nil
		}
		if p.final {
			return title, "", errors.New("there is no text at this address")
		}
	}
	if a.chrome != "" {
		select { // one page at a time, Chrome has little memory
		case a.reading <- struct{}{}:
			defer func() { <-a.reading }()
		case <-ctx.Done():
			return "", "", ctx.Err()
		}
		c, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		b, _, berr := a.browse(c, link)
		if berr == nil {
			if t := pageText(b.doc, b.base); len(t) > len(text) {
				title, text = b.title, t
			}
			err = nil
		} else if err == nil && text == "" {
			err = berr
		}
	}
	if err == nil && text == "" {
		err = errors.New("the page has no text")
	}
	return title, shorten(text, maxReader), err
}

var readerSkip = map[atom.Atom]bool{atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Template: true, atom.Svg: true, atom.Nav: true,
	atom.Footer: true, atom.Aside: true, atom.Iframe: true, atom.Button: true, atom.Select: true, atom.Dialog: true, atom.Head: true}

var readerBlock = map[atom.Atom]bool{atom.P: true, atom.Div: true, atom.Section: true, atom.Article: true, atom.Main: true, atom.Header: true,
	atom.Ul: true, atom.Ol: true, atom.Li: true, atom.Dl: true, atom.Dt: true, atom.Dd: true, atom.Table: true, atom.Tr: true, atom.Blockquote: true,
	atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true, atom.Figure: true, atom.Form: true, atom.Br: true, atom.Hr: true}

var readerMark = map[atom.Atom]string{atom.H1: "# ", atom.H2: "## ", atom.H3: "### ", atom.H4: "#### ", atom.H5: "##### ", atom.H6: "###### ", atom.Li: "- "}

// pageText is the text of a page with its headings, lists, code and links.
// Unlike the text for summaries it keeps the lines, which matters for code.
func pageText(doc *html.Node, base *url.URL) string {
	root := doc
	for _, k := range []atom.Atom{atom.Article, atom.Main} {
		// Several articles are an overview, which is wanted as a whole.
		if ns := nodes(doc, k); len(ns) == 1 && len(render(ns[0], base)) >= 1000 {
			root = ns[0]
			break
		}
	}
	return render(root, base)
}

func nodes(n *html.Node, k atom.Atom) (out []*html.Node) {
	if n.Type == html.ElementNode && n.DataAtom == k {
		out = append(out, n)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		out = append(out, nodes(c, k)...)
	}
	return out
}

func render(root *html.Node, base *url.URL) string {
	var b strings.Builder
	space, line := false, true // a space is due; at the start of a line
	newline := func() {
		if !line {
			b.WriteByte('\n')
		}
		space, line = false, true
	}
	write := func(s string) {
		if space && !line {
			b.WriteByte(' ')
		}
		b.WriteString(s)
		space, line = false, false
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if b.Len() > maxReader*4 {
			return
		}
		if n.Type == html.TextNode {
			s := strings.ToValidUTF8(n.Data, "")
			f := strings.Fields(s)
			if len(f) == 0 {
				space = space || s != ""
				return
			}
			space = space || strings.TrimLeft(s, " \t\r\n") != s
			write(strings.Join(f, " "))
			space = strings.TrimRight(s, " \t\r\n") != s
			return
		}
		if n.Type == html.ElementNode {
			if readerSkip[n.DataAtom] {
				return
			}
			switch n.DataAtom {
			case atom.Pre:
				if s := strings.Trim(strings.ToValidUTF8(rawText(n), ""), "\r\n"); strings.TrimSpace(s) != "" {
					newline()
					b.WriteString("```\n" + s + "\n```\n")
					space, line = false, true
				}
				return
			case atom.A:
				if t := strings.Join(strings.Fields(rawText(n)), " "); t != "" && base != nil {
					if u, err := base.Parse(attr(n, "href")); err == nil && attr(n, "href") != "" && !strings.HasPrefix(attr(n, "href"), "#") &&
						(u.Scheme == "http" || u.Scheme == "https") {
						write("[" + t + "](" + u.String() + ")")
						return
					}
				}
			case atom.Td, atom.Th:
				if !line {
					write(" | ")
				}
			}
		}
		block := n.Type == html.ElementNode && readerBlock[n.DataAtom]
		if block {
			newline()
			if m := readerMark[n.DataAtom]; m != "" {
				b.WriteString(m)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if block {
			newline()
		}
	}
	walk(root)
	return strings.TrimSpace(b.String())
}

func rawText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		if n.Type == html.ElementNode {
			if n.DataAtom == atom.Script || n.DataAtom == atom.Style || n.DataAtom == atom.Svg {
				return
			}
			if n.DataAtom == atom.Br {
				b.WriteByte('\n')
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}
