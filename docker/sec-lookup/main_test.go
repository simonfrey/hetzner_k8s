package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testCWE = `<Weakness_Catalog xmlns:xhtml="x"><Weaknesses>
<Weakness ID="78" Name="OS Command Injection" Abstraction="Base" Status="Stable"><Description>Builds a command from input.</Description>
<Related_Weaknesses><Related_Weakness Nature="ChildOf" CWE_ID="77"/></Related_Weaknesses>
<Potential_Mitigations><Mitigation><Phase>Implementation</Phase><Description><xhtml:p>Use a</xhtml:p><xhtml:p>library.</xhtml:p></Description></Mitigation></Potential_Mitigations>
<Related_Attack_Patterns><Related_Attack_Pattern CAPEC_ID="88"/></Related_Attack_Patterns></Weakness>
<Weakness ID="1" Name="Gone" Status="Deprecated"><Description>old</Description></Weakness></Weaknesses></Weakness_Catalog>`
	testCAPEC = `<Attack_Pattern_Catalog><Attack_Patterns><Attack_Pattern ID="88" Name="Command Injection" Status="Draft"><Description>Attack.</Description>
<Related_Weaknesses><Related_Weakness CWE_ID="78"/></Related_Weaknesses>
<Taxonomy_Mappings><Taxonomy_Mapping Taxonomy_Name="ATTACK"><Entry_ID>1059</Entry_ID><Entry_Name>Interpreter</Entry_Name></Taxonomy_Mapping></Taxonomy_Mappings></Attack_Pattern></Attack_Patterns></Attack_Pattern_Catalog>`
	testAttack = `{"type":"bundle","id":"b","objects":[
{"id":"a1","type":"attack-pattern","name":"Interpreter","description":"Runs [code](https://x.test/a). (Citation: Someone)","external_references":[{"source_name":"mitre-attack","external_id":"T1059"}],"kill_chain_phases":[{"phase_name":"execution"}]},
{"id":"a2","type":"attack-pattern","name":"PowerShell","description":"Runs PowerShell.","external_references":[{"source_name":"mitre-attack","external_id":"T1059.001"}]},
{"id":"a3","type":"attack-pattern","name":"Old","revoked":true,"external_references":[{"source_name":"mitre-attack","external_id":"T1086"}]},
{"id":"m1","type":"course-of-action","name":"Signing"},
{"id":"d1","type":"x-mitre-detection-strategy","name":"Detect","x_mitre_analytic_refs":["n1"]},
{"id":"n1","type":"x-mitre-analytic","description":"Watch it.","x_mitre_platforms":["Windows"],"x_mitre_log_source_references":[{"name":"Sysmon","channel":"1"}]},
{"id":"r1","type":"relationship","relationship_type":"mitigates","source_ref":"m1","target_ref":"a1","description":"Sign code."},
{"id":"r2","type":"relationship","relationship_type":"detects","source_ref":"d1","target_ref":"a1"},
{"id":"r3","type":"relationship","relationship_type":"revoked-by","source_ref":"a3","target_ref":"a2"}]}`
	testKEV  = `{"vulnerabilities":[{"cveID":"CVE-2021-44228","vulnerabilityName":"Log4j","dateAdded":"2021-12-10"}]}`
	testNVD  = `{"totalResults":1,"vulnerabilities":[{"cve":{"id":"CVE-2021-44228","vulnStatus":"Analyzed","published":"2021-12-10T10:00:00","descriptions":[{"lang":"es","value":"no"},{"lang":"en","value":"Log4j."}],"metrics":{"cvssMetricV31":[{"source":"nvd","cvssData":{"version":"3.1","baseScore":10,"baseSeverity":"CRITICAL","vectorString":"V"}}],"ssvcV203":[{"x":1}]},"weaknesses":[{"description":[{"lang":"en","value":"CWE-78"},{"lang":"en","value":"NVD-CWE-noinfo"}]}],"configurations":[{"nodes":[{"cpeMatch":[{"vulnerable":true,"criteria":"cpe:2.3:a:apache:log4j:*:*","versionStartIncluding":"2.0","versionEndExcluding":"2.15"},{"vulnerable":false,"criteria":"cpe:2.3:h:x:y:-"}]}]}],"references":[{"url":"https://a.test"},{"url":"https://p.test","tags":["Patch"]}]}}]}`
	testRule = "title: PowerShell Download\nid: C539AFAC-c12a-46ed-b1bd-5a5567c9f045\nlevel: high\ntags: [attack.execution, attack.t1059.001]\nlogsource: {product: windows, category: process_creation}\ndetection: {condition: selection}\n"
)

func zipped(t *testing.T, name, text string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, err := z.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(w, text)
	z.Close()
	return b.Bytes()
}

// start runs the service against a fake internet. broken makes NVD fail.
func start(t *testing.T, broken *atomic.Bool, nvdAsked *atomic.Int32) *httptest.Server {
	t.Helper()
	files := map[string][]byte{"/cwe": zipped(t, "cwec.xml", testCWE), "/capec": []byte(testCAPEC), "/attack": []byte(testAttack),
		"/kev": []byte(testKEV), "/sigma": zipped(t, "rules/a.yml", testRule), "/epss": []byte(`{"data":[{"epss":"0.5","percentile":"0.9","date":"2026-01-01"}]}`),
		"/org/CVE-2021-44228": []byte(`{"cveMetadata":{"state":"PUBLISHED"},"containers":{"cna":{"descriptions":[{"lang":"en","value":"From the CNA."}]}}}`)}
	net := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/nvd" {
			nvdAsked.Add(1)
			switch {
			case broken.Load():
				w.WriteHeader(503)
			case r.FormValue("cveId") == "CVE-2021-44228" || r.FormValue("keywordSearch") != "":
				io.WriteString(w, testNVD)
			default:
				io.WriteString(w, `{"totalResults":0,"vulnerabilities":[]}`)
			}
			return
		}
		b, ok := files[r.URL.Path]
		if !ok {
			w.WriteHeader(404)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(net.Close)
	s := &server{data: newStore(sources{net.URL + "/cwe", net.URL + "/capec", net.URL + "/attack", net.URL + "/sigma", net.URL + "/kev"}), cves: newCVEClient()}
	s.cves.nvd, s.cves.cveOrg, s.cves.epss = net.URL+"/nvd", net.URL+"/org/", net.URL+"/epss"
	if !s.data.refresh(context.Background()) {
		t.Fatal("refresh failed")
	}
	app := httptest.NewServer(s.routes())
	t.Cleanup(app.Close)
	return app
}

func ask(t *testing.T, app *httptest.Server, path string, q url.Values) (int, string) {
	t.Helper()
	r, err := http.Get(app.URL + path + "?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(b)
}

func TestLookups(t *testing.T) {
	var broken atomic.Bool
	var asked atomic.Int32
	app := start(t, &broken, &asked)
	for _, c := range []struct {
		path, query string
		status      int
		want        []string
		not         string
	}{
		{"/cve", "id=cve-2021-44228", 200, []string{`"Log4j."`, `"CWE-78","name":"OS Command Injection"`, `"apache log4j from 2.0 before 2.15"`, `"on_cisa_exploited_list":true`, `"probability_30_days":0.5`, `"references":[{"url":"https://p.test"`}, "noinfo"},
		{"/cve", "id=CVE-2020-99999", 400, []string{"does not exist"}, ""},
		{"/cve", "id=../../x", 400, []string{"must look like"}, ""},
		{"/cves", "keywords=log4j&exploited_only=True&limit=2.0", 200, []string{`"total_matches_at_nvd":1`, `"severity":"CRITICAL"`}, ""},
		{"/cves", "keywords=log4j&year=2019", 200, []string{"Nothing found"}, "CVE-2021"},
		{"/cves", "keywords=log4j&severity=bad", 400, []string{"severity must"}, ""},
		{"/weakness", "query=78", 200, []string{`"Implementation: Use a library."`, `"parents":["CWE-77"]`, `{"id":"CAPEC-88","name":"Command Injection"}`}, ""},
		{"/weakness", "query=capec-88", 200, []string{`"T1059 Interpreter"`, `{"id":"CWE-78"`}, ""},
		{"/weakness", "query=injection", 200, []string{"CWE-78", "CAPEC-88"}, ""},
		{"/weakness", "query=CWE-1", 400, []string{"not an active entry"}, ""},
		{"/technique", "query=t1059", 200, []string{`"Runs code."`, `Windows: Watch it. Log sources: Sysmon 1.`, `"Signing: Sign code."`, `"sub_techniques":[{"id":"T1059.001"`, `"sigma_rules":1`, `"CAPEC-88"`}, "Citation"},
		{"/technique", "query=T1086", 200, []string{`"replaced_by":"T1059.001"`}, ""},
		{"/technique", "query=T9999", 400, []string{"not in the current"}, ""},
		{"/sigma", "technique=T1059&product=windows", 200, []string{"PowerShell Download", "condition: selection", "Detection Rule License"}, ""},
		{"/sigma", "query=c539afac-c12a-46ed-b1bd-5a5567c9f045", 200, []string{`"total_matches":1`}, ""},
		{"/sigma", "query=powershell&level=critical", 200, []string{"Nothing found"}, ""},
		{"/sigma", "", 400, []string{"Give a query"}, ""},
		{"/healthz", "", 200, []string{"CWE", "1 entries"}, ""},
	} {
		q, _ := url.ParseQuery(c.query)
		status, body := ask(t, app, c.path, q)
		if status != c.status {
			t.Errorf("%s?%s: status %d, want %d: %s", c.path, c.query, status, c.status, body)
		}
		for _, w := range c.want {
			if !strings.Contains(body, w) {
				t.Errorf("%s?%s: %q is missing in %s", c.path, c.query, w, body)
			}
		}
		if c.not != "" && strings.Contains(body, c.not) {
			t.Errorf("%s?%s: %q should not be in %s", c.path, c.query, c.not, body)
		}
	}
}

func TestCacheAndFallback(t *testing.T) {
	var broken atomic.Bool
	var asked atomic.Int32
	app := start(t, &broken, &asked)
	broken.Store(true)
	id := url.Values{"id": {"CVE-2021-44228"}}
	if status, body := ask(t, app, "/cve", id); status != 200 || !strings.Contains(body, "From the CNA.") {
		t.Fatalf("no fallback to CVE.org: %d %s", status, body)
	}
	ask(t, app, "/cve", id)
	if asked.Load() != 1 {
		t.Errorf("NVD was asked %d times, want 1", asked.Load())
	}
	// NVD down and unknown at CVE.org must not look like an invented ID.
	if status, body := ask(t, app, "/cve", url.Values{"id": {"CVE-2020-99999"}}); status != 502 {
		t.Errorf("status %d: %s", status, body)
	}
}

func TestFailedRefreshKeepsOldData(t *testing.T) {
	s := newStore(sources{"http://127.0.0.1:1/", "http://127.0.0.1:1/", "http://127.0.0.1:1/", "http://127.0.0.1:1/", "http://127.0.0.1:1/"})
	if _, err := s.weakness("CWE-78"); err == nil || !strings.Contains(err.Error(), "still being loaded") {
		t.Errorf("got %v", err)
	}
	s.cwe, s.capec = map[string]*weakness{"CWE-78": {ID: "CWE-78"}}, map[string]*weakness{}
	if s.refresh(context.Background()) {
		t.Error("refresh should fail")
	}
	if _, err := s.weakness("CWE-78"); err != nil {
		t.Error(err)
	}
}

// One broken source must not make the others load again.
func TestRetryLoadsOnlyWhatFailed(t *testing.T) {
	asked := map[string]int{}
	net := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked[r.URL.Path]++
		switch {
		case r.URL.Path == "/capec":
			io.WriteString(w, testCAPEC)
		case r.URL.Path == "/kev" && asked["/kev"] > 1:
			io.WriteString(w, testKEV)
		default:
			w.WriteHeader(403)
		}
	}))
	defer net.Close()
	s := newStore(sources{net.URL + "/x", net.URL + "/capec", net.URL + "/x", net.URL + "/x", net.URL + "/kev"})
	for range 3 {
		if s.refresh(context.Background()) {
			t.Error("refresh should fail")
		}
	}
	if asked["/capec"] != 1 || asked["/kev"] != 2 || len(s.kev) != 1 {
		t.Errorf("asked %v, %d KEV entries", asked, len(s.kev))
	}
}

// Without the CISA list the answer must not claim "not exploited".
func TestUnknownExploitation(t *testing.T) {
	s := &server{data: newStore(sources{})}
	r := &cveRecord{ID: "CVE-2021-44228"}
	if s.addLocal(r); r.KnownInWild != nil {
		t.Error("should be unknown")
	}
	s.data.kev = map[string]kevEntry{"CVE-1": {}}
	if s.addLocal(r); r.KnownInWild == nil || *r.KnownInWild {
		t.Error("should be known as not listed")
	}
	if b, _ := json.Marshal(cveHit{}); strings.Contains(string(b), "exploited") {
		t.Errorf("unknown is shown: %s", b)
	}
	if b, _ := json.Marshal(cveHit{Exploited: r.KnownInWild}); !strings.Contains(string(b), `"on_cisa_exploited_list":false`) {
		t.Errorf("known is missing: %s", b)
	}
}

func TestRateLimit(t *testing.T) {
	c := newCVEClient()
	for range cap(c.slots) {
		c.slots <- struct{}{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, _, err := c.askNVD(ctx, url.Values{}); err == nil {
		t.Error("a sixth request should wait")
	}
}

// Every documented tool must have a route.
func TestOpenAPI(t *testing.T) {
	var spec struct {
		Paths map[string]map[string]struct{ OperationID string }
	}
	if err := json.Unmarshal(openAPI, &spec); err != nil {
		t.Fatal(err)
	}
	if len(spec.Paths) != 5 {
		t.Errorf("%d paths", len(spec.Paths))
	}
	h := (&server{data: newStore(sources{}), cves: newCVEClient()}).routes()
	for path, methods := range spec.Paths {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 400 || methods["get"].OperationID == "" {
			t.Errorf("%s: status %d", path, w.Code)
		}
	}
}
