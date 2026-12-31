package main

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// weakness is an entry of CWE or CAPEC. Both catalogues share most of their
// structure.
type weakness struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Level         string   `json:"abstraction,omitempty"`
	URL           string   `json:"url"`
	Description   string   `json:"description"`
	Details       string   `json:"details,omitempty"`
	Severity      string   `json:"typical_severity,omitempty"`
	Likelihood    string   `json:"likelihood,omitempty"`
	Prerequisites []string `json:"prerequisites,omitempty"`
	Consequences  []string `json:"consequences,omitempty"`
	Mitigations   []string `json:"mitigations,omitempty"`
	Detection     []string `json:"detection_methods,omitempty"`
	Observed      []string `json:"observed_examples,omitempty"`
	MappingUsage  string   `json:"cve_mapping_usage,omitempty"`
	Parents       []string `json:"parents,omitempty"`
	Techniques    []string `json:"attack_techniques,omitempty"`
	related       []string // CAPEC of a CWE, CWE of a CAPEC
}

type entryRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type weaknessAnswer struct {
	*weakness
	Related []entryRef `json:"related_entries,omitempty"`
}

type weaknessList struct {
	Note    string     `json:"note"`
	Matches []entryRef `json:"matches"`
}

// node is an XML element with its content in the original order.
type node struct {
	name  string
	attrs []xml.Attr
	kids  []*node // an element with an empty name is text
	text  string
}

func (n *node) attr(name string) string {
	for _, a := range n.attrs {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

func (n *node) all(path ...string) []*node {
	if len(path) == 0 {
		return []*node{n}
	}
	var out []*node
	for _, k := range n.kids {
		if k.name == path[0] {
			out = append(out, k.all(path[1:]...)...)
		}
	}
	return out
}

func (n *node) first(path ...string) string {
	if found := n.all(path...); len(found) > 0 {
		return found[0].plain()
	}
	return ""
}

var spaces = regexp.MustCompile(`\s+`)

// plain is the text with single spaces, and list items marked.
func (n *node) plain() string {
	var b strings.Builder
	var walk func(*node)
	walk = func(n *node) {
		if n.name == "li" {
			b.WriteString(" - ")
		}
		b.WriteString(n.text)
		for _, k := range n.kids {
			walk(k)
		}
		if n.name != "" {
			b.WriteString(" ")
		}
	}
	walk(n)
	return strings.TrimSpace(spaces.ReplaceAllString(b.String(), " "))
}

func readNode(d *xml.Decoder, start xml.StartElement) (*node, error) {
	n := &node{name: start.Name.Local, attrs: start.Copy().Attr}
	for {
		t, err := d.Token()
		if err != nil {
			return nil, err
		}
		switch t := t.(type) {
		case xml.StartElement:
			k, err := readNode(d, t)
			if err != nil {
				return nil, err
			}
			n.kids = append(n.kids, k)
		case xml.CharData:
			n.kids = append(n.kids, &node{text: string(t)})
		case xml.EndElement:
			return n, nil
		}
	}
}

// parseCatalogue reads all entries with the given element name.
func parseCatalogue(r io.Reader, element, prefix string) (map[string]*weakness, error) {
	d := xml.NewDecoder(r)
	out := map[string]*weakness{}
	for {
		t, err := d.Token()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		start, ok := t.(xml.StartElement)
		if !ok || start.Name.Local != element {
			continue
		}
		n, err := readNode(d, start)
		if err != nil {
			return nil, err
		}
		if s := n.attr("Status"); s == "Deprecated" || s == "Obsolete" {
			continue
		}
		w := toWeakness(n, prefix)
		out[w.ID] = w
	}
}

func toWeakness(n *node, prefix string) *weakness {
	id := n.attr("ID")
	w := &weakness{
		ID: prefix + id, Name: n.attr("Name"), Level: n.attr("Abstraction"),
		Description:  n.first("Description"),
		Details:      shorten(n.first("Extended_Description"), 2000),
		Severity:     n.first("Typical_Severity"),
		Likelihood:   n.first("Likelihood_Of_Exploit") + n.first("Likelihood_Of_Attack"),
		MappingUsage: n.first("Mapping_Notes", "Usage"),
	}
	page := "https://cwe.mitre.org/data/definitions/"
	if prefix == "CAPEC-" {
		page = "https://capec.mitre.org/data/definitions/"
	}
	w.URL = page + id + ".html"
	list := func(limit int, nodes []*node, text func(*node) string) (out []string) {
		for _, x := range nodes {
			if t := shorten(text(x), 700); t != "" && len(out) < limit && !slices.Contains(out, t) {
				out = append(out, t)
			}
		}
		return out
	}
	w.Prerequisites = list(8, n.all("Prerequisites", "Prerequisite"), (*node).plain)
	w.Consequences = list(8, append(n.all("Common_Consequences", "Consequence"), n.all("Consequences", "Consequence")...), func(c *node) string {
		scope, impact := values(c, "Scope"), values(c, "Impact")
		return strings.Trim(strings.Join(scope, ", ")+": "+strings.Join(impact, ", ")+". "+c.first("Note"), ":. ")
	})
	w.Mitigations = list(12, append(n.all("Potential_Mitigations", "Mitigation"), n.all("Mitigations", "Mitigation")...), func(m *node) string {
		if m.first("Description") == "" {
			return m.plain()
		}
		text := m.first("Description")
		if phase := strings.Join(values(m, "Phase"), ", "); phase != "" {
			text = phase + ": " + text
		}
		return text
	})
	w.Detection = list(6, n.all("Detection_Methods", "Detection_Method"), func(m *node) string {
		return m.first("Method") + ": " + m.first("Description")
	})
	w.Observed = list(8, n.all("Observed_Examples", "Observed_Example"), func(e *node) string {
		return e.first("Reference") + ": " + e.first("Description")
	})
	if prefix == "CWE-" {
		for _, r := range n.all("Related_Weaknesses", "Related_Weakness") {
			if p := "CWE-" + r.attr("CWE_ID"); r.attr("Nature") == "ChildOf" && !slices.Contains(w.Parents, p) {
				w.Parents = append(w.Parents, p)
			}
		}
		for _, r := range n.all("Related_Attack_Patterns", "Related_Attack_Pattern") {
			w.related = append(w.related, "CAPEC-"+r.attr("CAPEC_ID"))
		}
		return w
	}
	for _, r := range n.all("Related_Attack_Patterns", "Related_Attack_Pattern") {
		if r.attr("Nature") == "ChildOf" {
			w.Parents = append(w.Parents, "CAPEC-"+r.attr("CAPEC_ID"))
		}
	}
	for _, r := range n.all("Related_Weaknesses", "Related_Weakness") {
		w.related = append(w.related, "CWE-"+r.attr("CWE_ID"))
	}
	for _, m := range n.all("Taxonomy_Mappings", "Taxonomy_Mapping") {
		if m.attr("Taxonomy_Name") == "ATTACK" {
			w.Techniques = append(w.Techniques, strings.TrimSpace("T"+m.first("Entry_ID")+" "+m.first("Entry_Name")))
		}
	}
	return w
}

func values(n *node, name string) (out []string) {
	for _, x := range n.all(name) {
		out = append(out, x.plain())
	}
	return out
}

var weaknessID = regexp.MustCompile(`(?i)^(?:(CWE|CAPEC)[-\s:]*)?0*(\d{1,5})$`)

// weakness finds a CWE or CAPEC entry by its number, or lists entries by name.
func (s *store) weakness(query string) (any, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, userError("query is empty. Give an ID such as CWE-78 or CAPEC-66, or words from the name.")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cwe == nil || s.capec == nil {
		return nil, notLoaded("CWE and CAPEC")
	}
	if m := weaknessID.FindStringSubmatch(query); m != nil {
		own, other, prefix := s.cwe, s.capec, "CWE-"
		if strings.EqualFold(m[1], "CAPEC") {
			own, other, prefix = s.capec, s.cwe, "CAPEC-"
		}
		w := own[prefix+m[2]]
		if w == nil {
			return nil, userError(prefix + m[2] + " is not an active entry in the current catalogue. It may be a category, a view, deprecated or invented.")
		}
		a := weaknessAnswer{weakness: w}
		for _, id := range w.related {
			if r := other[id]; r != nil {
				a.Related = append(a.Related, entryRef{r.ID, r.Name})
			}
		}
		return a, nil
	}
	list := weaknessList{Note: "Use lookup_weakness with an ID for the details.", Matches: []entryRef{}}
	find := words(query)
	for _, inName := range []bool{true, false} {
		for _, c := range []map[string]*weakness{s.cwe, s.capec} {
			var hits []entryRef
			for _, w := range c {
				name := strings.ToLower(w.Name)
				if match := containsAll(name, find); match == inName && (match || containsAll(name+" "+strings.ToLower(w.Description), find)) {
					hits = append(hits, entryRef{w.ID, w.Name})
				}
			}
			sort.Slice(hits, func(i, j int) bool { return idNumber(hits[i].ID) < idNumber(hits[j].ID) })
			list.Matches = append(list.Matches, hits[:min(len(hits), 12)]...)
		}
	}
	if len(list.Matches) == 0 {
		list.Note = "Nothing found. Try fewer or other words."
	}
	return list, nil
}

func idNumber(id string) int {
	n, _ := strconv.Atoi(id[strings.LastIndexByte(id, '-')+1:])
	return n
}

// unzipOne returns the first file with the given ending.
func unzipOne(body []byte, ending string) ([]byte, error) {
	z, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return nil, err
	}
	for _, f := range z.File {
		if strings.HasSuffix(f.Name, ending) {
			return readZipped(f, maxDownload)
		}
	}
	return nil, fmt.Errorf("no %s file in the archive", ending)
}

func readZipped(f *zip.File, limit int64) ([]byte, error) {
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("%s is too large", f.Name)
	}
	return b, err
}
