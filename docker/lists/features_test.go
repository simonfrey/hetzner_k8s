package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
)

func TestTitles(t *testing.T) {
	e := setup(t)
	l := e.newList()
	pages := map[string]string{
		"/a":     `<html><head><title>Plain &amp; simple</title><meta property="og:title" content="A [new] page  about #go"></head>`,
		"/b":     `<title>Only title</title><body><svg><title>icon</title></svg>`,
		"/latin": "<title>Gr\xfc\xdfe</title>",
		"/wall":  `<title>Just a moment...</title>`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, ok := pages[r.URL.Path]
		if !ok {
			w.WriteHeader(404)
			s = "<title>Oops</title>"
		}
		ct := "text/html"
		if r.URL.Path == "/latin" {
			ct += "; charset=iso-8859-1"
		}
		w.Header().Set("Content-Type", ct)
		io.WriteString(w, s)
	}))
	defer srv.Close()
	run := func() (n int) {
		for len(e.a.titles) > 0 {
			e.a.addTitle(context.Background(), <-e.a.titles)
			n++
		}
		return
	}
	text := func(id int64) string {
		x, err := e.a.st.task(e.a.st.db, l, id)
		if err != nil {
			t.Fatal(err)
		}
		return x.Content
	}

	// The real client must refuse the test server, which is on this machine.
	x := e.add(l, srv.URL+"/a", 0)
	if run() != 1 || text(x.ID) != srv.URL+"/a" {
		t.Fatal("reached an address inside: " + text(x.ID))
	}
	e.a.fetch = srv.Client()
	for path, want := range map[string]string{
		"/a": "[A (new) page about go](" + srv.URL + "/a)", "/b": "[Only title](" + srv.URL + "/b)",
		"/latin?x=(1)": "[Grüße](" + srv.URL + "/latin?x=%281%29)", "/wall": srv.URL + "/wall", "/missing": srv.URL + "/missing",
	} {
		x := e.add(l, srv.URL+path, 0)
		if run(); text(x.ID) != want {
			t.Errorf("%s: %s", path, text(x.ID))
		}
	}
	e.add(l, "see "+srv.URL+"/a", 0)
	e.add(l, "http://user:pw@example.com/", 0)
	e.add(l, "http://example.com/own", 0) // the host of the test requests
	if n := run(); n != 0 {
		t.Fatalf("%d titles asked for", n)
	}

	// Edited before the title arrived: the edit stays.
	y := e.add(l, srv.URL+"/b", 0)
	e.form("PUT", "/checklists/"+p(l)+"/tasks/"+p(y.ID)+".json", "task[content]=mine", 200, nil)
	if run(); text(y.ID) != "mine" {
		t.Fatal(text(y.ID))
	}

	// On request: only below the given item, or the whole list.
	var r struct{ Queued int }
	base := "/checklists/" + p(l)
	e.form("POST", base+"/titles", "task_ids="+p(x.ID), 200, &r)
	if r.Queued != 1 || run() != 1 || !strings.HasPrefix(text(x.ID), "[A (new)") {
		t.Fatal(r, text(x.ID))
	}
	e.form("POST", base+"/titles", "", 200, &r)
	if r.Queued != 2 { // wall and missing
		t.Fatal(r)
	}
	e.form("POST", base+"/titles", "task_ids=", 400, nil)
}

func TestPublicAddr(t *testing.T) {
	for s, want := range map[string]bool{"1.1.1.1": true, "2606:4700:4700::1111": true, "10.244.1.2": false, "127.0.0.1": false, "169.254.169.254": false,
		"172.17.0.1": false, "192.168.1.1": false, "100.64.0.1": false, "0.0.0.0": false, "224.0.0.1": false, "::1": false, "fd00::1": false, "fe80::1": false,
		"::ffff:10.0.0.1": false, "64:ff9b::a00:1": false, "2002:a00:1::": false} {
		if publicAddr(netip.MustParseAddr(s)) != want {
			t.Errorf("%s: want %v", s, want)
		}
	}
}

func TestTrashAndPlaces(t *testing.T) {
	e := setup(t)
	l, l2 := e.newList(), e.newList()
	a := e.add(l, "a", 0)
	b := e.add(l, "b", a.ID)
	c := e.add(l, "c", b.ID)
	base := "/checklists/" + p(l) + "/tasks/"
	type tr struct{ Lists, Tasks []trashed }
	trash := func() (x tr) { e.form("GET", "/trash", "", 200, &x); return }
	e.form("DELETE", base+p(c.ID), "", 200, nil)
	e.form("DELETE", base+p(a.ID), "", 200, nil)
	x := trash()
	if len(x.Tasks) != 2 || x.Tasks[0].ID != a.ID || x.Tasks[0].Items != 1 || x.Tasks[1].ID != c.ID || x.Tasks[1].Items != 0 {
		t.Fatalf("%+v", x)
	}
	e.form("POST", base+p(c.ID)+"/restore", "", 200, nil) // to the top, its parent is still deleted
	e.form("POST", base+p(a.ID)+"/restore", "", 200, nil)
	if got := e.order(l); got != "a:1:0 c:2:0 b:1:0" {
		t.Fatal(got)
	}

	// A deleted list comes back, also for devices that have dropped it.
	e.form("DELETE", "/checklists/"+p(l), "", 200, nil)
	if x = trash(); len(x.Lists) != 1 || x.Lists[0].Items != 3 || len(x.Tasks) != 0 {
		t.Fatalf("%+v", x)
	}
	rev, _ := currentRev(e.a.st.db)
	e.form("POST", "/checklists/"+p(l)+"/restore", "", 200, nil)
	e.form("POST", "/checklists/"+p(l)+"/restore", "", 404, nil)
	var ch changes
	e.form("GET", "/changes?since="+p(rev), "", 200, &ch)
	if len(ch.Tasks) != 3 {
		t.Fatalf("%+v", ch)
	}

	// Move below an item of another list, which reopens it.
	d := e.add(l2, "d", 0)
	e.add(l2, "e", d.ID)
	e.form("POST", "/checklists/"+p(l2)+"/tasks/"+p(d.ID)+"/close", "", 200, nil)
	e.form("POST", base+p(a.ID)+"/move", "to_checklist_id="+p(l2)+"&parent_id="+p(b.ID), 400, nil) // b is in the other list
	e.form("POST", base+p(a.ID)+"/move", "to_checklist_id="+p(l2)+"&parent_id="+p(d.ID), 200, nil)
	if got := e.order(l2); got != "d:1:0 b:1:0 a:1:0 e:2:1" {
		t.Fatal(got)
	}

	// Links in both directions.
	f := e.add(l, "see [a](/item/"+p(a.ID)+")", 0)
	if len(f.LinkIDs) != 1 || f.LinkIDs[0] != a.ID {
		t.Fatal(f.LinkIDs)
	}
	var ts []Task
	e.form("GET", "/checklists/"+p(l2)+"/tasks/"+p(a.ID), "", 200, &ts)
	if len(ts[0].BacklinkIDs) != 1 || ts[0].BacklinkIDs[0] != f.ID {
		t.Fatal(ts[0].BacklinkIDs)
	}
}

func TestStaySignedIn(t *testing.T) {
	e := setup(t)
	login := func() *http.Cookie {
		r := httptest.NewRequest("POST", "/session", strings.NewReader(url.Values{"username": {"simon"}, "password": {cfg.password}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "http://example.com")
		return e.do(r, 200, nil).Result().Cookies()[0]
	}
	get := func(c *http.Cookie, want int) []*http.Cookie {
		r := httptest.NewRequest("GET", "/checklists.json", nil)
		r.AddCookie(c)
		return e.do(r, want, nil).Result().Cookies()
	}
	age := func(days int64) { e.a.st.db.Exec(`UPDATE tokens SET created_at=? WHERE kind='web'`, now()-days*86400) }
	c := login()
	if c.MaxAge != webSession || len(get(c, 200)) != 0 {
		t.Fatal("new session", c)
	}
	// Each use prolongs it, so it works for longer than its first lifetime.
	for range 3 {
		age(390)
		if _, err := e.a.st.purge(); err != nil {
			t.Fatal(err)
		}
		if cs := get(c, 200); len(cs) != 1 || cs[0].Value != c.Value || cs[0].MaxAge != webSession {
			t.Fatal("not prolonged", cs)
		}
		if len(get(c, 200)) != 0 {
			t.Fatal("prolonged twice")
		}
	}
	age(401)
	get(c, 401)

	// A new password ends all sessions, the same one none.
	c = login()
	for range 2 {
		if err := e.a.st.endOldSessions(cfg.password); err != nil {
			t.Fatal(err)
		}
		get(c, 200)
	}
	if err := e.a.st.endOldSessions("another-password"); err != nil {
		t.Fatal(err)
	}
	get(c, 401)
}
