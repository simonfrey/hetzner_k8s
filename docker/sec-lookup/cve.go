package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	cacheFor  = 6 * time.Hour
	cacheSize = 500
)

// cveClient asks NVD first. CVE.org is the fallback, because new entries
// appear there earlier and NVD is often slow.
type cveClient struct {
	client          *http.Client
	nvd, cveOrg     string
	epss            string
	mu              sync.Mutex
	cache           map[string]cached
	slots           chan struct{} // one per request that NVD allows
	slotsReturnedIn time.Duration
}

type cached struct {
	at    time.Time
	value *cveRecord
}

func newCVEClient() *cveClient {
	return &cveClient{
		client: &http.Client{Timeout: 45 * time.Second},
		nvd:    "https://services.nvd.nist.gov/rest/json/cves/2.0",
		cveOrg: "https://cveawg.mitre.org/api/cve/",
		epss:   "https://api.first.org/data/v1/epss",
		cache:  map[string]cached{},
		// Without a key NVD allows 5 requests in 30 seconds.
		slots: make(chan struct{}, 5), slotsReturnedIn: 31 * time.Second,
	}
}

type cveRecord struct {
	ID          string     `json:"id"`
	Status      string     `json:"status,omitempty"`
	Published   string     `json:"published,omitempty"`
	Modified    string     `json:"last_modified,omitempty"`
	Description string     `json:"description"`
	Scores      []cveScore `json:"cvss,omitempty"`
	Weaknesses  []entryRef `json:"weaknesses,omitempty"`
	Affected    []string   `json:"affected,omitempty"`
	Exploited   *kevEntry  `json:"cisa_known_exploited,omitempty"`
	KnownInWild *bool      `json:"on_cisa_exploited_list,omitempty"`
	EPSS        *epssScore `json:"epss,omitempty"`
	References  []cveLink  `json:"references,omitempty"`
	Source      string     `json:"source"`
	Notes       []string   `json:"notes,omitempty"`
}

type cveScore struct {
	Version  string  `json:"version"`
	Score    float64 `json:"score"`
	Severity string  `json:"severity,omitempty"`
	Vector   string  `json:"vector"`
	By       string  `json:"scored_by,omitempty"`
}

type cveLink struct {
	URL  string   `json:"url"`
	Tags []string `json:"tags,omitempty"`
}

type epssScore struct {
	Probability float64 `json:"probability_30_days"`
	Percentile  float64 `json:"percentile"`
	Date        string  `json:"date"`
}

type kevEntry struct {
	Name       string `json:"name"`
	Added      string `json:"added"`
	Due        string `json:"due,omitempty"`
	Action     string `json:"required_action,omitempty"`
	Ransomware string `json:"used_by_ransomware,omitempty"`
}

func parseKEV(b []byte) (map[string]kevEntry, error) {
	var in struct {
		Vulnerabilities []struct {
			CveID, VulnerabilityName, DateAdded, DueDate, RequiredAction, KnownRansomwareCampaignUse string
		}
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return nil, err
	}
	out := map[string]kevEntry{}
	for _, v := range in.Vulnerabilities {
		out[v.CveID] = kevEntry{v.VulnerabilityName, v.DateAdded, v.DueDate, v.RequiredAction, v.KnownRansomwareCampaignUse}
	}
	return out, nil
}

var cveID = regexp.MustCompile(`^CVE-(\d{4})-\d{4,7}$`)

func (s *server) lookupCVE(ctx context.Context, id string) (*cveRecord, error) {
	id = strings.ToUpper(strings.TrimSpace(id))
	if !cveID.MatchString(id) {
		return nil, userError("id must look like CVE-2021-44228. Use search_cves for words.")
	}
	r, err := s.cves.record(ctx, id)
	if err != nil {
		return nil, err
	}
	answer := *r // the cached record stays unchanged
	s.addLocal(&answer)
	if e, err := s.cves.score(ctx, id); err != nil {
		log.Printf("EPSS %s: %v", id, err)
		answer.Notes = append(slices.Clone(answer.Notes), "The EPSS score could not be loaded.")
	} else {
		answer.EPSS = e
	}
	return &answer, nil
}

// addLocal adds what the loaded catalogues know: names of weaknesses and the
// CISA list.
func (s *server) addLocal(r *cveRecord) {
	s.data.mu.RLock()
	defer s.data.mu.RUnlock()
	r.Weaknesses = slices.Clone(r.Weaknesses)
	for i, w := range r.Weaknesses {
		if known := s.data.cwe[w.ID]; known != nil {
			r.Weaknesses[i].Name = known.Name
		}
	}
	if s.data.kev != nil {
		k, listed := s.data.kev[r.ID]
		r.KnownInWild = &listed
		if listed {
			r.Exploited = &k
		}
	}
}

func (c *cveClient) record(ctx context.Context, id string) (*cveRecord, error) {
	c.mu.Lock()
	hit, ok := c.cache[id]
	c.mu.Unlock()
	if ok && time.Since(hit.at) < cacheFor {
		return hit.value, nil
	}
	found, _, err := c.askNVD(ctx, url.Values{"cveId": {id}})
	var r *cveRecord
	if err == nil && len(found) > 0 {
		r = found[0]
	} else {
		if err != nil {
			log.Printf("NVD %s: %v", id, err)
		}
		var second error
		if r, second = c.askCVEOrg(ctx, id); second != nil {
			if errors.Is(second, statusError(http.StatusNotFound)) {
				if err != nil {
					return nil, fmt.Errorf("%s is not published at CVE.org, and NVD failed: %w", id, err)
				}
				return nil, userError(id + " does not exist at NVD or CVE.org. It may be reserved, rejected before publication or invented.")
			}
			return nil, errors.Join(err, second)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.cache) >= cacheSize {
		clear(c.cache)
	}
	c.cache[id] = cached{time.Now(), r}
	return r, nil
}

type nvdCVE struct {
	ID, VulnStatus, Published, LastModified string
	Descriptions                            []langText
	Metrics                                 map[string]json.RawMessage
	Weaknesses                              []struct{ Description []langText }
	Configurations                          []struct {
		Nodes []struct {
			CpeMatch []struct {
				Vulnerable                                                                                       bool
				Criteria, VersionStartIncluding, VersionStartExcluding, VersionEndIncluding, VersionEndExcluding string
			}
		}
	}
	References []cveLink
}

type langText struct{ Lang, Value string }

func english(all []langText) string {
	for _, t := range all {
		if strings.HasPrefix(t.Lang, "en") {
			return t.Value
		}
	}
	return ""
}

// askNVD returns the records and the number of all matches.
func (c *cveClient) askNVD(ctx context.Context, q url.Values) ([]*cveRecord, int, error) {
	select {
	case c.slots <- struct{}{}:
		time.AfterFunc(c.slotsReturnedIn, func() { <-c.slots })
	case <-time.After(35 * time.Second):
		return nil, 0, errors.New("too many requests to NVD at the moment")
	case <-ctx.Done():
		return nil, 0, ctx.Err()
	}
	b, err := get(ctx, c.client, c.nvd+"?"+q.Encode(), 64<<20)
	if errors.Is(err, statusError(http.StatusNotFound)) {
		return nil, 0, nil // unknown CVE
	}
	if err != nil {
		return nil, 0, err
	}
	var in struct {
		TotalResults    int
		Vulnerabilities []struct{ Cve nvdCVE }
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return nil, 0, err
	}
	var out []*cveRecord
	for _, v := range in.Vulnerabilities {
		out = append(out, v.Cve.record())
	}
	return out, in.TotalResults, nil
}

func (v nvdCVE) record() *cveRecord {
	r := &cveRecord{ID: v.ID, Status: v.VulnStatus, Published: day(v.Published), Modified: day(v.LastModified),
		Description: english(v.Descriptions), Source: "https://nvd.nist.gov/vuln/detail/" + v.ID}
	for _, version := range []string{"cvssMetricV40", "cvssMetricV31", "cvssMetricV30", "cvssMetricV2"} {
		var scores []struct {
			Source, BaseSeverity string
			CvssData             struct {
				Version, VectorString, BaseSeverity string
				BaseScore                           float64
			}
		}
		if raw := v.Metrics[version]; raw == nil || json.Unmarshal(raw, &scores) != nil {
			continue
		}
		if version == "cvssMetricV2" && len(r.Scores) > 0 {
			break // only useful for old entries
		}
		for _, x := range scores {
			s := cveScore{x.CvssData.Version, x.CvssData.BaseScore, x.CvssData.BaseSeverity + x.BaseSeverity, x.CvssData.VectorString, x.Source}
			if !slices.ContainsFunc(r.Scores, func(o cveScore) bool { return o.Vector == s.Vector }) {
				r.Scores = append(r.Scores, s)
			}
		}
	}
	for _, w := range v.Weaknesses {
		r.addWeakness(english(w.Description))
		for _, d := range w.Description {
			r.addWeakness(d.Value)
		}
	}
	seen := map[string]bool{}
	for _, conf := range v.Configurations {
		for _, n := range conf.Nodes {
			for _, m := range n.CpeMatch {
				p := strings.Split(m.Criteria, ":")
				if !m.Vulnerable || len(p) < 6 {
					continue
				}
				text := strings.ReplaceAll(p[3]+" "+p[4], `\`, "")
				if p[5] != "*" && p[5] != "-" {
					text += " " + strings.ReplaceAll(p[5], `\`, "")
				}
				for _, limit := range [][2]string{{" from ", m.VersionStartIncluding}, {" after ", m.VersionStartExcluding},
					{" up to and including ", m.VersionEndIncluding}, {" before ", m.VersionEndExcluding}} {
					if limit[1] != "" {
						text += limit[0] + limit[1]
					}
				}
				if !seen[text] {
					seen[text] = true
					r.Affected = append(r.Affected, text)
				}
			}
		}
	}
	r.trim(v.References)
	return r
}

func (r *cveRecord) addWeakness(id string) {
	if strings.HasPrefix(id, "CWE-") && !slices.ContainsFunc(r.Weaknesses, func(w entryRef) bool { return w.ID == id }) {
		r.Weaknesses = append(r.Weaknesses, entryRef{ID: id})
	}
}

// trim keeps the answer short: patches and advisories come first.
func (r *cveRecord) trim(links []cveLink) {
	if n := len(r.Affected); n > 40 {
		r.Affected = append(r.Affected[:40:40], fmt.Sprintf("and %d more, see the source", n-40))
	}
	rank := func(l cveLink) int {
		tags := strings.ToLower(strings.Join(l.Tags, " "))
		for i, t := range []string{"patch", "vendor", "mitigation", "exploit"} {
			if strings.Contains(tags, t) {
				return i
			}
		}
		return 9
	}
	links = slices.Clone(links)
	sort.SliceStable(links, func(i, j int) bool { return rank(links[i]) < rank(links[j]) })
	for _, l := range links {
		if len(r.References) < 12 && !slices.ContainsFunc(r.References, func(o cveLink) bool { return o.URL == l.URL }) {
			r.References = append(r.References, l)
		}
	}
}

func day(s string) string { return s[:min(len(s), 10)] }

func (c *cveClient) askCVEOrg(ctx context.Context, id string) (*cveRecord, error) {
	b, err := get(ctx, c.client, c.cveOrg+id, 16<<20)
	if err != nil {
		return nil, err
	}
	type container struct {
		Title           string
		Descriptions    []langText
		RejectedReasons []langText
		Affected        []struct {
			Vendor, Product string
			Versions        []struct{ Version, Status, LessThan, LessThanOrEqual string }
		}
		ProblemTypes []struct {
			Descriptions []struct{ CweID string }
		}
		Metrics    []map[string]json.RawMessage
		References []cveLink
	}
	var in struct {
		CveMetadata struct{ State, DatePublished, DateUpdated string }
		Containers  struct {
			Cna container
			Adp []container
		}
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return nil, err
	}
	cna := in.Containers.Cna
	r := &cveRecord{ID: id, Status: in.CveMetadata.State, Published: day(in.CveMetadata.DatePublished), Modified: day(in.CveMetadata.DateUpdated),
		Description: strings.TrimSpace(cna.Title + "\n" + english(cna.Descriptions) + english(cna.RejectedReasons)),
		Source:      "https://www.cve.org/CVERecord?id=" + id, Notes: []string{"From CVE.org, because NVD had no answer."}}
	for _, part := range append([]container{cna}, in.Containers.Adp...) {
		for _, p := range part.ProblemTypes {
			for _, d := range p.Descriptions {
				r.addWeakness(d.CweID)
			}
		}
		for _, m := range part.Metrics {
			for name, raw := range m {
				var x struct {
					Version, VectorString, BaseSeverity string
					BaseScore                           float64
				}
				if strings.HasPrefix(name, "cvss") && json.Unmarshal(raw, &x) == nil {
					r.Scores = append(r.Scores, cveScore{x.Version, x.BaseScore, x.BaseSeverity, x.VectorString, ""})
				}
			}
		}
	}
	for _, a := range cna.Affected {
		for _, v := range a.Versions {
			if v.Status != "affected" {
				continue
			}
			text := a.Vendor + " " + a.Product + " " + v.Version
			if v.LessThan != "" {
				text += " before " + v.LessThan
			}
			if v.LessThanOrEqual != "" {
				text += " up to and including " + v.LessThanOrEqual
			}
			r.Affected = append(r.Affected, text)
		}
	}
	r.trim(cna.References)
	return r, nil
}

func (c *cveClient) score(ctx context.Context, id string) (*epssScore, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	b, err := get(ctx, c.client, c.epss+"?"+url.Values{"cve": {id}}.Encode(), 1<<20)
	if err != nil {
		return nil, err
	}
	var in struct {
		Data []struct{ Epss, Percentile, Date string }
	}
	if err := json.Unmarshal(b, &in); err != nil || len(in.Data) == 0 {
		return nil, err
	}
	p, _ := strconv.ParseFloat(in.Data[0].Epss, 64)
	q, _ := strconv.ParseFloat(in.Data[0].Percentile, 64)
	return &epssScore{p, q, in.Data[0].Date}, nil
}

type cveSearch struct {
	Keywords, Severity string
	Year               int
	ExploitedOnly      bool
	Limit              int
}

type cveHit struct {
	ID          string  `json:"id"`
	Published   string  `json:"published"`
	Score       float64 `json:"cvss,omitempty"`
	Severity    string  `json:"severity,omitempty"`
	Exploited   *bool   `json:"on_cisa_exploited_list,omitempty"` // missing: unknown
	Description string  `json:"description"`
}

type cveList struct {
	Total   int      `json:"total_matches_at_nvd"`
	Note    string   `json:"note"`
	Matches []cveHit `json:"matches"`
}

// searchCVEs returns the newest matches. NVD sorts from old to new, so the
// last page is the interesting one.
func (s *server) searchCVEs(ctx context.Context, q cveSearch) (*cveList, error) {
	q.Keywords = strings.Join(strings.Fields(q.Keywords), " ")
	if len(q.Keywords) < 3 || len(q.Keywords) > 200 {
		return nil, userError("keywords must have 3 to 200 characters, for example a product name.")
	}
	const page = 1000
	v := url.Values{"keywordSearch": {q.Keywords}, "resultsPerPage": {strconv.Itoa(page)}, "noRejected": {""}}
	switch q.Severity = strings.ToUpper(strings.TrimSpace(q.Severity)); q.Severity {
	case "":
	case "LOW", "MEDIUM", "HIGH", "CRITICAL":
		v.Set("cvssV3Severity", q.Severity)
	default:
		return nil, userError("severity must be LOW, MEDIUM, HIGH or CRITICAL.")
	}
	if q.ExploitedOnly {
		v.Set("hasKev", "")
	}
	records, total, err := s.cves.askNVD(ctx, v)
	if err == nil && total > page {
		v.Set("startIndex", strconv.Itoa(total-page))
		records, total, err = s.cves.askNVD(ctx, v)
	}
	if err != nil {
		return nil, err
	}
	sort.SliceStable(records, func(i, j int) bool { return records[i].Published > records[j].Published })
	list := &cveList{Total: total, Matches: []cveHit{}, Note: "Newest first. NVD needs every word in the description; use lookup_cve for details and affected versions."}
	if total > page {
		list.Note += fmt.Sprintf(" Only the newest %d matches were checked.", page)
	}
	for _, r := range records {
		if len(list.Matches) == q.Limit {
			break
		}
		if q.Year != 0 && !strings.HasPrefix(r.ID, fmt.Sprintf("CVE-%d-", q.Year)) {
			continue
		}
		s.addLocal(r)
		h := cveHit{ID: r.ID, Published: r.Published, Exploited: r.KnownInWild, Description: shorten(r.Description, 300)}
		if len(r.Scores) > 0 {
			h.Score, h.Severity = r.Scores[0].Score, r.Scores[0].Severity
		}
		list.Matches = append(list.Matches, h)
	}
	if len(list.Matches) == 0 {
		list.Note = "Nothing found. NVD needs every word in the description: try fewer words, no version numbers, or leave out a filter."
	}
	return list, nil
}
