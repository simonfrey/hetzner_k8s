package main

import (
	"archive/zip"
	"bytes"
	"log"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

type rule struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Level       string   `json:"level"`
	Status      string   `json:"status,omitempty"`
	LogSource   string   `json:"logsource"`
	Techniques  []string `json:"techniques,omitempty"`
	Description string   `json:"description,omitempty"`
	YAML        string   `json:"yaml,omitempty"`
	search      string
}

type sigmaSearch struct {
	Query, Technique, Product, Level string
	Limit                            int
}

type sigmaAnswer struct {
	Total   int    `json:"total_matches"`
	Note    string `json:"note"`
	Licence string `json:"licence"`
	Rules   []rule `json:"rules"`
}

var levels = map[string]int{"critical": 5, "high": 4, "medium": 3, "low": 2, "informational": 1}

// parseSigma reads the release archive of SigmaHQ.
func parseSigma(body []byte) ([]*rule, error) {
	z, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return nil, err
	}
	var out []*rule
	skipped := 0
	for _, f := range z.File {
		if !strings.HasSuffix(f.Name, ".yml") {
			continue
		}
		b, err := readZipped(f, 1<<20)
		if err != nil {
			return nil, err
		}
		var y struct {
			ID, Title, Level, Status, Description string
			Tags                                  []string
			LogSource                             struct{ Product, Category, Service string } `yaml:"logsource"`
		}
		if yaml.Unmarshal(b, &y) != nil || y.Title == "" || y.ID == "" {
			skipped++
			continue
		}
		r := &rule{ID: strings.ToLower(y.ID), Title: y.Title, Level: y.Level, Status: y.Status,
			Description: shorten(strings.TrimSpace(y.Description), 300), YAML: string(b), search: strings.ToLower(string(b))}
		var where []string
		for _, w := range []string{y.LogSource.Product, y.LogSource.Category, y.LogSource.Service} {
			if w != "" {
				where = append(where, w)
			}
		}
		r.LogSource = strings.Join(where, "/")
		for _, t := range y.Tags {
			if id, ok := strings.CutPrefix(strings.ToLower(t), "attack."); ok && techniqueID.MatchString(id) {
				r.Techniques = append(r.Techniques, strings.ToUpper(id))
			}
		}
		out = append(out, r)
	}
	if skipped > 0 {
		log.Printf("Sigma: skipped %d files without title or ID", skipped)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if levels[out[i].Level] != levels[out[j].Level] {
			return levels[out[i].Level] > levels[out[j].Level]
		}
		return out[i].Title < out[j].Title
	})
	return out, nil
}

// covers reports whether a rule is tagged with a technique; a technique
// includes its sub-techniques.
func (r *rule) covers(id string) bool {
	for _, t := range r.Techniques {
		if t == id || strings.HasPrefix(t, id+".") {
			return true
		}
	}
	return false
}

var uuid = regexp.MustCompile(`(?i)^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

func (s *store) sigma(q sigmaSearch) (any, error) {
	q.Query, q.Technique = strings.TrimSpace(q.Query), strings.ToUpper(strings.TrimSpace(q.Technique))
	q.Product, q.Level = strings.ToLower(strings.TrimSpace(q.Product)), strings.ToLower(strings.TrimSpace(q.Level))
	if q.Query == "" && q.Technique == "" {
		return nil, userError("Give a query or a technique.")
	}
	if q.Technique != "" && !techniqueID.MatchString(q.Technique) {
		return nil, userError("technique must be an ATT&CK ID such as T1059.001.")
	}
	if q.Level != "" && levels[q.Level] == 0 {
		return nil, userError("level must be one of informational, low, medium, high, critical.")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.rules == nil {
		return nil, notLoaded("Sigma")
	}
	find := words(q.Query)
	var inTitle, elsewhere []*rule
	for _, r := range s.rules {
		if uuid.MatchString(q.Query) {
			if r.ID == strings.ToLower(q.Query) {
				inTitle = append(inTitle, r)
			}
			continue
		}
		if q.Technique != "" && !r.covers(q.Technique) ||
			q.Product != "" && !strings.Contains(r.LogSource, q.Product) ||
			levels[r.Level] < levels[q.Level] || !containsAll(r.search, find) {
			continue
		}
		if containsAll(strings.ToLower(r.Title), find) {
			inTitle = append(inTitle, r)
		} else {
			elsewhere = append(elsewhere, r)
		}
	}
	hits := append(inTitle, elsewhere...)
	a := sigmaAnswer{Total: len(hits), Rules: []rule{}, Licence: "Detection Rule License 1.1: keep the author when you pass a rule on.",
		Note: "Search for an id to get the full rule."}
	full := len(hits) <= 3
	if full {
		a.Note = "Full rules included."
	}
	if len(hits) == 0 {
		a.Note = "Nothing found. Try fewer words or leave out a filter."
	}
	for _, r := range hits[:min(len(hits), q.Limit)] {
		c := *r
		if !full {
			c.YAML = ""
		}
		a.Rules = append(a.Rules, c)
	}
	return a, nil
}
