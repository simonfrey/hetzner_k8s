package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

const article = "Bees can count to four and remember faces. Researchers trained them with sugar water for several weeks. "

func TestFirstLink(t *testing.T) {
	for text, want := range map[string]string{
		"https://a.example/x.":                                   "https://a.example/x",
		"see (https://a.example/x), ok https://b.example":        "https://a.example/x",
		"[t](https://a.example/w_(x)) https://b.example":         "https://a.example/w_%28x%29",
		"[t](https://a.example/w_%28x%29)":                       "https://a.example/w_%28x%29",
		"`https://code.example` [i](/item/5) https://b.example/": "https://b.example/",
		"nothing": "", "mailto:a@b.example": "",
	} {
		if got := firstLink(text); got != want {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
	for _, s := range []string{"http://user:pw@a.example/", "http://own.example/x"} {
		if previewable(s, "own.example") != "" {
			t.Error(s)
		}
	}
}

func testPNG(w, h int) []byte {
	var b bytes.Buffer
	png.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h)))
	return b.Bytes()
}

// site is a small website plus a fake noirdoc.
type site struct {
	*httptest.Server
	asked    []string // models
	prompt   string
	provider string
	fail     map[string]int
	answer   string
}

func newSite(t *testing.T) *site {
	s := &site{provider: "ionos", fail: map[string]int{}, answer: "**Bees** can count."}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		head := `<html lang="de-DE"><head><title>Bees</title><meta name="description" content="A description of the page about bees that count"><meta property="og:image" content="/pic.png"></head><body><nav>MENU</nav>`
		switch r.URL.Path {
		case "/v1/chat/completions":
			var q struct {
				Model    string
				Messages []struct{ Content string }
			}
			json.NewDecoder(r.Body).Decode(&q)
			s.asked = append(s.asked, q.Model)
			s.prompt = q.Messages[1].Content
			if r.Header.Get("Authorization") != "Bearer test" {
				w.WriteHeader(401)
				return
			}
			w.Header().Set("X-Noirdoc-Provider", s.provider)
			if c := s.fail[q.Model]; c != 0 {
				w.WriteHeader(c)
				return
			}
			w.Write(mustJSON(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": s.answer}}}}))
		case "/long":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, head+"<article>"+strings.Repeat(article, 200)+"<script>EVIL</script></article>")
		case "/short":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, head+"few words")
		case "/js":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, `<title>App</title><body><script>alert(1); document.body.innerHTML = '<main>`+strings.Repeat(article, 6)+`</main>'</script>`)
		case "/pic.png":
			w.Write(testPNG(1200, 600))
		case "/icon.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(testPNG(16, 16))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func previewSetup(t *testing.T) (*env2, *site, int64, func(string) Preview) {
	e, s := setup(t), newSite(t)
	e.a.fetch = s.Client()
	e.a.llm.base, e.a.llm.key = s.URL+"/v1", "test"
	run := func(link string) Preview {
		t.Helper()
		for {
			var l string
			if e.a.st.db.QueryRow(`SELECT url FROM previews WHERE done=0`).Scan(&l) != nil {
				break
			}
			if err := e.a.makePreview(context.Background(), l); err != nil {
				t.Fatal(err)
			}
		}
		var ps []Preview
		e.form("GET", "/previews.json", "", 200, &ps)
		for _, p := range ps {
			if p.URL == link {
				return p
			}
		}
		return Preview{}
	}
	return e, s, e.newList(), run
}

func TestPreviews(t *testing.T) {
	e, s, l, run := previewSetup(t)
	x := e.add(l, "read "+s.URL+"/long today", 0)
	got := run(s.URL + "/long")
	if got.Summary != "Bees can count." || got.Title != "Bees" || got.Image == "" || got.Rev == 0 {
		t.Fatalf("%+v", got)
	}
	if strings.Contains(s.prompt, "EVIL") || strings.Contains(s.prompt, "MENU") || strings.Contains(s.prompt, s.URL) || len(s.prompt) > maxText+500 || !strings.Contains(s.prompt, `"de"`) {
		t.Fatal(len(s.prompt), s.prompt[:300])
	}
	r := httptest.NewRequest("GET", "/previews/"+got.Image, nil)
	r.Header.Set("X-Client-Token", e.tok)
	w := e.do(r, 200, nil)
	im, kind, err := image.Decode(w.Body)
	if err != nil || kind != "jpeg" || im.Bounds().Dx() != 480 || im.Bounds().Dy() != 240 {
		t.Fatal(kind, err)
	}
	e.form("GET", "/previews/none", "", 404, nil)
	var c changes
	e.form("GET", "/changes.json?since="+p(x.Rev), "", 200, &c)
	if c.Rev < got.Rev || len(c.Tasks) != 0 {
		t.Fatal("a preview must raise rev but not change items", c)
	}

	// The description is used without asking a model if there is little text.
	e.add(l, s.URL+"/short", 0)
	n := len(s.asked)
	if got := run(s.URL + "/short"); !strings.HasPrefix(got.Summary, "A description") || len(s.asked) != n {
		t.Fatalf("%+v", got)
	}
	// A page that is gone leaves an empty entry and is not tried again.
	e.add(l, s.URL+"/gone", 0)
	if got := run(s.URL + "/gone"); got.Rev == 0 || got.Summary+got.Image != "" {
		t.Fatalf("%+v", got)
	}

	// Editing: only a different link counts. Titles change the text, not the link.
	count := func() (n int) { e.a.st.db.QueryRow(`SELECT count(*) FROM previews`).Scan(&n); return }
	before := count()
	e.form("PUT", "/checklists/"+p(l)+"/tasks/"+p(x.ID), "task[content]=[a]("+s.URL+"/long)", 200, nil)
	if count() != before {
		t.Fatal("looked up again")
	}
	e.form("PUT", "/checklists/"+p(l)+"/tasks/"+p(x.ID), "task[content]="+s.URL+"/long?2", 200, nil)
	if count() != before+1 {
		t.Fatal("new link not looked up")
	}
	run("")

	// On request: complete ones are skipped, a single one is done again.
	var q struct{ Queued int }
	e.form("POST", "/checklists/"+p(l)+"/previews", "", 200, &q)
	if q.Queued != 1 { // gone; short has a picture and a description
		t.Fatal(q)
	}
	run("")
	e.form("POST", "/checklists/"+p(l)+"/previews", "task_ids="+p(x.ID), 200, &q)
	s.answer = ""
	if got := run(s.URL + "/long?2"); q.Queued != 1 || got.Summary != "Bees can count." { // the old one stays
		t.Fatal(q, got)
	}

	s.answer = "NONE" // the description is better than nothing
	e.add(l, s.URL+"/long?3", 0)
	if got := run(s.URL + "/long?3"); !strings.HasPrefix(got.Summary, "A description") {
		t.Fatalf("%+v", got)
	}

	// Links nobody has any more are forgotten, with their picture.
	e.a.st.db.Exec(`UPDATE previews SET created_at=1`)
	if err := e.a.daily(context.Background()); err != nil {
		t.Fatal(err)
	}
	keys, _ := e.a.blobs.List(context.Background(), "previews/")
	if count() != 4 || len(keys) != 3 {
		t.Fatal(count(), keys)
	}
}

func TestSummaryLimits(t *testing.T) {
	e, s, _, _ := previewSetup(t)
	pg := &page{title: "t", text: strings.Repeat(article, 10)}
	ask := func() (string, error) { return e.a.summarize(context.Background(), pg) }

	s.fail[e.a.llm.models[0]] = 503
	if got, err := ask(); err != nil || got == "" || len(s.asked) != 2 || s.asked[1] != e.a.llm.models[1] {
		t.Fatal(got, err, s.asked)
	}
	e.a.llm.perDay = 2
	if _, err := ask(); err != nil {
		t.Fatal(err)
	}
	if _, err := ask(); err == nil {
		t.Fatal("no daily limit")
	}
	e.a.llm.perDay = 100

	// Not from Germany: the answer is dropped and nothing is asked any more.
	for _, who := range []string{"azure", ""} {
		s.provider, e.a.llm.off = who, false
		n := len(s.asked)
		got, err := ask()
		if got2, _ := ask(); err == nil || got+got2 != "" || len(s.asked) != n+2 { // first model fails, second answers
			t.Fatal(who, got, err, len(s.asked)-n)
		}
	}
	e.a.llm.key, e.a.llm.off = "", false
	n := len(s.asked)
	if got, err := ask(); got != "" || err != nil || len(s.asked) != n {
		t.Fatal(got, err)
	}
}

func TestPictures(t *testing.T) {
	for _, c := range []struct {
		b  []byte
		ok bool
	}{{testPNG(99, 500), false}, {testPNG(100, 100), true}, {testPNG(5000, 3000), false}, {[]byte("<svg/>"), false}} {
		if _, err := shrink(c.b, 100); (err == nil) != c.ok {
			t.Error(len(c.b), err)
		}
	}
}

func TestProxy(t *testing.T) {
	inside := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("reached") }))
	defer inside.Close()
	px := httptest.NewServer(proxy(newFetcher()))
	defer px.Close()
	pu, _ := url.Parse(px.URL)
	c := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}
	for _, u := range []string{inside.URL, "http://" + inside.Listener.Addr().String(), "http://localhost:9222/json", "http://169.254.169.254/"} {
		res, err := c.Get(u)
		if err == nil {
			res.Body.Close()
			if res.StatusCode != 502 {
				t.Error(u, res.StatusCode)
			}
		}
	}
	if res, err := http.Get(px.URL + "/x"); err != nil || res.StatusCode != 400 {
		t.Error("answers as a website")
	}
}

// Needs a Chrome started like the one in gitops/apps/lists/chrome.yaml, but
// without --proxy-server: CHROME_TEST_ADDR=127.0.0.1:9333.
func TestChrome(t *testing.T) {
	addr := os.Getenv("CHROME_TEST_ADDR")
	if addr == "" {
		t.Skip("CHROME_TEST_ADDR is not set")
	}
	e, s, l, run := previewSetup(t)
	e.a.chrome = addr
	e.add(l, s.URL+"/js", 0)
	at := time.Now()
	got := run(s.URL + "/js")
	if got.Summary == "" || got.Image == "" || got.Title != "App" || !strings.Contains(s.prompt, "Bees can count") {
		t.Fatalf("%+v", got)
	}
	t.Log(time.Since(at))
	e.add(l, s.URL+"/gone", 0)
	if got := run(s.URL + "/gone"); got.Image != "" {
		t.Fatal("picture of an error page")
	}
	c, err := dialChrome(context.Background(), addr)
	if err != nil {
		t.Fatal(err)
	}
	var ts struct{ TargetInfos []struct{ URL string } }
	if err := c.call("Target.getTargets", nil, &ts); err != nil {
		t.Fatal(err)
	}
	for _, x := range ts.TargetInfos {
		if strings.HasPrefix(x.URL, s.URL) {
			t.Error("still open: " + x.URL)
		}
	}
}
