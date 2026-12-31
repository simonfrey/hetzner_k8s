package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func ask(t *testing.T, a *App, body string, code int) (out []readerDoc) {
	t.Helper()
	w := httptest.NewRecorder()
	a.reader().ServeHTTP(w, httptest.NewRequest("POST", "/read", strings.NewReader(body)))
	if w.Code != code {
		t.Fatalf("%s: %d", body, w.Code)
	}
	if code == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func TestPageText(t *testing.T) {
	doc, _ := html.Parse(strings.NewReader(`<head><title>T</title></head><body><nav>MENU</nav><h1>Big  title</h1><p>One <b>two</b>, <a href="/x?a=1">a link</a>.</p>
<ul><li>first</li><li>second <a href="#top">up</a></li></ul><pre><code>if x:
    run()</code></pre><table><tr><th>A</th><th>B</th></tr><tr><td>1</td><td>2</td></tr></table><a href="javascript:alert(1)">click</a><script>EVIL</script></body>`))
	base, _ := url.Parse("https://a.example/dir/")
	want := "# Big title\nOne two, [a link](https://a.example/x?a=1).\n- first\n- second up\n```\nif x:\n    run()\n```\nA | B\n1 | 2\nclick"
	if got := pageText(doc, base); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestReader(t *testing.T) {
	e, s, _, _ := previewSetup(t)
	raw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, "a\n  b\n")
	}))
	defer raw.Close()
	d := ask(t, e.a, `{"urls":["`+s.URL+`/long","`+s.URL+`/gone","`+raw.URL+`/f.txt","file:///etc/passwd","`+s.URL+`/short"]}`, 200)
	if len(d) != 5 || !strings.HasPrefix(d[0].Text, "Bees\n\nBees can count") || strings.Contains(d[0].Text, "EVIL") || len(d[0].Text) < 15000 || d[0].Meta["source"] != s.URL+"/long" {
		t.Fatalf("%+v", d)
	}
	if !strings.Contains(d[1].Text, "could not be read") || d[2].Text != "a\n  b\n" || !strings.Contains(d[3].Text, "not a web address") || !strings.Contains(d[4].Text, "few words") {
		t.Fatalf("%+v", d[1:])
	}
	for _, b := range []string{``, `{}`, `{"urls":[]}`} {
		ask(t, e.a, b, 400)
	}
	// Nothing in the cluster, and the public port does not have it.
	e.a.fetch = newFetcher()
	if d := ask(t, e.a, `{"urls":["`+s.URL+`/long"]}`, 200); strings.Contains(d[0].Text, "Bees") {
		t.Fatal("reads private addresses")
	}
	w := httptest.NewRecorder()
	e.a.handler().ServeHTTP(w, httptest.NewRequest("POST", "/read", strings.NewReader(`{"urls":["https://a.example"]}`)))
	if w.Code == 200 {
		t.Fatal("the reader is public")
	}
}

func TestReaderChrome(t *testing.T) {
	addr := os.Getenv("CHROME_TEST_ADDR")
	if addr == "" {
		t.Skip("CHROME_TEST_ADDR is not set")
	}
	e, s, _, _ := previewSetup(t)
	e.a.chrome = addr
	d := ask(t, e.a, `{"urls":["`+s.URL+`/js","`+s.URL+`/gone"]}`, 200)
	if !strings.HasPrefix(d[0].Text, "App\n\nBees can count") || !strings.Contains(d[1].Text, "could not be read") {
		t.Fatalf("%+v", d)
	}
}
