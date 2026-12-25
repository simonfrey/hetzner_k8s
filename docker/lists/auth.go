package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const cookieName = "lists_session"

type identity struct {
	kind     string // "", "web", "api"
	readOnly bool
	list     int64 // not 0: may only read the items of this list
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
	var ro bool
	if a.st.db.QueryRow(`SELECT read_only FROM api_keys WHERE hash=?`, hash(key)).Scan(&ro) != nil {
		return identity{}, false
	}
	return identity{kind: "api", readOnly: ro}, true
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

// Token lifetimes: web session 90 days, API token 1 day (as in Checkvist).
func (a *App) token(tok string, maxAge int64) (identity, bool) {
	var kind string
	var created int64
	if a.st.db.QueryRow(`SELECT kind,created_at FROM tokens WHERE hash=?`, hash(tok)).Scan(&kind, &created) != nil {
		return identity{}, false
	}
	if kind == "web" {
		maxAge = 90 * 86400
	}
	if now()-created > maxAge {
		return identity{}, false
	}
	return identity{kind: strings.TrimSuffix(kind, "-ro"), readOnly: strings.HasSuffix(kind, "-ro")}, true
}

func (a *App) newToken(id identity) (string, error) {
	kind := id.kind
	if id.readOnly {
		kind += "-ro"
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
			return identity{"api", true, cfg.siteList}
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

func (a *App) setCookie(w http.ResponseWriter, v string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: v, Path: "/", MaxAge: maxAge, HttpOnly: true, Secure: !cfg.insecureCookie, SameSite: http.SameSiteLaxMode})
}
