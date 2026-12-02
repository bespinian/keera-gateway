package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/store"
)

// analyzer stands in for Presidio's analyzer. find answers for one text, with
// offsets in code points, as Presidio counts them.
type analyzer struct {
	mu   sync.Mutex
	got  []analyzeRequest
	auth []string
	// status, when set, is answered instead.
	status int
	// raw, when set, is answered as it is.
	raw  string
	find func(text string) []finding
}

func (a *analyzer) serve(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in analyzeRequest
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Errorf("the analyzer was sent something that is not JSON: %v", err)
		}
		a.mu.Lock()
		a.got = append(a.got, in)
		a.auth = append(a.auth, r.Header.Get("Authorization"))
		a.mu.Unlock()
		switch {
		case a.status != 0:
			w.WriteHeader(a.status)
			return
		case a.raw != "":
			_, _ = io.WriteString(w, a.raw)
			return
		}
		out := make([][]finding, len(in.Text))
		for i, text := range in.Text {
			out[i] = []finding{}
			if a.find != nil {
				out[i] = append(out[i], a.find(text)...)
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// at finds sub in text and reports it as Presidio would, in code points.
func at(text, sub, typ string, score float64) []finding {
	before, _, ok := strings.Cut(text, sub)
	if !ok {
		return nil
	}
	start := len([]rune(before))
	end := start + len([]rune(sub))
	return []finding{{EntityType: typ, Start: &start, End: &end, Score: score}}
}

func endpointFilter(url string) policy.Filter {
	return policy.Filter{
		OrgID: "org_1", Alias: "redact", Mode: policy.FilterModeEndpoint,
		Endpoint: &policy.FilterEndpoint{URL: url, Language: "de", Refuse: []string{"CREDIT_CARD"}},
	}
}

func endpointHarness(t *testing.T, a *analyzer, edit func(*policy.Filter)) *harness {
	t.Helper()
	h := filterHarness(t, func([]string) string {
		t.Error("an endpoint filter must not call a model")
		return "[]"
	}, nil)
	f := endpointFilter(a.serve(t).URL + "/analyze")
	if edit != nil {
		edit(&f)
	}
	h.src.filters = map[string]policy.Filter{"org_1/redact": f}
	return h
}

func TestAnEndpointFilterReplacesWhatItFinds(t *testing.T) {
	a := &analyzer{find: func(text string) []finding {
		return at(text, "Jürg Müller", "PERSON", 0.85)
	}}
	h := endpointHarness(t, a, func(f *policy.Filter) {
		f.Endpoint.Entities = []string{"PERSON", "CREDIT_CARD"}
		f.Endpoint.ScoreThreshold = 0.5
		f.Endpoint.AuthHeader, f.APIKey = "", "analyzer-key"
	})

	resp := h.post(t, "/v1/chat/completions",
		`{"model":"keera-code","messages":[{"role":"user","content":"Schreib 🙂 Jürg Müller zurück"}]}`)
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200: %s", resp.StatusCode, body)
	}
	forwarded := string(<-h.upstreamBodies)
	if strings.Contains(forwarded, "Müller") {
		t.Errorf("the name reached the model: %s", forwarded)
	}
	// The emoji before the name is two code units in UTF-16 and four bytes in
	// UTF-8, but one code point: the replacement must land on the name alone.
	if !strings.Contains(forwarded, "Schreib 🙂 <PERSON> zurück") {
		t.Errorf("the name was not replaced in place: %s", forwarded)
	}

	if len(a.got) != 1 {
		t.Fatalf("the analyzer was called %d times, want once for every segment", len(a.got))
	}
	in := a.got[0]
	if in.Language != "de" || in.ScoreThreshold != 0.5 || len(in.Entities) != 2 {
		t.Errorf("sent %+v, want the filter's language, threshold and entities", in)
	}
	if a.auth[0] != "Bearer analyzer-key" {
		t.Errorf("Authorization = %q, want the stored credential as a bearer token", a.auth[0])
	}

	ev := h.sink.last(t)
	if len(ev.FilterRuns) != 1 || ev.FilterRuns[0].Outcome != store.FilterRewrite ||
		ev.FilterRuns[0].CostMicros != 0 {
		t.Errorf("filter runs = %+v, want one free rewrite", ev.FilterRuns)
	}
}

func TestAnEndpointFilterRefusesARefusingType(t *testing.T) {
	a := &analyzer{find: func(text string) []finding {
		return at(text, "4111 1111 1111 1111", "CREDIT_CARD", 1)
	}}
	h := endpointHarness(t, a, nil)

	resp := h.post(t, "/v1/chat/completions",
		`{"model":"keera-code","messages":[{"role":"user","content":"charge 4111 1111 1111 1111"}]}`)
	if resp.StatusCode != 403 {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "CREDIT_CARD") || strings.Contains(string(body), "4111") {
		t.Errorf("the refusal should name the type and not quote it: %s", body)
	}
	select {
	case sent := <-h.upstreamBodies:
		t.Fatalf("a refused request was forwarded: %s", sent)
	default:
	}
}

func TestAnEndpointFilterThatFailsRefusesTheRequest(t *testing.T) {
	cases := map[string]*analyzer{
		"an error status": {status: http.StatusInternalServerError},
		"not JSON":        {raw: "<html>proxy error</html>"},
		"too few lists":   {raw: "[]"},
		"an offset beyond the text": {
			raw: `[[{"entity_type":"PERSON","start":0,"end":999,"score":1}]]`,
		},
		"no end":       {raw: `[[{"entity_type":"PERSON","start":0,"score":1}]]`},
		"a wrong type": {raw: `[[{"entity_type":"<script>","start":0,"end":1,"score":1}]]`},
	}
	for name, a := range cases {
		t.Run(name, func(t *testing.T) {
			h := endpointHarness(t, a, nil)
			resp := h.post(t, "/v1/chat/completions",
				`{"model":"keera-code","messages":[{"role":"user","content":"hello"}]}`)
			if resp.StatusCode != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502", resp.StatusCode)
			}
			if code := errorCode(t, resp); code != "filter_failed" {
				t.Errorf("code = %q, want filter_failed", code)
			}
			select {
			case sent := <-h.upstreamBodies:
				t.Fatalf("a request was forwarded past a broken filter: %s", sent)
			default:
			}
		})
	}
}

func TestAnEndpointFilterInShadowForwardsWhatWasSent(t *testing.T) {
	a := &analyzer{status: http.StatusInternalServerError}
	h := endpointHarness(t, a, func(f *policy.Filter) { f.Shadow = true })
	resp := h.post(t, "/v1/chat/completions",
		`{"model":"keera-code","messages":[{"role":"user","content":"hello"}]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200 for a filter in shadow", resp.StatusCode)
	}
	if ev := h.sink.last(t); len(ev.FilterRuns) != 1 || ev.FilterRuns[0].Outcome != store.FilterError {
		t.Errorf("filter runs = %+v, want its failure recorded", ev.FilterRuns)
	}
}

func TestALockedEndpointFilterIsUnavailable(t *testing.T) {
	a := &analyzer{}
	h := endpointHarness(t, a, func(f *policy.Filter) { f.Limited, f.Locked = true, true })
	resp := h.post(t, "/v1/chat/completions",
		`{"model":"keera-code","messages":[{"role":"user","content":"hello"}]}`)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}
	if len(a.got) != 0 {
		t.Error("a locked endpoint was called")
	}
}

func TestAnEndpointFilterOutsideTheAllowedLocationsRefuses(t *testing.T) {
	a := &analyzer{}
	h := endpointHarness(t, a, func(f *policy.Filter) { f.Endpoint.Location = "usa" })
	res, _ := h.src.Resolve(t.Context(), testKey)
	res.AllowedLocations = []string{"ch"}
	m := h.src.models["keera-code"]
	m.Location = "ch"
	h.src.models["keera-code"] = m
	resp := h.post(t, "/v1/chat/completions",
		`{"model":"keera-code","messages":[{"role":"user","content":"hello"}]}`)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
	if code := errorCode(t, resp); code != "location_not_allowed" {
		t.Errorf("code = %q, want location_not_allowed", code)
	}
	if len(a.got) != 0 {
		t.Error("the request reached an endpoint outside the allowed locations")
	}
}

func TestBlankSegmentsAreNotSentToTheEndpoint(t *testing.T) {
	a := &analyzer{}
	s := (&harness{}).server()
	f := endpointFilter(a.serve(t).URL)
	out, _, err := s.runEndpoint(t.Context(), f, []string{"  ", "hello", ""})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.got) != 1 || len(a.got[0].Text) != 1 || a.got[0].Text[0] != "hello" {
		t.Errorf("sent %+v, want only the text with something in it", a.got)
	}
	if strings.Join(out, "|") != "  |hello|" {
		t.Errorf("out = %q, want every segment back in place", out)
	}
	a.got = nil
	if _, _, err := s.runEndpoint(t.Context(), f, []string{" "}); err != nil || len(a.got) != 0 {
		t.Errorf("nothing to read still called the endpoint: %v, %d calls", err, len(a.got))
	}
}

func TestOverlappingFindingsAreReplacedOnce(t *testing.T) {
	text := "Ruf Hans Peter Muster an"
	spans, err := findingSpans(text, append(append(
		at(text, "Hans Peter", "PERSON", 0.6),
		at(text, "Peter Muster", "PERSON", 0.85)...),
		at(text, "Muster", "LOCATION", 0.3)...), 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := redact(text, spans); got != "Ruf <PERSON> an" {
		t.Errorf("redact = %q, want one replacement for the overlapping findings", got)
	}
}

func TestARefusingTypeInsideASurerFindingStillRefuses(t *testing.T) {
	a := &analyzer{find: func(text string) []finding {
		return append(at(text, "Hans 4111111111111111", "PERSON", 0.9),
			at(text, "4111111111111111", "CREDIT_CARD", 0.6)...)
	}}
	s := (&harness{}).server()
	_, hits, err := s.runEndpoint(t.Context(), endpointFilter(a.serve(t).URL), []string{"Hans 4111111111111111"})
	if refused, ok := err.(*filterRefusedError); !ok || !strings.Contains(refused.reason, "CREDIT_CARD") {
		t.Fatalf("err = %v, want a refusal naming CREDIT_CARD", err)
	}
	if len(hits) != 2 || hits[0].Type != "CREDIT_CARD" || !hits[0].Refused {
		t.Errorf("hits = %+v, want the refusing type first", hits)
	}
}

func TestFindingsUnderTheThresholdAreKept(t *testing.T) {
	// A service may ignore score_threshold, so the gateway applies it too.
	text := "Meeting in Bern"
	spans, err := findingSpans(text, at(text, "Bern", "LOCATION", 0.3), 0.5)
	if err != nil {
		t.Fatal(err)
	}
	if got := redact(text, spans); got != text {
		t.Errorf("redact = %q, want a finding under the threshold left alone", got)
	}
}

func TestCheckingAnEndpointFilterShowsWhatItFound(t *testing.T) {
	a := &analyzer{find: func(text string) []finding {
		return at(text, "Helvetia Versicherung", "ORGANIZATION", 0.8)
	}}
	s := (&harness{}).server()
	f := endpointFilter(a.serve(t).URL)
	p := s.CheckFilter(t.Context(), f)
	if !p.OK || !p.Free || len(p.Found) != 1 || p.Found[0].Type != "ORGANIZATION" {
		t.Fatalf("probe = %+v, want a free run that found the client", p)
	}
	if !p.Segments[1].Changed || p.Segments[2].Changed {
		t.Errorf("segments = %+v, want only the client's segment changed", p.Segments)
	}

	a.find = nil
	if p := s.CheckFilter(t.Context(), f); !p.OK || len(p.Warnings) == 0 {
		t.Errorf("probe = %+v, want a warning that nothing was found", p)
	}
}

func TestTryingAnEndpointFilterCallsTheEndpoint(t *testing.T) {
	a := &analyzer{find: func(text string) []finding {
		return at(text, "Jürg Müller", "PERSON", 0.9)
	}}
	s := (&harness{}).server()
	got := s.TryFilter(t.Context(), endpointFilter(a.serve(t).URL), []string{"call Jürg Müller", "add two numbers"})
	if len(a.got) != 2 || len(got.Trials) != 2 {
		t.Fatalf("the endpoint was called %d times for %d trials, want once a prompt", len(a.got), len(got.Trials))
	}
	if tr := got.Trials[0]; tr.After != "call <PERSON>" || len(tr.Found) != 1 {
		t.Errorf("first trial = %+v, want the name replaced and found", tr)
	}
	if tr := got.Trials[1]; tr.After != "" || len(tr.Found) != 0 {
		t.Errorf("second trial = %+v, want nothing found", tr)
	}
}
