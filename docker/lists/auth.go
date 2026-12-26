package main

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const cookieName = "lists_session"

type identity struct {
	kind     string // "", "web", "api"
	readOnly bool
	addOnly  bool    // may add, but not read, change or delete anything
	lists    []int64 // not nil: may only use these lists
	key      int64   // the API key this login comes from, 0 = account password
	list     int64   // not 0: may only read the items of this list
	renew    bool    // browser session: time to extend the cookie
}

// mayUse reports whether the login covers a list.
func (id identity) mayUse(list int64) bool { return id.lists == nil || slices.Contains(id.lists, list) }

// inLists is an SQL condition that limits column to the lists of the login.
// The ids are numbers from our own table, so they are safe to put in.
func (id identity) inLists(column string) string {
	if id.lists == nil {
		return "1=1"
	}
	return column + " IN (" + joinIDs(id.lists) + ")"
}

func joinIDs(ids []int64) string {
	var s []string
	for _, n := range ids {
		s = append(s, strconv.FormatInt(n, 10))
	}
	return strings.Join(s, ",")
}

// parseIDs reads "1,2". The result is never nil, so a broken value allows no
// list instead of all.
func parseIDs(s string) ([]int64, error) {
	out := []int64{}
	for _, x := range splitTags(s) {
		n, err := strconv.ParseInt(x, 10, 64)
		if err != nil {
			return []int64{}, badRequest("lists must be list ids")
		}
		out = append(out, n)
	}
	return out, nil
}

type failure struct {
	n     int
	until time.Time
}

func hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func randomToken() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func equal(a, b string) bool {
	x, y := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(x[:], y[:]) == 1
}

// clientIP: Traefik appends the peer address, so only the last hop is trusted.
func clientIP(r *http.Request) string {
	if x := r.Header.Get("X-Forwarded-For"); x != "" {
		p := strings.Split(x, ",")
		return strings.TrimSpace(p[len(p)-1])
	}
	h, _, _ := net.SplitHostPort(r.RemoteAddr)
	return h
}

func (a *App) blocked(ip string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.fails[ip]
	return f != nil && f.n >= 10 && time.Now().Before(f.until)
}

func (a *App) failed(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, f := range a.fails {
		if time.Now().After(f.until) {
			delete(a.fails, k)
		}
	}
	f := a.fails[ip]
	if f == nil {
		f = &failure{}
		a.fails[ip] = f
	}
	f.n++
	f.until = time.Now().Add(10 * time.Minute)
}

func (a *App) apiKey(key string) (identity, bool) {
	return a.keyWhere("hash=?", hash(key))
}

func (a *App) keyWhere(cond string, arg any) (identity, bool) {
	id := identity{kind: "api"}
	var lists string
	if a.st.db.QueryRow(`SELECT id,read_only,add_only,lists FROM api_keys WHERE `+cond, arg).Scan(&id.key, &id.readOnly, &id.addOnly, &lists) != nil {
		return identity{}, false
	}
	if lists != "" {
		id.lists, _ = parseIDs(lists)
	}
	return id, true
}

// checkLogin accepts the account password or an API key as the secret.
func (a *App) checkLogin(user, secret string) (identity, bool) {
	if !equal(strings.ToLower(user), strings.ToLower(cfg.username)) {
		return identity{}, false
	}
	if equal(secret, cfg.password) {
		return identity{kind: "api"}, true
	}
	return a.apiKey(secret)
}

// A browser stays signed in for this long after its last use; 400 days is the
// most that browsers keep a cookie. API tokens last 1 day, as in Checkvist.
const webSession = 400 * 86400

// For a browser session created_at is the day of its last use.
func (a *App) token(tok string, maxAge int64) (identity, bool) {
	var kind string
	var created int64
	if a.st.db.QueryRow(`SELECT kind,created_at FROM tokens WHERE hash=?`, hash(tok)).Scan(&kind, &created) != nil {
		return identity{}, false
	}
	if kind == "web" {
		maxAge = webSession
	}
	if now()-created > maxAge {
		return identity{}, false
	}
	// Tokens of a key always have the rights the key has now, and end with it.
	if key, ok := strings.CutPrefix(kind, "key:"); ok {
		return a.keyWhere("id=?", key)
	}
	return identity{kind: kind, renew: kind == "web" && now()-created > 86400}, true
}

func (a *App) newToken(id identity) (string, error) {
	kind := id.kind
	if id.key != 0 {
		kind = "key:" + strconv.FormatInt(id.key, 10)
	}
	t := randomToken()
	_, err := a.st.db.Exec(`INSERT INTO tokens VALUES(?,?,?)`, hash(t), kind, now())
	return t, err
}

func (a *App) identify(r *http.Request, p params) identity {
	ip := clientIP(r)
	tok := r.Header.Get("X-Client-Token")
	if tok == "" {
		tok = p["token"]
	}
	if b, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && tok == "" {
		tok = b
	}
	if tok != "" {
		if a.blocked(ip) {
			return identity{}
		}
		if id, ok := a.token(tok, 86400); ok && id.kind == "api" {
			return id
		}
		// Only accepted here, not as a login, so it can never become a wider token.
		if cfg.siteKey != "" && equal(tok, cfg.siteKey) {
			return identity{kind: "api", readOnly: true, list: cfg.siteList}
		}
		if id, ok := a.apiKey(tok); ok {
			return id
		}
		a.failed(ip)
		return identity{}
	}
	if u, pw, ok := r.BasicAuth(); ok {
		if a.blocked(ip) {
			return identity{}
		}
		id, ok := a.checkLogin(u, pw)
		if !ok {
			a.failed(ip)
		}
		return id
	}
	if c, err := r.Cookie(cookieName); err == nil {
		if id, ok := a.token(c.Value, 0); ok && id.kind == "web" && (r.Method == "GET" || r.Method == "HEAD" || sameOrigin(r)) {
			return id
		}
	}
	return identity{}
}

// sameOrigin blocks cross-site writes with the session cookie.
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		s := r.Header.Get("Sec-Fetch-Site")
		return s == "same-origin"
	}
	u, err := url.Parse(o)
	return err == nil && u.Host == r.Host
}

// extend prolongs a browser session that is in use.
func (a *App) extend(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return
	}
	if _, err := a.st.db.Exec(`UPDATE tokens SET created_at=? WHERE hash=?`, now(), hash(c.Value)); err == nil {
		a.setCookie(w, c.Value, webSession)
	}
}

// endOldSessions signs everyone out when the password is not the one of the
// last start. API keys and their tokens stay.
func (s *Store) endOldSessions(password string) error {
	k, err := pbkdf2.Key(sha256.New, password, []byte("lists-sessions"), 200000, 32)
	if err != nil {
		return err
	}
	return s.tx(func(tx *sql.Tx) error {
		var old string
		err := tx.QueryRow(`SELECT v FROM meta WHERE k='password_check'`).Scan(&old)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if old == hex.EncodeToString(k) {
			return nil
		}
		if old != "" {
			if _, err := tx.Exec(`DELETE FROM tokens WHERE kind NOT LIKE 'key:%'`); err != nil {
				return err
			}
		}
		_, err = tx.Exec(`INSERT OR REPLACE INTO meta VALUES('password_check',?)`, hex.EncodeToString(k))
		return err
	})
}

func (a *App) setCookie(w http.ResponseWriter, v string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: v, Path: "/", MaxAge: maxAge, HttpOnly: true, Secure: !cfg.insecureCookie, SameSite: http.SameSiteLaxMode})
}
