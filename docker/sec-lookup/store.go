package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

type sources struct{ CWE, CAPEC, Attack, Sigma, KEV string }

var officialSources = sources{
	CWE:    "https://cwe.mitre.org/data/xml/cwec_latest.xml.zip",
	CAPEC:  "https://capec.mitre.org/data/xml/capec_latest.xml",
	Attack: "https://raw.githubusercontent.com/mitre-attack/attack-stix-data/master/enterprise-attack/enterprise-attack.json",
	Sigma:  "https://github.com/SigmaHQ/sigma/releases/latest/download/sigma_all_rules.zip",
	// The official mirror: www.cisa.gov refuses requests from data centres.
	KEV: "https://raw.githubusercontent.com/cisagov/kev-data/HEAD/known_exploited_vulnerabilities.json",
}

const (
	refreshEvery = 24 * time.Hour
	firstRetry   = 2 * time.Minute
	maxDownload  = 200 << 20
	userAgent    = "sec-lookup/1.0"
)

// store holds the catalogues in memory. A refresh replaces a whole catalogue
// or, if it fails, leaves the old one.
type store struct {
	src    sources
	client *http.Client
	due    map[string]time.Time // only used by refresh

	mu         sync.RWMutex
	cwe        map[string]*weakness
	capec      map[string]*weakness
	techniques map[string]*technique
	rules      []*rule
	kev        map[string]kevEntry
	loaded     map[string]string
}

func newStore(src sources) *store {
	return &store{src: src, client: &http.Client{Timeout: 3 * time.Minute}, due: map[string]time.Time{}, loaded: map[string]string{}}
}

func (s *store) keepFresh(ctx context.Context) {
	retry := firstRetry
	for {
		wait := time.Hour // to look for catalogues that are due
		if s.refresh(ctx) {
			retry = firstRetry
		} else {
			wait, retry = retry, min(2*retry, time.Hour)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// refresh loads the catalogues that are due, one after the other to keep the
// memory peak low. It reports whether all of them worked.
func (s *store) refresh(ctx context.Context) bool {
	ok := true
	load := func(name, url string, use func([]byte) (int, func(), error)) {
		if ctx.Err() != nil || time.Now().Before(s.due[name]) {
			return
		}
		body, err := s.download(ctx, url)
		var n int
		var set func()
		if err == nil {
			n, set, err = use(body)
		}
		if err == nil && n == 0 {
			err = fmt.Errorf("no entries found")
		}
		if err != nil {
			log.Printf("loading %s: %v", name, err)
			ok = false
			return
		}
		s.due[name] = time.Now().Add(refreshEvery)
		s.mu.Lock()
		set()
		s.loaded[name] = fmt.Sprintf("%d entries, loaded %s", n, time.Now().UTC().Format("2006-01-02 15:04 UTC"))
		s.mu.Unlock()
		log.Printf("%s: %d entries", name, n)
		debug.FreeOSMemory()
	}
	load("CISA KEV", s.src.KEV, func(b []byte) (int, func(), error) {
		v, err := parseKEV(b)
		return len(v), func() { s.kev = v }, err
	})
	load("CWE", s.src.CWE, func(b []byte) (int, func(), error) {
		x, err := unzipOne(b, ".xml")
		if err != nil {
			return 0, nil, err
		}
		v, err := parseCatalogue(bytes.NewReader(x), "Weakness", "CWE-")
		return len(v), func() { s.cwe = v }, err
	})
	load("CAPEC", s.src.CAPEC, func(b []byte) (int, func(), error) {
		v, err := parseCatalogue(bytes.NewReader(b), "Attack_Pattern", "CAPEC-")
		return len(v), func() { s.capec = v }, err
	})
	load("ATT&CK", s.src.Attack, func(b []byte) (int, func(), error) {
		v, err := parseAttack(b)
		return len(v), func() { s.techniques = v }, err
	})
	load("Sigma", s.src.Sigma, func(b []byte) (int, func(), error) {
		v, err := parseSigma(b)
		return len(v), func() { s.rules = v }, err
	})
	return ok
}

func (s *store) download(ctx context.Context, url string) ([]byte, error) {
	return get(ctx, s.client, url, maxDownload)
}

func get(ctx context.Context, client *http.Client, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, statusError(resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err == nil && int64(len(body)) > limit {
		err = fmt.Errorf("answer is larger than %d bytes", limit)
	}
	return body, err
}

type statusError int

func (e statusError) Error() string { return fmt.Sprintf("status %d", int(e)) }

func (s *store) status() map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := map[string]string{"status": "ok"}
	for k, v := range s.loaded {
		out[k] = v
	}
	return out
}

func notLoaded(name string) error {
	return fmt.Errorf("%s is still being loaded, try again in a minute", name)
}

// words splits a search into lower-case words.
func words(s string) []string { return strings.Fields(strings.ToLower(s)) }

func containsAll(text string, all []string) bool {
	for _, w := range all {
		if !strings.Contains(text, w) {
			return false
		}
	}
	return true
}
