package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

type App struct {
	st     *Store
	blobs  Blobs
	static fs.FS
	wake   chan struct{}
	mu     sync.Mutex
	fails  map[string]*failure

	running map[string]bool // changes being saved right now, by X-Op-Id
	version string          // of the page, see newApp

	titles chan titleJob
	fetch  *http.Client // for addresses from outside

	previews chan struct{} // wakes previewLoop
	chrome   string        // host:port of its DevTools, empty = none
	reading  chan struct{} // the reader is using Chrome
	llm      *llm
}

func newApp(st *Store, blobs Blobs) *App {
	static, _ := fs.Sub(webFS, "web")
	h := sha256.New()
	fs.WalkDir(static, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := fs.ReadFile(static, p)
			fmt.Fprintf(h, "%s %d ", p, len(b))
			h.Write(b)
		}
		return nil
	})
	return &App{st: st, blobs: blobs, static: static, wake: make(chan struct{}, 1), fails: map[string]*failure{},
		running: map[string]bool{}, version: hex.EncodeToString(h.Sum(nil))[:16],
		titles: make(chan titleJob, 5000), fetch: newFetcher(),
		previews: make(chan struct{}, 1), reading: make(chan struct{}, 1), chrome: env("CHROME_ADDR", ""), llm: newLLM()}
}

const (
	maxBody   = 10 << 20
	maxUpload = 100 << 20
)

// params holds query, form and JSON input under Checkvist's form names, e.g.
// "task[content]". JSON {"task":{"content":"x"}} ends up under the same name.
type params map[string]string

func (p params) str(k string) *string {
	if v, ok := p[k]; ok {
		return &v
	}
	return nil
}

func (p params) num(k string) (*int64, error) {
	v, ok := p[k]
	if !ok {
		return nil, nil
	}
	if v == "" {
		v = "0"
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return nil, badRequest(k + " must be a number")
	}
	return &n, nil
}

func (p params) on(k string) bool {
	v, ok := p[k]
	return ok && v != "" && v != "0" && v != "false"
}

func flatten(p params, prefix string, v any) {
	switch x := v.(type) {
	case map[string]any:
		if prefix == "task[tags]" { // tags may be sent as a hash
			var ks []string
			for k := range x {
				ks = append(ks, k)
			}
			p[prefix] = strings.Join(ks, ",")
			return
		}
		for k, y := range x {
			if prefix != "" {
				k = prefix + "[" + k + "]"
			}
			flatten(p, k, y)
		}
	case []any:
		var parts []string
		for _, y := range x {
			parts = append(parts, fmt.Sprint(y))
		}
		p[prefix] = strings.Join(parts, ",")
	case nil:
		p[prefix] = ""
	default:
		p[prefix] = fmt.Sprint(x)
	}
}

func readParams(w http.ResponseWriter, r *http.Request) (params, error) {
	p := params{}
	put := func(vs url.Values) {
		for k, v := range vs {
			if base, ok := strings.CutSuffix(k, "[]"); ok {
				p[base] = strings.Join(v, ",")
			} else if len(v) > 0 {
				p[k] = v[len(v)-1]
			}
		}
	}
	put(r.URL.Query())
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if ct == "multipart/form-data" {
		return p, nil // uploads are streamed by their handler
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if r.URL.Path == "/import_checkvist" {
		return p, nil // read by its handler
	}
	if ct == "application/json" {
		d := json.NewDecoder(r.Body)
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil && err != io.EOF {
			return nil, badRequest("invalid JSON")
		}
		if m, ok := v.(map[string]any); ok {
			flatten(p, "", m)
		}
		return p, nil
	}
	if r.Method != "GET" && r.Method != "HEAD" {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, badRequest("request too large")
		}
		vs, err := url.ParseQuery(string(b))
		if err != nil {
			return nil, badRequest("invalid form data")
		}
		put(vs)
	}
	return p, nil
}

type req struct {
	w  http.ResponseWriter
	r  *http.Request
	p  params
	id identity
}

func (q *req) n(name string) (int64, error) {
	n, err := strconv.ParseInt(q.r.PathValue(name), 10, 64)
	if err != nil {
		return 0, errNotFound
	}
	return n, nil
}

type apiFunc func(*req) (any, error)

const (
	open   = iota // no login: only for logging in
	user          // any valid login; writes need a key that may write
	adding        // like user, and also for add-only keys: must not return existing data
	across        // like user, and also for keys limited to lists: f checks q.id itself
	about         // any valid key: only tells what the key may do
	webcfg        // only the logged-in browser
)

type httpError struct {
	code int
	msg  string
}

func (e httpError) Error() string { return e.msg }

var (
	errLogin = httpError{401, "Unauthorized"}
	errScope = httpError{403, "this API key is limited to certain lists"}
)

func (a *App) api(level int, f apiFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := func() (any, error) {
			p, _ := r.Context().Value(paramsKey{}).(params)
			q := &req{w, r, p, a.identify(r, p)}
			if level != open && q.id.kind == "" {
				return nil, errLogin
			}
			if q.id.list != 0 && (r.Method != "GET" || r.URL.Path != fmt.Sprintf("/checklists/%d/tasks", q.id.list)) {
				return nil, httpError{403, "this key can only read the items of one list"}
			}
			if level == webcfg && q.id.kind != "web" {
				return nil, httpError{403, "only possible in the browser"}
			}
			if q.id.addOnly && level != open && level != adding && level != about {
				return nil, httpError{403, "this API key can only add items"}
			}
			if q.id.lists != nil && level != open && level != across && level != about {
				n, err := q.n("id")
				if !strings.HasPrefix(r.URL.Path, "/checklists/") || err != nil || !q.id.mayUse(n) {
					return nil, errScope
				}
			}
			write := r.Method != "GET" && r.Method != "HEAD"
			if q.id.renew && !write {
				a.extend(w, r)
			}
			if level != open && write && q.id.readOnly {
				return nil, httpError{403, "this API key is read-only"}
			}
			if op := r.Header.Get("X-Op-Id"); op != "" && write && q.id.kind == "web" {
				return a.once(op, func() (any, error) { return f(q) })
			}
			v, err := f(q)
			if err == nil && write {
				a.notify()
			}
			return v, err
		}()
		if err != nil {
			code, msg := 500, "internal error"
			var h httpError
			var b badRequest
			switch {
			case errors.As(err, &h):
				code, msg = h.code, h.msg
			case errors.As(err, &b):
				code, msg = 400, b.Error()
			case errors.Is(err, errNotFound):
				code, msg = 404, "not found"
			default:
				log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
			}
			v = map[string]string{"error": msg}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(code)
		} else if v == nil {
			return // the handler has answered itself
		} else {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
		}
		b := mustJSON(v)
		if len(b) > 2000 && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Vary", "Accept-Encoding")
			z, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
			defer z.Close()
			z.Write(b)
			return
		}
		w.Write(b)
	}
}

// once runs a change of the page only one time. The page repeats a change when
// the connection broke before the answer arrived, and then gets the first answer.
func (a *App) once(op string, f func() (any, error)) (any, error) {
	if len(op) > 64 {
		return nil, badRequest("X-Op-Id is too long")
	}
	a.mu.Lock()
	busy := a.running[op]
	a.running[op] = true
	a.mu.Unlock()
	if busy {
		return nil, httpError{503, "still working on this change"}
	}
	defer func() {
		a.mu.Lock()
		delete(a.running, op)
		a.mu.Unlock()
	}()
	var answer []byte
	err := a.st.db.QueryRow(`SELECT answer FROM ops WHERE id=?`, op).Scan(&answer)
	if err == nil {
		return json.RawMessage(answer), nil
	} else if err != sql.ErrNoRows {
		return nil, err
	}
	v, err := f()
	if err != nil {
		return nil, err
	}
	a.notify()
	if _, err := a.st.db.Exec(`INSERT INTO ops VALUES(?,?,?)`, op, mustJSON(v), now()); err != nil {
		log.Printf("change %s is saved, but not its answer: %v", op, err)
	}
	return v, nil
}

type paramsKey struct{}

func (a *App) handler() http.Handler {
	mux := http.NewServeMux()
	h := func(pat string, level int, f apiFunc) { mux.HandleFunc(pat, a.api(level, f)) }

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if _, err := currentRev(a.st.db); err != nil {
			http.Error(w, "database error", 503)
			return
		}
		io.WriteString(w, "ok")
	})
	page := func(w http.ResponseWriter, r *http.Request) { a.asset(w, r, "index.html") }
	mux.HandleFunc("GET /{$}", page)
	mux.HandleFunc("GET /due", page)
	mux.HandleFunc("GET /item/{id}", page)
	mux.HandleFunc("GET /static/{file}", func(w http.ResponseWriter, r *http.Request) { a.asset(w, r, r.PathValue("file")) })
	// At the top level, so that it may serve all pages.
	mux.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) { a.asset(w, r, "sw.js") })
	mux.HandleFunc("GET /custom.css", a.customCSS)
	h("PUT /custom_css", webcfg, a.saveCSS)
	h("GET /custom_css", webcfg, func(*req) (any, error) {
		var css string
		err := a.st.db.QueryRow(`SELECT v FROM meta WHERE k='custom_css'`).Scan(&css)
		return map[string]string{"css": css}, err
	})

	h("GET /auth/login", open, a.apiLogin)
	h("POST /auth/login", open, a.apiLogin)
	h("GET /auth/refresh_token", open, a.refreshToken)
	h("POST /auth/refresh_token", open, a.refreshToken)
	h("GET /auth/curr_user", about, func(q *req) (any, error) {
		return map[string]any{"id": 1, "username": cfg.username, "read_only": q.id.readOnly, "add_only": q.id.addOnly, "lists": q.id.lists}, nil
	})
	h("POST /session", open, a.webLogin)
	h("DELETE /session", webcfg, a.webLogout)

	h("GET /checklists", across, a.getLists)
	h("POST /checklists", user, a.createList)
	h("GET /checklists/{id}", user, func(q *req) (any, error) { return a.readable(q) })
	h("PUT /checklists/{id}", user, a.updateList)
	h("DELETE /checklists/{id}", user, a.deleteList)
	h("GET /checklists/{id}/changes", user, a.getChanges)
	h("POST /checklists/{id}/restore", user, a.restoreList)
	h("POST /checklists/{id}/titles", user, a.postTitles)
	h("POST /checklists/{id}/previews", user, a.postPreviews)
	h("GET /previews", user, a.getPreviews)
	h("GET /previews/{image}", user, a.getPreviewImage)
	h("GET /trash", user, a.getTrash)
	h("POST /import_checkvist", webcfg, a.importJSON)
	h("GET /changes", user, func(q *req) (any, error) { return a.changes(q, 0) })
	h("GET /search", across, a.search)
	h("GET /due_tasks", across, func(q *req) (any, error) {
		return a.st.tasks(a.st.db, true, `t.due<>'' AND t.status=0 AND t.deleted_at=0 AND t.list_id IN (SELECT id FROM lists WHERE deleted_at=0 AND archived=0) AND `+q.id.inLists("t.list_id"))
	})

	h("GET /checklists/{id}/tasks", user, a.getTasks)
	h("POST /checklists/{id}/tasks", adding, a.postTask)
	h("POST /checklists/{id}/import", adding, a.importText)
	h("GET /checklists/{id}/tasks/{tid}", user, a.getTask)
	h("PUT /checklists/{id}/tasks/{tid}", user, a.putTask)
	h("DELETE /checklists/{id}/tasks/{tid}", user, a.deleteTask)
	for name, st := range map[string]int{"reopen": 0, "close": 1, "invalidate": 2} {
		h("POST /checklists/{id}/tasks/{tid}/"+name, user, a.statusFunc(st))
	}
	h("POST /checklists/{id}/tasks/{tid}/restore", user, a.restoreTask)
	h("POST /checklists/{id}/tasks/{tid}/move", user, a.moveTask)
	h("POST /checklists/{id}/tasks/{tid}/tags", user, a.postTags)
	h("GET /checklists/{id}/tasks/{tid}/comments", user, func(q *req) (any, error) {
		t, err := a.oneTask(q)
		if err != nil {
			return nil, err
		}
		return *t.Notes, nil
	})
	h("POST /checklists/{id}/tasks/{tid}/comments", user, a.postNote)
	h("PUT /checklists/{id}/tasks/{tid}/comments/{nid}", user, a.changeNote)
	h("DELETE /checklists/{id}/tasks/{tid}/comments/{nid}", user, a.changeNote)
	h("POST /checklists/{id}/tasks/{tid}/attachments", user, a.upload)
	h("DELETE /checklists/{id}/tasks/{tid}/attachments/{aid}", user, a.deleteAttachment)
	h("GET /attachments/{aid}", across, a.download)

	h("GET /api_keys", webcfg, a.getKeys)
	h("POST /api_keys", webcfg, a.createKey)
	h("DELETE /api_keys/{id}", webcfg, func(q *req) (any, error) { return a.deleteRow(q, "api_keys") })
	h("GET /webhooks", user, func(*req) (any, error) { return a.hooks() })
	h("POST /webhooks", user, a.createHook)
	h("DELETE /webhooks/{id}", user, func(q *req) (any, error) { return a.deleteRow(q, "webhooks") })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' blob:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "no-referrer")
		hd.Set("Cache-Control", "no-store")
		p, err := readParams(w, r)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		r2 := r.Clone(contextWith(r, p))
		if m := strings.ToUpper(p["_method"]); r.Method == "POST" && (m == "PUT" || m == "DELETE") {
			r2.Method = m
		}
		json := strings.HasSuffix(r.URL.Path, ".json")
		r2.URL.Path = strings.TrimSuffix(r.URL.Path, ".json")
		r2.URL.RawPath = ""
		// /checklists/1 is the page in a browser and JSON for API clients.
		if r2.Method == "GET" && !json && path.Dir(r2.URL.Path) == "/checklists" && strings.Contains(r.Header.Get("Accept"), "text/html") {
			page(w, r2)
			return
		}
		mux.ServeHTTP(w, r2)
	})
}

// --- pages ---

func (a *App) asset(w http.ResponseWriter, r *http.Request, name string) {
	b, err := fs.ReadFile(a.static, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ct := mime.TypeByExtension(path.Ext(name))
	if path.Ext(name) == ".webmanifest" {
		ct = "application/manifest+json"
	}
	if name == "sw.js" { // a changed page is a changed sw.js, which makes browsers update
		b = bytes.Replace(b, []byte("VERSION"), []byte(a.version), 1)
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(b)
}

func (a *App) customCSS(w http.ResponseWriter, r *http.Request) {
	var css string
	if a.identify(r, nil).kind == "web" {
		a.st.db.QueryRow(`SELECT v FROM meta WHERE k='custom_css'`).Scan(&css)
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	io.WriteString(w, css)
}

func (a *App) saveCSS(q *req) (any, error) {
	_, err := a.st.db.Exec(`UPDATE meta SET v=? WHERE k='custom_css'`, q.p["css"])
	return map[string]bool{"ok": true}, err
}

// --- login ---

func (a *App) login(q *req, secret string) (identity, error) {
	ip := clientIP(q.r)
	if a.blocked(ip) {
		return identity{}, httpError{429, "too many failed logins, wait 10 minutes"}
	}
	id, ok := a.checkLogin(q.p["username"], secret)
	if !ok {
		a.failed(ip)
		return id, httpError{401, "wrong username or password"}
	}
	return id, nil
}

func (a *App) apiLogin(q *req) (any, error) {
	secret := q.p["remote_key"]
	if secret == "" {
		secret = q.p["password"]
	}
	id, err := a.login(q, secret)
	if err != nil {
		return nil, err
	}
	t, err := a.newToken(id)
	return map[string]string{"token": t}, err
}

func (a *App) refreshToken(q *req) (any, error) {
	ip := clientIP(q.r)
	id, ok := a.token(q.p["old_token"], 90*86400)
	if !ok || id.kind != "api" || a.blocked(ip) {
		a.failed(ip)
		return nil, errLogin
	}
	if _, err := a.st.db.Exec(`DELETE FROM tokens WHERE hash=?`, hash(q.p["old_token"])); err != nil {
		return nil, err
	}
	t, err := a.newToken(id)
	return map[string]string{"token": t}, err
}

func (a *App) webLogin(q *req) (any, error) {
	if !sameOrigin(q.r) {
		return nil, httpError{403, "cross-site login refused"}
	}
	if !equal(q.p["password"], cfg.password) { // API keys must not open the browser session
		q.p["password"] = ""
	}
	if _, err := a.login(q, q.p["password"]); err != nil {
		return nil, err
	}
	t, err := a.newToken(identity{kind: "web"})
	if err != nil {
		return nil, err
	}
	a.setCookie(q.w, t, webSession)
	return map[string]bool{"ok": true}, nil
}

func (a *App) webLogout(q *req) (any, error) {
	if c, err := q.r.Cookie(cookieName); err == nil {
		if _, err := a.st.db.Exec(`DELETE FROM tokens WHERE hash=?`, hash(c.Value)); err != nil {
			return nil, err
		}
	}
	a.setCookie(q.w, "", -1)
	return map[string]bool{"ok": true}, nil
}

// --- lists ---

// readable returns the list of the request.
func (a *App) readable(q *req) (*List, error) {
	id, err := q.n("id")
	if err != nil {
		return nil, err
	}
	l, err := a.st.list(a.st.db, id)
	if err == nil && q.id.readOnly {
		l.ReadOnly, l.Role = true, 3
	}
	return l, err
}

func (a *App) getLists(q *req) (any, error) {
	where := "archived=0"
	if q.p.on("archived") {
		where = "archived=1"
	}
	order := map[string]string{"id:asc": "id", "id:desc": "id DESC", "updated_at:asc": "updated_at"}[q.p["order"]]
	if order == "" {
		order = "updated_at DESC, id DESC"
	}
	return a.st.lists(a.st.db, where+" AND "+q.id.inLists("id")+" ORDER BY "+order)
}

// noPublic: lists are never readable without a login. Refuse the request
// instead of silently creating a private list.
func noPublic(p params) error {
	if p.on("checklist[public]") {
		return badRequest("lists cannot be made public")
	}
	return nil
}

func (a *App) createList(q *req) (any, error) {
	if err := noPublic(q.p); err != nil {
		return nil, err
	}
	name, tags, _, _ := smart(q.p["checklist[name]"], time.Now().In(cfg.loc))
	if strings.TrimSpace(name) == "" {
		return nil, badRequest("checklist[name] is missing")
	}
	var l *List
	err := a.st.tx(func(tx *sql.Tx) error {
		rev, err := nextRev(tx)
		if err != nil {
			return err
		}
		r, err := tx.Exec(`INSERT INTO lists(name,tags,created_at,updated_at,rev) VALUES(?,?,?,?,?)`, name,
			joinTags(q.p["checklist[tags]"]+","+strings.Join(tags, ",")), now(), now(), rev)
		if err != nil {
			return err
		}
		id, _ := r.LastInsertId()
		l, err = a.st.list(tx, id)
		return err
	})
	return l, err
}

func (a *App) updateList(q *req) (any, error) {
	if err := noPublic(q.p); err != nil {
		return nil, err
	}
	id, err := q.n("id")
	if err != nil {
		return nil, err
	}
	var l *List
	err = a.st.tx(func(tx *sql.Tx) error {
		if l, err = a.st.list(tx, id); err != nil {
			return err
		}
		name, tags := l.Name, l.TagsText
		if v := q.p.str("checklist[tags]"); v != nil {
			tags = *v
		}
		if v := q.p.str("checklist[name]"); v != nil {
			n, more, _, _ := smart(*v, time.Now().In(cfg.loc))
			if strings.TrimSpace(n) == "" {
				return badRequest("checklist[name] is empty")
			}
			name, tags = n, tags+","+strings.Join(more, ",")
		}
		archived := l.Archived
		if _, ok := q.p["checklist[archived]"]; ok {
			archived = q.p.on("checklist[archived]")
		}
		rev, err := nextRev(tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE lists SET name=?,tags=?,archived=?,updated_at=?,rev=? WHERE id=?`, name, joinTags(tags), archived, now(), rev, id); err != nil {
			return err
		}
		l, err = a.st.list(tx, id)
		return err
	})
	return l, err
}

func (a *App) deleteList(q *req) (any, error) {
	id, err := q.n("id")
	if err != nil {
		return nil, err
	}
	l, err := a.st.list(a.st.db, id)
	if err != nil {
		return nil, err
	}
	_, err = a.st.db.Exec(`UPDATE lists SET deleted_at=? WHERE id=?`, now(), id)
	return l, err
}

func (a *App) changes(q *req, listID int64) (any, error) {
	since, err := q.p.num("since")
	if err != nil {
		return nil, err
	}
	if since == nil {
		return nil, badRequest("since is missing: pass the rev of your last answer, or 0")
	}
	return a.st.changesSince(a.st.db, listID, *since)
}

func (a *App) getChanges(q *req) (any, error) {
	l, err := a.readable(q)
	if err != nil {
		return nil, err
	}
	return a.changes(q, l.ID)
}

func (a *App) search(q *req) (any, error) {
	s := strings.TrimSpace(q.p["q"])
	if s == "" {
		return []*Task{}, nil
	}
	cond := `t.deleted_at=0 AND t.list_id IN (SELECT id FROM lists WHERE deleted_at=0) AND ` + q.id.inLists("t.list_id")
	var args []any
	for _, w := range strings.Fields(s) {
		cond += ` AND t.content LIKE ? ESCAPE '\'`
		args = append(args, "%"+strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(w)+"%")
	}
	if !q.p.on("closed") {
		cond += ` AND t.status=0`
	}
	return a.st.tasks(a.st.db, false, `t.id IN (SELECT id FROM tasks t WHERE `+cond+` ORDER BY t.updated_at DESC LIMIT 100)`, args...)
}

// --- items ---

func (a *App) getTasks(q *req) (any, error) {
	l, err := a.readable(q)
	if err != nil {
		return nil, err
	}
	ts, err := a.st.tasks(a.st.db, q.p.on("with_notes"), "t.list_id=? AND t.deleted_at=0", l.ID)
	if err != nil {
		return nil, err
	}
	switch q.p["order"] {
	case "id:asc":
		sortTasks(ts, func(x, y *Task) bool { return x.ID < y.ID })
	case "id:desc":
		sortTasks(ts, func(x, y *Task) bool { return x.ID > y.ID })
	case "updated_at:asc":
		sortTasks(ts, func(x, y *Task) bool { return x.updated < y.updated })
	}
	return ts, nil
}

func (a *App) oneTask(q *req) (*Task, error) {
	l, err := a.readable(q)
	if err != nil {
		return nil, err
	}
	tid, err := q.n("tid")
	if err != nil {
		return nil, err
	}
	return a.st.task(a.st.db, l.ID, tid)
}

// getTask returns the item followed by its parents up to the root.
func (a *App) getTask(q *req) (any, error) {
	t, err := a.oneTask(q)
	if err != nil {
		return nil, err
	}
	if t.BacklinkIDs, err = a.backlinks(q, t.ID); err != nil {
		return nil, err
	}
	out := []*Task{t}
	for t.ParentID != 0 && len(out) < 1000 {
		if t, err = a.st.task(a.st.db, t.ListID, t.ParentID); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if !q.p.on("with_notes") {
		for _, t := range out {
			t.Notes = nil
		}
	}
	return out, nil
}

// backlinks returns the items that link to an item, in text or notes.
func (a *App) backlinks(q *req, id int64) ([]int64, error) {
	link := fmt.Sprintf("](/item/%d)", id)
	rows, err := a.st.db.Query(`SELECT t.id FROM tasks t JOIN lists l ON l.id=t.list_id AND l.deleted_at=0
		WHERE t.deleted_at=0 AND (instr(t.content,?) OR t.id IN (SELECT task_id FROM notes WHERE instr(comment,?))) AND `+q.id.inLists("t.list_id")+` ORDER BY t.id`, link, link)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var n int64
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (a *App) fields(p params) (f taskFields, err error) {
	today := time.Now().In(cfg.loc)
	f.content = p.str("task[content]")
	if f.tags = p.str("task[tags]"); f.tags == nil {
		f.tags = p.str("task[tags_as_text]")
	}
	if f.parent, err = p.num("task[parent_id]"); err != nil {
		return
	}
	if f.priority, err = p.num("task[priority]"); err != nil {
		return
	}
	if f.status, err = p.num("task[status]"); err != nil {
		return
	}
	pos, err := p.num("task[position]")
	if err != nil {
		return f, err
	}
	if pos != nil {
		f.place.pos, f.placed = int(max(*pos, 1)), true
	}
	if f.place.after, err = p.num("after_id"); err != nil {
		return
	}
	f.placed = f.placed || f.place.after != nil
	d := p.str("task[due_date]")
	if d == nil {
		d = p.str("task[due]")
	}
	if d != nil {
		due, ok := parseDue(*d, today)
		if !ok {
			return f, badRequest("due date not understood: " + *d)
		}
		f.due = &due
	}
	if p.on("parse") && f.content != nil {
		c, tags, due, prio := smart(*f.content, today)
		f.content = &c
		if tags != nil {
			t := strings.Join(tags, ",")
			if f.tags != nil {
				t = *f.tags + "," + t
			}
			f.tags = &t
		}
		if due != nil {
			f.due = due
		}
		if prio != nil {
			f.priority = prio
		}
	}
	return f, nil
}

// change runs f on one item in a transaction and returns the item afterwards.
func (a *App) change(q *req, f func(tx *sql.Tx, list, id int64) error) (*Task, error) {
	list, err := q.n("id")
	if err != nil {
		return nil, err
	}
	id, err := q.n("tid")
	if err != nil {
		return nil, err
	}
	var t *Task
	err = a.st.tx(func(tx *sql.Tx) error {
		if _, err := a.st.list(tx, list); err != nil {
			return err
		}
		if err := f(tx, list, id); err != nil {
			return err
		}
		t, err = a.st.task(tx, list, id)
		return err
	})
	return t, err
}

func (a *App) postTask(q *req) (any, error) {
	list, err := q.n("id")
	if err != nil {
		return nil, err
	}
	f, err := a.fields(q.p)
	if err != nil {
		return nil, err
	}
	if f.content == nil {
		return nil, badRequest("task[content] is missing")
	}
	if q.id.addOnly && f.status != nil && *f.status != 0 { // could close the parent
		return nil, badRequest("add-only keys can only add open items")
	}
	var t *Task
	err = a.st.tx(func(tx *sql.Tx) error {
		if _, err := a.st.list(tx, list); err != nil {
			return err
		}
		id, err := a.st.createTask(tx, list, f)
		if err != nil {
			return err
		}
		t, err = a.st.task(tx, list, id)
		return err
	})
	if err == nil && t.Status == 0 {
		a.wantTitle(t.ID, t.Content, q.r.Host)
		a.wantPreview(t.Content, q.r.Host)
	}
	if err == nil && q.id.addOnly {
		return receipt(t), nil
	}
	return t, err
}

// receipt is the answer for add-only keys: only what they have sent. Position
// or parent would tell something about the rest of the list.
func receipt(t *Task) map[string]any {
	return map[string]any{"id": t.ID, "checklist_id": t.ListID, "content": t.Content}
}

func (a *App) putTask(q *req) (any, error) {
	f, err := a.fields(q.p)
	if err != nil {
		return nil, err
	}
	old := ""
	t, err := a.change(q, func(tx *sql.Tx, list, id int64) error {
		if f.content != nil {
			if err := tx.QueryRow(`SELECT content FROM tasks WHERE id=?`, id).Scan(&old); err != nil && err != sql.ErrNoRows {
				return err
			}
		}
		if q.p.on("parse") && f.tags != nil && q.p.str("task[tags]") == nil { // typed #tags are added to the existing ones
			t, err := a.st.task(tx, list, id)
			if err != nil {
				return err
			}
			s := t.TagsText + "," + *f.tags
			f.tags = &s
		}
		return a.st.updateTask(tx, list, id, f)
	})
	if err == nil && f.content != nil && firstLink(t.Content) != firstLink(old) {
		a.wantPreview(t.Content, q.r.Host)
	}
	return t, err
}

func (a *App) statusFunc(status int) apiFunc {
	return func(q *req) (any, error) {
		var out []*Task
		_, err := a.change(q, func(tx *sql.Tx, list, id int64) error {
			if err := a.st.setStatus(tx, list, id, status); err != nil {
				return err
			}
			var err error
			out, err = a.st.tasks(tx, false, `t.deleted_at=0 AND t.id IN (`+subtreeSQL+`SELECT id FROM sub)`, id)
			sortTasks(out, func(x, y *Task) bool { return x.ID == id && y.ID != id })
			return err
		})
		return out, err
	}
}

func (a *App) deleteTask(q *req) (any, error) {
	list, err := q.n("id")
	if err != nil {
		return nil, err
	}
	id, err := q.n("tid")
	if err != nil {
		return nil, err
	}
	var t *Task
	err = a.st.tx(func(tx *sql.Tx) error {
		if t, err = a.st.task(tx, list, id); err != nil {
			return err
		}
		return a.st.deleteTask(tx, list, id)
	})
	if t != nil {
		t.Deleted = true
	}
	return t, err
}

func (a *App) restoreTask(q *req) (any, error) { return a.change(q, a.st.restoreTask) }

func (a *App) moveTask(q *req) (any, error) {
	list, err := q.n("id")
	if err != nil {
		return nil, err
	}
	id, err := q.n("tid")
	if err != nil {
		return nil, err
	}
	to, err := q.p.num("to_checklist_id")
	if err != nil {
		return nil, err
	}
	below, err := q.p.num("parent_id")
	if err != nil {
		return nil, err
	}
	if below == nil {
		below = new(int64)
	}
	if to == nil || *to == list {
		return nil, badRequest("to_checklist_id must be another list")
	}
	if !q.id.mayUse(*to) {
		return nil, errScope
	}
	var t *Task
	err = a.st.tx(func(tx *sql.Tx) error {
		if err := a.st.moveToList(tx, list, id, *to, *below); err != nil {
			return err
		}
		t, err = a.st.task(tx, *to, id)
		return err
	})
	return t, err
}

func (a *App) postTags(q *req) (any, error) {
	list, err := q.n("id")
	if err != nil {
		return nil, err
	}
	ids := []int64{}
	for _, s := range append([]string{q.r.PathValue("tid")}, splitTags(q.p["task_ids"])...) {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, badRequest("task_ids must be numbers")
		}
		ids = append(ids, n)
	}
	out := []*Task{}
	err = a.st.tx(func(tx *sql.Tx) error {
		for _, id := range ids {
			t, err := a.st.task(tx, list, id)
			if err != nil {
				return err
			}
			tags := strings.Join(strings.Fields(strings.ReplaceAll(q.p["tags"], ",", " ")), ",")
			if del := q.p["delete_tag"]; del != "" {
				var keep []string
				for _, x := range splitTags(t.TagsText) {
					if x != del {
						keep = append(keep, x)
					}
				}
				tags = strings.Join(keep, ",")
			}
			if err := a.st.updateTask(tx, list, id, taskFields{tags: &tags}); err != nil {
				return err
			}
			if t, err = a.st.task(tx, list, id); err != nil {
				return err
			}
			out = append(out, t)
		}
		return nil
	})
	return out, err
}

func (a *App) importText(q *req) (any, error) {
	list, err := q.n("id")
	if err != nil {
		return nil, err
	}
	nodes := parseOutline(q.p["import_content"], q.p["separate_with_empty_line"])
	if len(nodes) == 0 {
		return nil, badRequest("import_content is empty")
	}
	if q.p.on("replace_existing") {
		return nil, badRequest("replace_existing is not supported")
	}
	parent, err := q.p.num("parent_id")
	if err != nil {
		return nil, err
	}
	pos, err := q.p.num("position")
	if err != nil {
		return nil, err
	}
	after, err := q.p.num("after_id")
	if err != nil {
		return nil, err
	}
	status, err := q.p.num("status")
	if err != nil {
		return nil, err
	}
	if q.id.addOnly && status != nil && *status != 0 {
		return nil, badRequest("add-only keys can only add open items")
	}
	zero := int64(0)
	if parent == nil {
		parent = &zero
	}
	if after == nil && pos == nil {
		after = &zero // imports go to the top of the list
	}
	var ids []any
	var out []*Task
	err = a.st.tx(func(tx *sql.Tx) error {
		if _, err := a.st.list(tx, list); err != nil {
			return err
		}
		var add func(ns []*node, parent int64, p place) error
		add = func(ns []*node, parent int64, p place) error {
			for _, n := range ns {
				f, err := a.fields(params{"task[content]": n.text, "parse": map[bool]string{true: "1"}[q.p.on("parse_tasks")]})
				if err != nil {
					return err
				}
				f.parent, f.place = &parent, p
				if len(ids) == 0 {
					f.status = status
				}
				id, err := a.st.createTask(tx, list, f)
				if err != nil {
					return err
				}
				ids = append(ids, id)
				if err := add(n.kids, id, place{}); err != nil {
					return err
				}
				p = place{after: &id}
			}
			return nil
		}
		p := place{after: after}
		if after == nil {
			p.pos = int(*pos)
		}
		if err := add(nodes, *parent, p); err != nil {
			return err
		}
		if n := q.p["import_content_note"]; n != "" {
			if _, err := tx.Exec(`INSERT INTO notes(task_id,comment,created_at,updated_at) VALUES(?,?,?,?)`, ids[0], n, now(), now()); err != nil {
				return err
			}
		}
		out, err = a.st.tasks(tx, true, `t.list_id=? AND t.id BETWEEN ? AND ?`, list, ids[0], ids[len(ids)-1])
		return err
	})
	sortTasks(out, func(x, y *Task) bool { return x.ID < y.ID })
	if err == nil {
		for _, t := range out {
			if t.Status == 0 {
				a.wantTitle(t.ID, t.Content, q.r.Host)
				a.wantPreview(t.Content, q.r.Host)
			}
		}
	}
	if err == nil && q.id.addOnly {
		rs := []any{}
		for _, t := range out {
			rs = append(rs, receipt(t))
		}
		return rs, nil
	}
	return out, err
}

// --- notes ---

func (a *App) postNote(q *req) (any, error) {
	c := strings.TrimSpace(q.p["comment[comment]"])
	if c == "" {
		return nil, badRequest("comment[comment] is missing")
	}
	t, err := a.change(q, func(tx *sql.Tx, list, id int64) error {
		if err := bumpTask(tx, list, id); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO notes(task_id,comment,created_at,updated_at) VALUES(?,?,?,?)`, id, c, now(), now())
		return err
	})
	if err != nil {
		return nil, err
	}
	return (*t.Notes)[len(*t.Notes)-1], nil
}

func (a *App) changeNote(q *req) (any, error) {
	nid, err := q.n("nid")
	if err != nil {
		return nil, err
	}
	find := func(t *Task) *Note {
		for _, n := range *t.Notes {
			if n.ID == nid {
				return n
			}
		}
		return nil
	}
	var note *Note
	t, err := a.change(q, func(tx *sql.Tx, list, id int64) error {
		t, err := a.st.task(tx, list, id)
		if err != nil {
			return err
		}
		if note = find(t); note == nil {
			return errNotFound
		}
		if err := bumpTask(tx, list, id); err != nil {
			return err
		}
		if q.r.Method == "DELETE" {
			_, err = tx.Exec(`DELETE FROM notes WHERE id=?`, nid)
			return err
		}
		c := strings.TrimSpace(q.p["comment[comment]"])
		if c == "" {
			return badRequest("comment[comment] is missing")
		}
		_, err = tx.Exec(`UPDATE notes SET comment=?,updated_at=? WHERE id=?`, c, now(), nid)
		return err
	})
	if err != nil {
		return nil, err
	}
	if n := find(t); n != nil {
		note = n
	}
	return note, nil
}

// --- API keys and webhooks ---

func (a *App) getKeys(*req) (any, error) {
	rows, err := a.st.db.Query(`SELECT id,name,read_only,add_only,lists,created_at FROM api_keys ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []any{}
	for rows.Next() {
		var id, c int64
		var name, lists string
		var ro, add bool
		if err := rows.Scan(&id, &name, &ro, &add, &lists, &c); err != nil {
			return nil, err
		}
		var ids []int64 // null = all lists
		if lists != "" {
			ids, _ = parseIDs(lists)
		}
		out = append(out, map[string]any{"id": id, "name": name, "read_only": ro, "add_only": add, "lists": ids, "created_at": stamp(c)})
	}
	return out, rows.Err()
}

func (a *App) createKey(q *req) (any, error) {
	name := strings.TrimSpace(q.p["name"])
	if name == "" {
		return nil, badRequest("name is missing")
	}
	if q.p.on("read_only") && q.p.on("add_only") {
		return nil, badRequest("a key is either read_only or add_only")
	}
	lists := ""
	if v := q.p.str("lists"); v != nil {
		ids, err := parseIDs(*v)
		if err != nil {
			return nil, err
		}
		if len(ids) == 0 { // never create a key for everything by mistake
			return nil, badRequest("lists is empty: choose lists, or leave it out for all")
		}
		for _, id := range ids {
			if _, err := a.st.list(a.st.db, id); err != nil {
				return nil, badRequest(fmt.Sprintf("there is no list %d", id))
			}
		}
		lists = joinIDs(ids)
	}
	key := randomToken()
	r, err := a.st.db.Exec(`INSERT INTO api_keys(name,hash,read_only,add_only,lists,created_at) VALUES(?,?,?,?,?,?)`, name, hash(key), q.p.on("read_only"), q.p.on("add_only"), lists, now())
	if err != nil {
		return nil, err
	}
	id, _ := r.LastInsertId()
	return map[string]any{"id": id, "name": name, "key": key}, nil // shown once, only the hash is stored
}

func (a *App) deleteRow(q *req, table string) (any, error) {
	id, err := q.n("id")
	if err != nil {
		return nil, err
	}
	r, err := a.st.db.Exec(`DELETE FROM `+table+` WHERE id=?`, id)
	if err != nil {
		return nil, err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return nil, errNotFound
	}
	if table == "api_keys" {
		if _, err := a.st.db.Exec(`DELETE FROM tokens WHERE kind=?`, fmt.Sprintf("key:%d", id)); err != nil {
			return nil, err
		}
	}
	return map[string]int64{"deleted": id}, nil
}

func (a *App) createHook(q *req) (any, error) {
	u, err := url.Parse(q.p["url"])
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, badRequest("url must be an http(s) address")
	}
	list, err := q.p.num("checklist_id")
	if err != nil {
		return nil, err
	}
	h := &hook{URL: u.String(), secret: randomToken()}
	if list != nil && *list != 0 {
		if _, err := a.st.list(a.st.db, *list); err != nil {
			return nil, err
		}
		h.ListID = *list
	}
	if h.LastRev, err = currentRev(a.st.db); err != nil {
		return nil, err
	}
	r, err := a.st.db.Exec(`INSERT INTO webhooks(url,list_id,secret,last_rev) VALUES(?,?,?,?)`, h.URL, h.ListID, h.secret, h.LastRev)
	if err != nil {
		return nil, err
	}
	h.ID, _ = r.LastInsertId()
	return map[string]any{"id": h.ID, "url": h.URL, "checklist_id": h.ListID, "secret": h.secret}, nil
}
