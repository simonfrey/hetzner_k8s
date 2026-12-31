package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

type technique struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	URL         string   `json:"url"`
	Tactics     []string `json:"tactics,omitempty"`
	Platforms   []string `json:"platforms,omitempty"`
	Description string   `json:"description,omitempty"`
	ReplacedBy  string   `json:"replaced_by,omitempty"`
	Detection   []string `json:"detection,omitempty"`
	Mitigations []string `json:"mitigations,omitempty"`
	UsedBy      []string `json:"used_by_groups_and_software,omitempty"`
}

type techniqueAnswer struct {
	*technique
	Parent        *entryRef  `json:"parent,omitempty"`
	SubTechniques []entryRef `json:"sub_techniques,omitempty"`
	CAPEC         []entryRef `json:"capec,omitempty"`
	SigmaRules    int        `json:"sigma_rules"`
	SigmaExamples []string   `json:"sigma_examples,omitempty"`
	Hint          string     `json:"hint,omitempty"`
}

type stixObject struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	Name       string `json:"name"`
	Text       string `json:"description"`
	Revoked    bool   `json:"revoked"`
	Deprecated bool   `json:"x_mitre_deprecated"`
	Kind       string `json:"relationship_type"`
	Source     string `json:"source_ref"`
	Target     string `json:"target_ref"`
	References []struct {
		Source string `json:"source_name"`
		ID     string `json:"external_id"`
		URL    string `json:"url"`
	} `json:"external_references"`
	Phases []struct {
		Name string `json:"phase_name"`
	} `json:"kill_chain_phases"`
	Platforms  []string `json:"x_mitre_platforms"`
	Analytics  []string `json:"x_mitre_analytic_refs"`
	LogSources []struct {
		Name    string `json:"name"`
		Channel string `json:"channel"`
	} `json:"x_mitre_log_source_references"`
}

var (
	citation = regexp.MustCompile(`\s*\(Citation: [^)]*\)`)
	mdLink   = regexp.MustCompile(`\[([^\]]+)\]\(https?://[^)]*\)`)
)

func clean(s string) string {
	return strings.TrimSpace(mdLink.ReplaceAllString(citation.ReplaceAllString(s, ""), "$1"))
}

// parseAttack reads the STIX bundle object by object, so that only the needed
// fields stay in memory.
func parseAttack(body []byte) (map[string]*technique, error) {
	d := json.NewDecoder(bytes.NewReader(body))
	for {
		t, err := d.Token()
		if err != nil {
			return nil, fmt.Errorf("no objects in the bundle: %w", err)
		}
		if t == "objects" {
			break
		}
	}
	if _, err := d.Token(); err != nil {
		return nil, err
	}
	objects := map[string]*stixObject{}
	var relations []*stixObject
	for d.More() {
		o := &stixObject{}
		if err := d.Decode(o); err != nil {
			return nil, err
		}
		if o.Type == "relationship" {
			if !o.Revoked && !o.Deprecated {
				relations = append(relations, o)
			}
			continue
		}
		objects[o.ID] = o
	}

	out, byRef := map[string]*technique{}, map[string]*technique{}
	for ref, o := range objects {
		if o.Type != "attack-pattern" || o.Deprecated {
			continue
		}
		t := &technique{Name: o.Name, Platforms: o.Platforms}
		for _, r := range o.References {
			if r.Source == "mitre-attack" {
				t.ID, t.URL = r.ID, r.URL
			}
		}
		if t.ID == "" {
			continue
		}
		if !o.Revoked {
			t.Description = clean(o.Text)
			for _, p := range o.Phases {
				t.Tactics = append(t.Tactics, p.Name)
			}
		}
		byRef[ref] = t
		if old := out[t.ID]; old == nil || !o.Revoked {
			out[t.ID] = t
		}
	}
	for _, r := range relations {
		if from := byRef[r.Source]; r.Kind == "revoked-by" && from != nil && byRef[r.Target] != nil {
			from.ReplacedBy = byRef[r.Target].ID
			continue
		}
		t, from := byRef[r.Target], objects[r.Source]
		if t == nil || from == nil || from.Revoked || from.Deprecated {
			continue
		}
		switch r.Kind {
		case "mitigates":
			t.Mitigations = append(t.Mitigations, from.Name+": "+shorten(clean(r.Text), 500))
		case "uses":
			if from.Type != "campaign" {
				t.UsedBy = append(t.UsedBy, from.Name)
			}
		case "detects":
			for _, ref := range from.Analytics {
				a := objects[ref]
				if a == nil || a.Revoked || a.Deprecated {
					continue
				}
				var logs []string
				for _, l := range a.LogSources {
					logs = append(logs, strings.TrimSpace(l.Name+" "+l.Channel))
				}
				text := strings.Join(a.Platforms, ", ") + ": " + shorten(clean(a.Text), 700)
				if len(logs) > 0 {
					text += " Log sources: " + strings.Join(logs, "; ") + "."
				}
				t.Detection = append(t.Detection, text)
			}
		}
	}
	for _, t := range out {
		sort.Strings(t.Mitigations)
		sort.Strings(t.UsedBy)
		if n := len(t.UsedBy); n > 30 {
			t.UsedBy = append(t.UsedBy[:30:30], fmt.Sprintf("and %d more", n-30))
		}
	}
	return out, nil
}

var techniqueID = regexp.MustCompile(`(?i)^T(\d{4})(\.\d{3})?$`)

func (s *store) technique(query string) (any, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, userError("query is empty. Give an ID such as T1558.003 or words from the name.")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.techniques == nil {
		return nil, notLoaded("ATT&CK")
	}
	if !techniqueID.MatchString(query) {
		find := words(query)
		list := weaknessList{Note: "Use lookup_technique with an ID for the details.", Matches: []entryRef{}}
		for _, inName := range []bool{true, false} {
			var hits []entryRef
			for _, t := range s.techniques {
				name := strings.ToLower(t.Name)
				if t.Description == "" {
					continue
				}
				if match := containsAll(name, find); match == inName && (match || containsAll(name+" "+strings.ToLower(t.Description), find)) {
					hits = append(hits, entryRef{t.ID, t.Name})
				}
			}
			sort.Slice(hits, func(i, j int) bool { return hits[i].ID < hits[j].ID })
			list.Matches = append(list.Matches, hits[:min(len(hits), 15)]...)
		}
		if len(list.Matches) == 0 {
			list.Note = "Nothing found. Try fewer or other words."
		}
		return list, nil
	}

	id := strings.ToUpper(query)
	t := s.techniques[id]
	if t == nil {
		return nil, userError(id + " is not in the current ATT&CK Enterprise matrix. It may be deprecated, from the mobile or ICS matrix, or invented.")
	}
	a := techniqueAnswer{technique: t}
	base, _, isSub := strings.Cut(id, ".")
	for other, x := range s.techniques {
		if x.Description == "" {
			continue
		}
		if isSub && other == base {
			a.Parent = &entryRef{x.ID, x.Name}
		} else if !isSub && strings.HasPrefix(other, id+".") {
			a.SubTechniques = append(a.SubTechniques, entryRef{x.ID, x.Name})
		}
	}
	sort.Slice(a.SubTechniques, func(i, j int) bool { return a.SubTechniques[i].ID < a.SubTechniques[j].ID })
	for _, c := range s.capec {
		for _, m := range c.Techniques {
			if strings.HasPrefix(m, id+" ") || m == id {
				a.CAPEC = append(a.CAPEC, entryRef{c.ID, c.Name})
			}
		}
	}
	sort.Slice(a.CAPEC, func(i, j int) bool { return idNumber(a.CAPEC[i].ID) < idNumber(a.CAPEC[j].ID) })
	for _, r := range s.rules {
		if r.covers(id) {
			a.SigmaRules++
			if len(a.SigmaExamples) < 8 {
				a.SigmaExamples = append(a.SigmaExamples, r.Title)
			}
		}
	}
	if a.SigmaRules > 0 {
		a.Hint = "Use search_sigma with technique=" + id + " for the rules."
	}
	return a, nil
}
