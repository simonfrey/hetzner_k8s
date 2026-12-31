// Command sec-lookup answers exact questions about security records: CVE, CWE,
// CAPEC, ATT&CK and Sigma. Open WebUI offers it to the models as a tool. All
// data comes from the official sources; nothing is stored on disk.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

//go:embed openapi.json
var openAPI []byte

// userError is a mistake in the question. The model sees the text and can
// correct itself.
type userError string

func (e userError) Error() string { return string(e) }

type server struct {
	data *store
	cves *cveClient
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	s := &server{data: newStore(officialSources), cves: newCVEClient()}
	go s.data.keepFresh(ctx)

	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	h := &http.Server{Addr: addr, Handler: s.routes(), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 2 * time.Minute}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		h.Shutdown(c)
	}()
	log.Printf("listening on %s", addr)
	if err := h.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { reply(w, s.data.status()) })
	mux.HandleFunc("GET /openapi.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(openAPI)
	})
	handle := func(path string, f func(r *http.Request) (any, error)) {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			result, err := f(r)
			var mistake userError
			switch {
			case errors.As(err, &mistake):
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte(mistake))
			case err != nil:
				log.Printf("%s: %v", path, err)
				w.WriteHeader(http.StatusBadGateway)
				w.Write([]byte("The source did not answer: " + err.Error()))
			default:
				reply(w, result)
			}
		})
	}
	handle("/cve", func(r *http.Request) (any, error) {
		return s.lookupCVE(r.Context(), r.FormValue("id"))
	})
	handle("/cves", func(r *http.Request) (any, error) {
		return s.searchCVEs(r.Context(), cveSearch{
			Keywords: r.FormValue("keywords"), Severity: r.FormValue("severity"),
			Year: number(r, "year", 0), ExploitedOnly: strings.EqualFold(r.FormValue("exploited_only"), "true"),
			Limit: clamp(number(r, "limit", 10), 1, 30),
		})
	})
	handle("/weakness", func(r *http.Request) (any, error) { return s.data.weakness(r.FormValue("query")) })
	handle("/technique", func(r *http.Request) (any, error) { return s.data.technique(r.FormValue("query")) })
	handle("/sigma", func(r *http.Request) (any, error) {
		return s.data.sigma(sigmaSearch{
			Query: r.FormValue("query"), Technique: r.FormValue("technique"),
			Product: r.FormValue("product"), Level: r.FormValue("level"),
			Limit: clamp(number(r, "limit", 10), 1, 30),
		})
	})
	return mux
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	e.Encode(v)
}

// number accepts "5" and "5.0", because models send both.
func number(r *http.Request, name string, fallback int) int {
	f, err := strconv.ParseFloat(strings.TrimSpace(r.FormValue(name)), 64)
	if err != nil || f < 0 || f > 1e6 {
		return fallback
	}
	return int(f)
}

func clamp(n, low, high int) int { return max(low, min(n, high)) }

// shorten cuts at a rune boundary.
func shorten(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n])) + " […]"
}
