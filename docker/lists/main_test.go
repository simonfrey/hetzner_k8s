package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type env2 struct {
	t   *testing.T
	a   *App
	h   http.Handler
	tok string
}

func setup(t *testing.T) *env2 {
	t.Helper()
	cfg.username, cfg.password, cfg.loc, cfg.dataDir = "simon", "test-password-123", time.UTC, t.TempDir()
	st, err := openStore(dbPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.db.Close() })
	a := newApp(st, dirBlobs(t.TempDir()))
	e := &env2{t: t, a: a, h: a.handler()}
	var r struct{ Token string }
	e.form("POST", "/auth/login.json?version=2", "username=simon&remote_key=test-password-123", 200, &r)
	e.tok = r.Token
	return e
}

func (e *env2) do(r *http.Request, want int, out any) *httptest.ResponseRecorder {
	e.t.Helper()
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	if w.Code != want {
		e.t.Fatalf("%s %s: got %d, want %d: %s", r.Method, r.URL, w.Code, want, w.Body)
	}
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			e.t.Fatalf("%s: %v in %s", r.URL, err, w.Body)
		}
	}
	return w
}

func (e *env2) form(method, path, body string, want int, out any) {
	e.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if e.tok != "" {
		r.Header.Set("X-Client-Token", e.tok)
	}
	e.do(r, want, out)
}

func (e *env2) add(list int64, content string, parent int64) *Task {
	e.t.Helper()
	var t Task
	e.form("POST", "/checklists/"+strconv.FormatInt(list, 10)+"/tasks.json", url.Values{"task[content]": {content}, "task[parent_id]": {strconv.FormatInt(parent, 10)}}.Encode(), 200, &t)
	return &t
}

func (e *env2) order(list int64) string {
	e.t.Helper()
	var ts []Task
	e.form("GET", "/checklists/"+strconv.FormatInt(list, 10)+"/tasks.json", "", 200, &ts)
	var s []string
	for _, t := range ts {
		s = append(s, t.Content+":"+strconv.Itoa(t.Position)+":"+strconv.Itoa(t.Status))
	}
	return strings.Join(s, " ")
}

func (e *env2) newList() int64 {
	e.t.Helper()
	var l List
	e.form("POST", "/checklists.json", "checklist[name]=Test+%23work", 200, &l)
	if l.Name != "Test" || l.TagsText != "work" {
		e.t.Fatalf("list: %+v", l)
	}
	return l.ID
}

func p(id int64) string { return strconv.FormatInt(id, 10) }

func TestTree(t *testing.T) {
	e := setup(t)
	l := e.newList()
	a, b, c := e.add(l, "a", 0), e.add(l, "b", 0), e.add(l, "c", 0)
	base := "/checklists/" + p(l) + "/tasks/"
	e.form("PUT", base+p(c.ID)+".json", "task[position]=1", 200, nil)
	if got := e.order(l); got != "c:1:0 a:2:0 b:3:0" {
		t.Fatal(got)
	}
	e.form("POST", base+p(c.ID)+".json", "_method=put&task[parent_id]="+p(b.ID), 200, nil)
	e.form("PUT", base+p(b.ID)+".json", "task[parent_id]="+p(c.ID), 400, nil) // below itself
	d := e.add(l, "d", b.ID)
	if s := string(mustJSON(d)); !strings.Contains(s, `"priority":null`) || !strings.Contains(string(mustJSON(&Task{Priority: 3})), `"priority":3`) {
		t.Fatal(s)
	}

	// A parent is closed when its last child is, and reopened with a child.
	e.form("POST", base+p(c.ID)+"/close.json", "", 200, nil)
	if got := e.order(l); got != "a:1:0 b:2:0 c:1:1 d:2:0" {
		t.Fatal(got)
	}
	e.form("POST", base+p(d.ID)+"/invalidate.json", "", 200, nil)
	if got := e.order(l); got != "a:1:0 b:2:1 c:1:1 d:2:2" {
		t.Fatal(got)
	}
	var ts []Task
	e.form("POST", base+p(b.ID)+"/reopen.json", "", 200, &ts)
	if len(ts) != 3 || ts[0].ID != b.ID || len(ts[0].Children) != 2 {
		t.Fatalf("reopen: %+v", ts)
	}
	e.form("GET", base+p(d.ID)+".json", "", 200, &ts)
	if len(ts) != 2 || ts[1].ID != b.ID {
		t.Fatalf("item with parents: %+v", ts)
	}

	// Delete and restore bring back exactly that subtree.
	e.form("DELETE", base+p(d.ID)+".json", "", 200, nil)
	e.form("DELETE", base+p(b.ID)+".json", "", 200, nil)
	if got := e.order(l); got != "a:1:0" {
		t.Fatal(got)
	}
	e.form("POST", base+p(b.ID)+"/restore", "", 200, nil)
	if got := e.order(l); got != "a:1:0 b:2:0 c:1:0" {
		t.Fatal(got)
	}

	// Moving to another list takes the subtree along and is seen by both lists.
	l2 := e.newList()
	rev, _ := currentRev(e.a.st.db)
	e.form("POST", base+p(b.ID)+"/move", "to_checklist_id="+p(l2), 200, nil)
	if got := e.order(l2); got != "b:1:0 c:1:0" {
		t.Fatal(got)
	}
	var ch changes
	e.form("GET", "/checklists/"+p(l)+"/changes?since="+p(rev), "", 200, &ch)
	if len(ch.Removed) != 2 || len(ch.Tasks) != 0 {
		t.Fatalf("changes: %+v", ch)
	}
	_ = a
}

func TestManyInsertsBetween(t *testing.T) {
	e := setup(t)
	l := e.newList()
	first := e.add(l, "first", 0)
	e.add(l, "last", 0)
	want := []string{}
	for i := 0; i < 80; i++ { // always right after "first": halves the gap each time
		e.form("POST", "/checklists/"+p(l)+"/tasks", "task[content]="+strconv.Itoa(i)+"&after_id="+p(first.ID), 200, nil)
		want = append([]string{strconv.Itoa(i)}, want...)
	}
	got := e.order(l)
	for i, w := range want {
		if !strings.Contains(got, w+":"+strconv.Itoa(i+2)+":0") {
			t.Fatalf("%s is not at %d: %s", w, i+2, got)
		}
	}
}

func TestJSONTagsImportNotes(t *testing.T) {
	e := setup(t)
	l := e.newList()
	post := func(path, body string, out any) {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+e.tok)
		e.do(r, 200, out)
	}
	var x Task
	post("/checklists/"+p(l)+"/tasks.json", `{"task":{"content":"[C#](https://x.y/#frag) call #work ^2030-02-03 !2","priority":0},"parse":true}`, &x)
	if x.Content != "[C#](https://x.y/#frag) call" || x.TagsText != "work" || *x.Due != "2030/02/03" || x.Priority != 2 {
		t.Fatalf("%+v", x)
	}
	base := "/checklists/" + p(l) + "/tasks/" + p(x.ID)
	var ts []Task
	e.form("POST", base+"/tags.json", "tags=a+b", 200, &ts)
	e.form("POST", base+"/tags.json", "delete_tag=a", 200, &ts)
	if ts[0].TagsText != "b" {
		t.Fatalf("%+v", ts[0])
	}
	post("/checklists/"+p(l)+"/import.json", `{"import_content":"- one\n  - two\n    - three\n  - four\n- five"}`, &ts)
	if len(ts) != 5 || ts[1].ParentID != ts[0].ID || ts[2].ParentID != ts[1].ID || ts[3].ParentID != ts[0].ID || ts[4].ParentID != 0 || ts[0].Position != 1 {
		t.Fatalf("%+v", ts)
	}
	var n Note
	e.form("POST", base+"/comments.json", "comment[comment]=hello", 200, &n)
	e.form("PUT", base+"/comments/"+p(n.ID)+".json", "comment[comment]=hi", 200, &n)
	e.form("GET", "/checklists/"+p(l)+"/tasks.json?with_notes=true", "", 200, &ts)
	found := false
	for _, x := range ts {
		found = found || (x.Notes != nil && len(*x.Notes) == 1 && (*x.Notes)[0].Comment == "hi" && x.Comments == 1)
	}
	if !found {
		t.Fatal("note missing")
	}
	e.form("DELETE", base+"/comments/"+p(n.ID)+".json", "", 200, nil)
	e.form("GET", "/search?q=call+x.y", "", 200, &ts)
	if len(ts) != 1 {
		t.Fatalf("search: %+v", ts)
	}
}

func TestAccess(t *testing.T) {
	e := setup(t)
	l := e.newList()
	x := e.add(l, "secret", 0)
	tok := e.tok
	upload := func(name, body string, want int) *Attachment {
		var b bytes.Buffer
		m := multipart.NewWriter(&b)
		f, _ := m.CreateFormFile("file", name)
		io.WriteString(f, body)
		m.Close()
		r := httptest.NewRequest("POST", "/checklists/"+p(l)+"/tasks/"+p(x.ID)+"/attachments", &b)
		r.Header.Set("Content-Type", m.FormDataContentType())
		if e.tok != "" {
			r.Header.Set("X-Client-Token", e.tok)
		}
		var a Attachment
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("upload: %d %s", w.Code, w.Body)
		}
		json.Unmarshal(w.Body.Bytes(), &a)
		return &a
	}
	att := upload("../ev il.html", "<script>", 200)
	if att.Name != "ev il.html" || att.Size != 8 {
		t.Fatalf("%+v", att)
	}
	r := httptest.NewRequest("GET", att.URL, nil)
	r.Header.Set("X-Client-Token", tok)
	w := e.do(r, 200, nil)
	if w.Body.String() != "<script>" || w.Header().Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("%v %s", w.Header(), w.Body)
	}

	// Without a login: nothing, not even whether a list exists.
	e.tok = ""
	paths := []string{"/checklists/" + p(l) + ".json", "/checklists/999.json", "/checklists/" + p(l) + "/tasks.json", "/checklists/" + p(l) + "/changes?since=0", att.URL, "/attachments/99", "/checklists.json", "/search?q=secret", "/changes?since=0", "/due_tasks", "/api_keys", "/webhooks", "/custom_css"}
	for _, u := range paths {
		e.form("GET", u, "", 401, nil)
	}
	upload("a.txt", "x", 401)
	e.form("POST", "/checklists/"+p(l)+"/tasks", "task[content]=x", 401, nil)

	// Lists cannot be made public, and the website's key reads one list only.
	e.tok = tok
	e.form("PUT", "/checklists/"+p(l), "checklist[public]=1", 400, nil)
	e.form("POST", "/checklists", "checklist[name]=x&checklist[public]=true", 400, nil)
	other := e.newList()
	cfg.siteKey, cfg.siteList = "site-key-for-this-test-only", l
	defer func() { cfg.siteKey, cfg.siteList = "", 0 }()
	e.tok = cfg.siteKey
	e.form("GET", "/checklists/"+p(l)+"/tasks.json?with_notes=1", "", 200, nil)
	for _, u := range append(paths, "/checklists/"+p(other)+"/tasks.json", "/auth/curr_user") {
		if u != paths[2] {
			e.form("GET", u, "", 403, nil)
		}
	}
	e.form("POST", "/checklists/"+p(l)+"/tasks", "task[content]=x", 403, nil)
	e.form("POST", "/checklists/"+p(l)+"/tasks/"+p(x.ID), "_method=PUT&task[content]=x", 403, nil)
	e.tok = ""
	e.form("POST", "/auth/login", "username=simon&remote_key="+cfg.siteKey, 401, nil)
	e.form("GET", paths[2], "", 401, nil)

	// Browser session, cross-site protection, key management.
	browser := func(method, path, body, origin, cookie string, want int, out any) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://lists.example"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		if cookie != "" {
			r.Header.Set("Cookie", cookie)
		}
		return e.do(r, want, out)
	}
	own := "https://lists.example"
	browser("POST", "/session", "username=simon&password=wrong", own, "", 401, nil)
	browser("POST", "/session", "username=simon&password=test-password-123", "https://evil.example", "", 403, nil)
	cookie := strings.Split(browser("POST", "/session", "username=simon&password=test-password-123", own, "", 200, nil).Header().Get("Set-Cookie"), ";")[0]
	browser("POST", "/checklists", "checklist[name]=x", "https://evil.example", cookie, 401, nil)
	var key struct {
		ID  int64
		Key string
	}
	browser("POST", "/api_keys", "name=ro&read_only=1", own, cookie, 200, &key)
	e.tok = key.Key
	e.form("GET", "/checklists.json", "", 200, nil)
	e.form("POST", "/checklists", "checklist[name]=x", 403, nil)
	e.form("GET", "/api_keys", "", 403, nil)
	var tk struct{ Token string }
	e.tok = ""
	e.form("POST", "/auth/login", "username=simon&remote_key="+key.Key, 200, &tk)
	e.form("POST", "/auth/refresh_token", "old_token="+tk.Token, 200, &tk)
	e.tok = tk.Token // stays read-only through login and refresh
	e.form("POST", "/checklists", "checklist[name]=x", 403, nil)
	e.tok = ""
	browser("POST", "/session", "username=simon&password="+key.Key, own, "", 401, nil)
	imp := `{"list":{"id":500,"name":"Imported","public":true},"tasks":[{"id":9001,"parent_id":0,"position":1,"content":"x","status":0}]}`
	browser("POST", "/import_checkvist", imp, "https://evil.example", cookie, 401, nil)
	var res struct{ Imported bool }
	for _, want := range []bool{true, false} {
		if browser("POST", "/import_checkvist", imp, own, cookie, 200, &res); res.Imported != want {
			t.Fatal("import", res, want)
		}
	}
	e.tok = tok
	e.form("POST", "/import_checkvist", imp, 403, nil)
	if got := e.order(500); got != "x:1:0" {
		t.Fatal(got)
	}
	e.tok = ""
	browser("DELETE", "/api_keys/"+p(key.ID), "", own, cookie, 200, nil)
	e.tok = tk.Token
	e.form("GET", "/checklists.json", "", 401, nil)
	e.tok = key.Key
	e.form("GET", "/checklists.json", "", 401, nil)
	e.tok = ""
	for i := 0; i < 12; i++ {
		r := httptest.NewRequest("POST", "/auth/login", strings.NewReader("username=simon&password=no"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		e.h.ServeHTTP(httptest.NewRecorder(), r)
	}
	e.form("POST", "/auth/login", "username=simon&password=test-password-123", 429, nil)
}

func TestBackupRestorePurge(t *testing.T) {
	e := setup(t)
	l := e.newList()
	x := e.add(l, "keep me", 0)
	ctx := context.Background()
	if err := e.a.daily(ctx); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "new.db")
	if err := restoreIfEmpty(ctx, e.a.blobs, path); err != nil {
		t.Fatal(err)
	}
	st, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.db.Close()
	if got, err := st.task(st.db, l, x.ID); err != nil || got.Content != "keep me" {
		t.Fatalf("%+v %v", got, err)
	}
	// An existing database is never replaced.
	before, _ := os.Stat(path)
	restoreIfEmpty(ctx, e.a.blobs, path)
	if after, _ := os.Stat(path); !os.SameFile(before, after) {
		t.Fatal("database was replaced")
	}

	e.a.blobs.Put(ctx, "attachments/k", strings.NewReader("x"), 1, "")
	e.a.st.db.Exec(`INSERT INTO attachments(task_id,name,content_type,size,key,created_at) VALUES(?,'f','',1,'attachments/k',0)`, x.ID)
	e.form("DELETE", "/checklists/"+p(l)+"/tasks/"+p(x.ID), "", 200, nil)
	e.a.daily(ctx)
	if ks, _ := e.a.blobs.List(ctx, "attachments/"); len(ks) != 1 {
		t.Fatal("file of a freshly deleted item must stay for undo")
	}
	e.a.st.db.Exec(`UPDATE tasks SET deleted_at=1 WHERE id=?`, x.ID)
	if err := e.a.daily(ctx); err != nil {
		t.Fatal(err)
	}
	if ks, _ := e.a.blobs.List(ctx, "attachments/"); len(ks) != 0 {
		t.Fatal("old file is still there")
	}
}

func TestWebhook(t *testing.T) {
	e := setup(t)
	l := e.newList()
	var got []string
	code := 500
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if code == 200 {
			got = append(got, string(b))
		}
		if !strings.HasPrefix(r.Header.Get("X-Lists-Signature"), "sha256=") {
			t.Error("signature missing")
		}
		w.WriteHeader(code)
	}))
	defer srv.Close()
	e.form("POST", "/webhooks", "url="+srv.URL+"&checklist_id="+p(l), 200, nil)
	e.add(l, "ping", 0)
	deliver := func() error {
		hs, _ := e.a.hooks()
		return e.a.deliver(context.Background(), http.DefaultClient, hs[0])
	}
	if deliver() == nil {
		t.Fatal("error expected")
	}
	code = 200
	for i := 0; i < 2; i++ {
		if err := deliver(); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 1 || !strings.Contains(got[0], `"ping"`) {
		t.Fatalf("%v", got)
	}
}

func TestDue(t *testing.T) {
	today := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC) // a Friday
	for in, want := range map[string]string{"today": "2026/12/25", "tomorrow": "2026/12/26", "fri": "2027/01/01", "mon": "2026/12/28", "+2w": "2027/01/08", "+3": "2026/12/28", "24.12.": "2027/12/24", "24.12.2026": "2026/12/24", "jan 5": "2027/01/05", "2027-02-01": "2027/02/01", "asap": "ASAP", "": "", "2024/05/03": "2024/05/03"} {
		if got, ok := parseDue(in, today); !ok || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, ok, want)
		}
	}
	if _, ok := parseDue("whenever", today); ok {
		t.Error("nonsense accepted")
	}
	if c, tags, due, prio := smart("price ^whenever #1 a#b", today); c != "price ^whenever #1 a#b" || tags != nil || due != nil || prio != nil {
		t.Errorf("%q %v", c, tags)
	}
}

func TestImportList(t *testing.T) {
	e := setup(t)
	var ts []cvTask
	json.Unmarshal([]byte(`[{"id":50,"parent_id":0,"position":1,"content":"p","status":0,"due":"2024/05/03","tags_as_text":"x, y","created_at":"2020/01/02 03:04:05 +0000","updated_at":"","details":{"uploads_count":2}},
		{"id":40,"parent_id":50,"position":1,"content":"c","status":1,"due":null,"created_at":null,"updated_at":"2019/01/02 03:04:05 +0000","details":{"uploads_count":"3"},"notes":[{"comment":"n","created_at":"2020/01/02 03:04:05 +0000"}]}]`), &ts)
	for i, want := range []bool{true, false} {
		if done, err := e.a.st.importList(cvList{ID: 77, Name: "Old", CreatedAt: "2020/01/02 03:04:05 +0000"}, ts); err != nil || done != want {
			t.Fatal(i, done, err)
		}
	}
	x, err := e.a.st.task(e.a.st.db, 77, 50)
	if err != nil || x.CreatedAt != "2020/01/02 03:04:05 +0000" || *x.Due != "2024/05/03" || x.TagsText != "x, y" || x.Children[0] != 40 || ts[0].Details.Uploads != 2 {
		t.Fatalf("%+v %v", x, err)
	}
	if c, err := e.a.st.task(e.a.st.db, 77, 40); err != nil || c.CreatedAt != "2019/01/02 03:04:05 +0000" || ts[1].Details.Uploads != 3 {
		t.Fatalf("%+v %v", c, err)
	}
	if n := e.add(77, "new", 0); n.ID <= 50 {
		t.Fatal("id reused")
	}
}

func BenchmarkBigList(b *testing.B) {
	cfg.dataDir, cfg.loc = b.TempDir(), time.UTC
	st, _ := openStore(dbPath())
	defer st.db.Close()
	var ts []cvTask
	for i := 1; i <= 3100; i++ {
		ts = append(ts, cvTask{ID: int64(i), ParentID: int64(i / 10), Position: i, Content: "Some item with a [link](https://example.com)"})
	}
	st.importList(cvList{ID: 1, Name: "Big"}, ts)
	b.Run("load", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			st.changesSince(st.db, 1, 0)
		}
	})
	b.Run("add", func(b *testing.B) {
		c := "x"
		for i := 0; i < b.N; i++ {
			st.tx(func(tx *sql.Tx) error {
				id, _ := st.createTask(tx, 1, taskFields{content: &c})
				_, err := st.task(tx, 1, id)
				return err
			})
		}
	})
}

func TestKeyScopes(t *testing.T) {
	e := setup(t)
	full := e.tok
	mine, other := e.newList(), e.newList()
	x, y := e.add(mine, "mine secret", 0), e.add(other, "other secret", 0)
	att := func(tid int64) string {
		if _, err := e.a.st.db.Exec(`INSERT INTO attachments(task_id,name,content_type,size,key,created_at) VALUES(?,'f','text/plain',1,'k',1)`, tid); err != nil {
			t.Fatal(err)
		}
		var id int64
		e.a.st.db.QueryRow(`SELECT max(id) FROM attachments`).Scan(&id)
		return "/attachments/" + p(id)
	}
	mineAtt, otherAtt := att(x.ID), att(y.ID)
	e.a.blobs.Put(context.Background(), "k", strings.NewReader("x"), 1, "text/plain")
	web, err := e.a.newToken(identity{kind: "web"})
	if err != nil {
		t.Fatal(err)
	}
	create := func(body string, want int) (key struct {
		ID  int64
		Key string
	}) {
		r := httptest.NewRequest("POST", "https://lists.example/api_keys", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "https://lists.example")
		r.Header.Set("Cookie", cookieName+"="+web)
		e.do(r, want, &key)
		return
	}
	create(`{"name":"x","lists":[]}`, 400)
	create(`{"name":"x","lists":["a"]}`, 400)
	create(`{"name":"x","lists":[999]}`, 400)
	create(`{"name":"x","read_only":1,"add_only":1}`, 400)

	m, o := "/checklists/"+p(mine), "/checklists/"+p(other)
	item := m + "/tasks/" + p(x.ID)
	type call struct{ method, path, body string }
	// Every route a key can reach, on the allowed list.
	all := []call{
		{"GET", "/checklists", ""}, {"POST", "/checklists", "checklist[name]=n"}, {"GET", "/changes?since=0", ""}, {"GET", "/search?q=secret", ""}, {"GET", "/due_tasks", ""},
		{"GET", "/webhooks", ""}, {"POST", "/webhooks", "url=https://x.example"}, {"DELETE", "/webhooks/" + p(mine), ""}, {"GET", mineAtt, ""}, {"GET", otherAtt, ""},
		{"GET", m, ""}, {"GET", m + "/changes?since=0", ""}, {"GET", m + "/tasks", ""}, {"GET", item, ""}, {"GET", item + "/comments", ""},
		{"PUT", m, "checklist[name]=n"}, {"DELETE", m, ""}, {"PUT", item, "task[content]=n"}, {"POST", item, "_method=put&task[content]=n"}, {"DELETE", item, ""},
		{"POST", item + "/close", ""}, {"POST", item + "/reopen", ""}, {"POST", item + "/invalidate", ""}, {"POST", item + "/restore", ""}, {"POST", item + "/move", "to_checklist_id=" + p(other)},
		{"POST", item + "/tags", "tags=a"}, {"POST", item + "/comments", "comment[comment]=c"}, {"PUT", item + "/comments/1", "comment[comment]=c"}, {"DELETE", item + "/comments/1", ""},
		{"POST", item + "/attachments", ""}, {"DELETE", item + "/attachments/1", ""}, {"GET", "/api_keys", ""}, {"POST", "/api_keys", "name=n"}, {"GET", "/custom_css", ""},
		{"GET", "/trash", ""}, {"POST", m + "/restore", ""}, {"POST", m + "/titles", ""},
		{"POST", m + "/previews", ""}, {"GET", "/previews", ""}, {"GET", "/previews/abc", ""},
	}

	// Add only: every way in (key, basic auth, login, refresh) can add and nothing else.
	k := create(`{"name":"phone","add_only":1,"lists":[`+p(mine)+`]}`, 200)
	var tk struct{ Token string }
	e.tok = ""
	e.form("POST", "/auth/login", "username=simon&remote_key="+k.Key, 200, &tk)
	e.form("POST", "/auth/refresh_token", "old_token="+tk.Token, 200, &tk)
	for _, tok := range []string{k.Key, tk.Token} {
		e.tok = tok
		for _, c := range all {
			e.form(c.method, c.path, c.body, 403, nil)
		}
		e.form("POST", o+"/tasks", "task[content]=x", 403, nil)
		e.form("POST", o+"/import", "import_content=x", 403, nil)
		e.form("POST", "/checklists/999/tasks", "task[content]=x", 403, nil)
		e.form("POST", m+"/tasks", "task[content]=x&task[status]=1&task[parent_id]="+p(x.ID), 400, nil)
		var got map[string]any
		e.form("POST", m+"/tasks.json", "task[content]=new", 200, &got)
		if len(got) != 3 || got["content"] != "new" {
			t.Fatal(got)
		}
		var many []map[string]any
		e.form("POST", m+"/import", "import_content="+url.QueryEscape("a\n  b"), 200, &many)
		if len(many) != 2 || len(many[0]) != 3 {
			t.Fatal(many)
		}
	}
	e.form("GET", "/auth/curr_user", "", 200, nil)
	r := httptest.NewRequest("GET", m+"/tasks", nil)
	r.SetBasicAuth("simon", k.Key)
	e.do(r, 403, nil)

	// Full access to one list.
	k2 := create(`{"name":"one","lists":[`+p(mine)+`]}`, 200)
	e.tok = k2.Key
	for _, u := range []string{o, o + "/tasks", o + "/changes?since=0", o + "/tasks/" + p(y.ID), "/changes?since=0", "/webhooks", "/trash", "/previews", "/previews/abc"} {
		e.form("GET", u, "", 403, nil)
	}
	e.form("GET", otherAtt, "", 404, nil)
	e.form("GET", mineAtt, "", 200, nil)
	e.form("POST", "/checklists", "checklist[name]=n", 403, nil)
	e.form("POST", "/webhooks", "url=https://x.example&checklist_id="+p(mine), 403, nil)
	e.form("POST", item+"/move", "to_checklist_id="+p(other), 403, nil)
	e.form("GET", m+"/tasks/"+p(y.ID), "", 404, nil)
	e.form("POST", item+"/tags", "tags=a&task_ids="+p(y.ID), 404, nil)
	e.form("PUT", item, "task[due_date]=today", 200, nil)
	var ls []List
	e.form("GET", "/checklists", "", 200, &ls)
	var found, due []Task
	e.form("GET", "/search?q=secret", "", 200, &found)
	e.form("GET", "/due_tasks", "", 200, &due)
	if len(ls) != 1 || ls[0].ID != mine || len(found) != 1 || found[0].ID != x.ID || len(due) != 1 {
		t.Fatal(ls, found, due)
	}

	// Deleting a key ends its own logins, not those of others.
	e.tok = ""
	r = httptest.NewRequest("DELETE", "https://lists.example/api_keys/"+p(k.ID), nil)
	r.Header.Set("Origin", "https://lists.example")
	r.Header.Set("Cookie", cookieName+"="+web)
	e.do(r, 200, nil)
	e.tok = tk.Token
	e.form("GET", "/auth/curr_user", "", 401, nil)
	e.tok = full
	e.form("GET", o+"/tasks", "", 200, nil)
}

func TestMigrateKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE api_keys(id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, hash TEXT NOT NULL UNIQUE, read_only INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL);
		CREATE TABLE tokens(hash TEXT PRIMARY KEY, kind TEXT NOT NULL, created_at INTEGER NOT NULL);
		INSERT INTO api_keys(name,hash,read_only,created_at) VALUES('old','` + hash("old-key") + `',1,1);
		INSERT INTO tokens VALUES('a','api-ro',1),('b','web',1)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for range 2 {
		st, err := openStore(path)
		if err != nil {
			t.Fatal(err)
		}
		id, ok := (&App{st: st}).apiKey("old-key")
		var n int
		st.db.QueryRow(`SELECT count(*) FROM tokens`).Scan(&n)
		if !ok || !id.readOnly || id.addOnly || id.lists != nil || n != 1 {
			t.Fatal(id, ok, n)
		}
		st.db.Close()
	}
}

// A change that is sent twice, because the first answer got lost, counts once.
func TestOnce(t *testing.T) {
	e := setup(t)
	l := e.newList()
	web, _ := e.a.newToken(identity{kind: "web"})
	post := func(op string, want int) (x Task) {
		r := httptest.NewRequest("POST", "https://lists.example/checklists/"+p(l)+"/tasks", strings.NewReader(`{"task":{"content":"a"}}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "https://lists.example")
		r.Header.Set("Cookie", cookieName+"="+web)
		r.Header.Set("X-Op-Id", op)
		e.do(r, want, &x)
		return
	}
	a, b := post("one", 200), post("one", 200)
	if a.ID == 0 || a.ID != b.ID {
		t.Fatal(a.ID, b.ID)
	}
	if c := post("two", 200); c.ID == a.ID {
		t.Fatal("other change got the old answer")
	}
	e.a.running["three"] = true
	post("three", 503)
	if got := e.order(l); got != "a:1:0 a:2:0" {
		t.Fatal(got)
	}
}

func TestPageFiles(t *testing.T) {
	e := setup(t)
	e.tok = ""
	w := e.do(httptest.NewRequest("GET", "/sw.js", nil), 200, nil)
	js := w.Body.String()
	if strings.Contains(js, "VERSION") || !strings.Contains(js, e.a.version) {
		t.Fatal("sw.js has no version")
	}
	// Everything the service worker stores must exist, or offline use breaks.
	n := 0
	for _, s := range strings.Split(js, "'") {
		if strings.HasPrefix(s, "/static/") && s != "/static/" {
			e.do(httptest.NewRequest("GET", s, nil), 200, nil)
			n++
		}
	}
	if n < 5 {
		t.Fatal(n)
	}
	if ct := e.do(httptest.NewRequest("GET", "/static/app.webmanifest", nil), 200, nil).Header().Get("Content-Type"); ct != "application/manifest+json" {
		t.Fatal(ct)
	}
}
