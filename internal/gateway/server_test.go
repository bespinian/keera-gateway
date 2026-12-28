package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bespinian/keera-gateway/internal/auth"
	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/metrics"
	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/ratelimit"
	"github.com/bespinian/keera-gateway/internal/store"
)

type fakeSource struct {
	resolved map[string]*policy.Resolved
	models   map[string]policy.Model
	filters  map[string]policy.Filter
	routers  map[string]policy.Router
	mcp      map[string]policy.MCPServer
	// refused is the error a presented key resolves to, such as an expired key's.
	refused map[string]error
}

func (f *fakeSource) Resolve(_ context.Context, presented string) (*policy.Resolved, error) {
	if err, ok := f.refused[presented]; ok {
		return nil, err
	}
	if r, ok := f.resolved[presented]; ok {
		return r, nil
	}
	return nil, policy.ErrUnknownKey
}

// testOrg owns a model or server keyed by its alias alone, to keep
// one-organisation tests short. Other organisations do not see it.
const testOrg = "org_1"

// Model reads a model keyed "org/alias", or by its alias alone for testOrg.
func (f *fakeSource) Model(orgID, alias string) (policy.Model, bool) {
	if m, ok := f.models[orgID+"/"+alias]; ok {
		return m, true
	}
	if orgID != testOrg {
		return policy.Model{}, false
	}
	m, ok := f.models[alias]
	return m, ok
}

func (f *fakeSource) Filter(orgID, name string) (policy.Filter, bool) {
	fl, ok := f.filters[orgID+"/"+name]
	return fl, ok
}

// MCPServer reads a server as Model does.
func (f *fakeSource) MCPServer(orgID, alias string) (policy.MCPServer, bool) {
	if m, ok := f.mcp[orgID+"/"+alias]; ok {
		return m, true
	}
	if orgID != testOrg {
		return policy.MCPServer{}, false
	}
	m, ok := f.mcp[alias]
	return m, ok
}

func (f *fakeSource) Router(orgID, alias string) (policy.Router, bool) {
	p, ok := f.routers[orgID+"/"+alias]
	return p, ok
}

func (f *fakeSource) Routers(orgID string) []policy.Router {
	out := []policy.Router{}
	for key, p := range f.routers {
		if strings.HasPrefix(key, orgID+"/") {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b policy.Router) int { return cmp.Compare(a.Alias, b.Alias) })
	return out
}

func (f *fakeSource) Models(orgID string) []policy.Model {
	out := make([]policy.Model, 0, len(f.models))
	for key, m := range f.models {
		org, _, own := strings.Cut(key, "/")
		if own && org != orgID || !own && orgID != testOrg {
			continue
		}
		if _, shadowed := f.models[orgID+"/"+key]; !own && shadowed {
			continue
		}
		out = append(out, m)
	}
	return out
}

type fakeBudgets struct {
	err error
	// creditErr is what HoldCredit answers, and credited what was taken.
	creditErr error
	// chargeErr is what ChargesPaid answers.
	chargeErr error
	mu        sync.Mutex
	charged   int64
	credited  int64
	// held is the credit held now, and mostHeld the most held at once.
	held, mostHeld int64
	// spent is what Spent reports for every window.
	spent int64
	// spentType makes every budget of that scope type read as spent, so a
	// router's budget can be over while the key's are not.
	spentType policy.ScopeType
	chargedTo []policy.Scope
	// tallied is the requests or tokens counted against each scope id.
	tallied map[string]int64
}

func (f *fakeBudgets) Allow(scopes []policy.Scope, _ time.Time) error {
	for _, sc := range scopes {
		if f.spentType != "" && sc.Type == f.spentType && sc.BudgetMicros > 0 {
			return &policy.ErrBudgetExceeded{Scope: sc, Spent: sc.BudgetMicros, Budget: sc.BudgetMicros}
		}
	}
	return f.err
}

func (f *fakeBudgets) HoldCredit(_ string, micros int64) (int64, error) {
	if f.creditErr != nil {
		return 0, f.creditErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held += micros
	f.mostHeld = max(f.mostHeld, f.held)
	return micros, nil
}

func (f *fakeBudgets) ChargesPaid(string, time.Time) error { return f.chargeErr }

func (f *fakeBudgets) ReleaseCredit(_ string, micros int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held -= micros
}

func (f *fakeBudgets) ChargeCredit(_ string, micros int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.credited += micros
}

func (f *fakeBudgets) Spent(_ policy.ScopeType, id string, _ policy.Period, _ time.Time) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n, ok := f.tallied[id]; ok {
		return n
	}
	return f.spent
}

// Tally keeps counts per scope id, which Spent then reports for that id.
func (f *fakeBudgets) Tally(scopes []policy.Scope, meter policy.Meter, n int64, _ time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, sc := range scopes {
		if sc.Meter == meter {
			if f.tallied == nil {
				f.tallied = map[string]int64{}
			}
			f.tallied[sc.ID] += n
		}
	}
}

// StartRequest counts as Tally does. EndRequest keeps the count, so a test
// sees every request let in.
func (f *fakeBudgets) StartRequest(scopes []policy.Scope, now time.Time) {
	f.Tally(scopes, policy.MeterRequests, 1, now)
}

func (f *fakeBudgets) EndRequest([]policy.Scope, time.Time) {}

func (f *fakeBudgets) Charge(scopes []policy.Scope, micros int64, _ time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chargedTo = scopes
	f.charged += micros
}

func (f *fakeBudgets) total() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.charged
}

type fakeSink struct {
	mu     sync.Mutex
	events []store.Event
	// failing is what Failing reports.
	failing bool
}

func (f *fakeSink) Failing() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failing
}

func (f *fakeSink) Record(e store.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, e)
}

func (f *fakeSink) last(t *testing.T) store.Event {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.events) == 0 {
		t.Fatal("no usage event was recorded; this request would not be billed or audited")
	}
	return f.events[len(f.events)-1]
}

func (f *fakeSink) all() []store.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.events)
}

func (f *fakeSink) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.events)
}

const testKey = auth.Prefix + "test"

type harness struct {
	gw             *httptest.Server
	src            *fakeSource
	budgets        *fakeBudgets
	sink           *fakeSink
	metrics        *metrics.Registry
	upstreamBodies chan []byte
	upstreamAuth   chan string
	// srv is the gateway behind gw, for tests that read what it measured.
	// server() returns a fresh one instead.
	srv *Server
}

// newHarness wires a gateway in front of a stand-in for vLLM.
func newHarness(t *testing.T, backend http.HandlerFunc, models map[string]policy.Model,
	resolved *policy.Resolved,
) *harness {
	t.Helper()
	return newHarnessWith(t, backend, models, resolved, Options{})
}

// newHarnessWith is newHarness with a deployment's settings.
func newHarnessWith(t *testing.T, backend http.HandlerFunc, models map[string]policy.Model,
	resolved *policy.Resolved, opts Options,
) *harness {
	t.Helper()

	h := &harness{
		budgets:        &fakeBudgets{},
		sink:           &fakeSink{},
		metrics:        metrics.New(),
		upstreamBodies: make(chan []byte, 8),
		upstreamAuth:   make(chan string, 8),
	}

	inference := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		select {
		case h.upstreamBodies <- raw:
		default:
		}
		select {
		case h.upstreamAuth <- r.Header.Get("Authorization"):
		default:
		}
		r.Body = io.NopCloser(strings.NewReader(string(raw)))
		backend(w, r)
	}))
	t.Cleanup(inference.Close)

	if models == nil {
		models = map[string]policy.Model{
			"keera-code": {
				Alias: "keera-code", Kind: policy.KindChat,
				Backends: []string{inference.URL + "/v1"}, BackendModel: "served-name",
				// 1.00 in, 4.00 per million out.
				InputMicrosPerMTok: 1_000_000, OutputMicrosPerMTok: 4_000_000,
				MaxContext: 65536, Enabled: true,
			},
		}
	} else {
		for alias, m := range models {
			if len(m.Backends) == 0 {
				m.Backends = []string{inference.URL + "/v1"}
				models[alias] = m
			}
		}
	}
	if resolved == nil {
		resolved = policy.Resolve(
			policy.Key{ID: "key_1", OrgID: "org_1", ProjectID: "project_1"}, nil, nil, nil)
	}
	h.src = &fakeSource{
		resolved: map[string]*policy.Resolved{testKey: resolved},
		models:   models,
	}

	srv := New(h.src, h.budgets, ratelimit.New(), h.sink, h.metrics, opts,
		slog.New(slog.DiscardHandler))
	h.srv = srv
	h.gw = httptest.NewServer(srv.Handler())
	t.Cleanup(h.gw.Close)
	return h
}

// server is a gateway for paths reached without the inference routes.
func (h *harness) server() *Server {
	return New(h.src, h.budgets, ratelimit.New(), h.sink, metrics.New(), Options{},
		slog.New(slog.DiscardHandler))
}

// url is the test listener's address for one inference route, with
// httpx.InferencePrefix added.
func (h *harness) url(path string) string {
	return h.gw.URL + httpx.InferencePrefix + path
}

func (h *harness) post(t *testing.T, path, body string) *http.Response {
	t.Helper()
	return h.postWithKey(t, path, body, testKey)
}

// get reads one of the routes a client lists models on, with the test key.
func (h *harness) get(t *testing.T, path string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, h.url(path), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func (h *harness) postWithKey(t *testing.T, path, body, key string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, h.url(path), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func jsonBackend(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}
}

func sseBackend(chunks ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		rc := http.NewResponseController(w)
		// One event at a time, as a backend streams them.
		for ev := range strings.SplitAfterSeq(sseStream(chunks...), "\n\n") {
			_, _ = io.WriteString(w, ev)
			_ = rc.Flush()
		}
	}
}

func TestChatCompletionRewritesTheAliasAndAccountsForTheTokens(t *testing.T) {
	h := newHarness(t, jsonBackend(`{"id":"1","choices":[{"message":{"content":"hi"}}],`+
		`"usage":{"prompt_tokens":1000,"completion_tokens":500,"total_tokens":1500}}`), nil, nil)

	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	// The alias is the client's contract; the model id is the backend's.
	var sent struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(<-h.upstreamBodies, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Model != "served-name" {
		t.Errorf("the inference plane was asked for %q, want the backend model name", sent.Model)
	}

	// The client's own credential must never reach the inference plane.
	if got := <-h.upstreamAuth; strings.Contains(got, testKey) {
		t.Errorf("the client's API key was forwarded upstream: %q", got)
	}

	ev := h.sink.last(t)
	if ev.InputTokens != 1000 || ev.OutputTokens != 500 {
		t.Errorf("tokens = %d/%d, want 1000/500", ev.InputTokens, ev.OutputTokens)
	}
	if ev.Alias != "keera-code" {
		t.Errorf("the usage event names %q; reports are read by alias", ev.Alias)
	}
	if ev.Estimated {
		t.Error("a reported usage record must not be marked as an estimate")
	}
	// 1000 in at 1.00/M plus 500 out at 4.00/M.
	if want := int64(1000 + 2000); ev.CostMicros != want {
		t.Errorf("cost = %d, want %d", ev.CostMicros, want)
	}
	if h.budgets.total() != ev.CostMicros {
		t.Errorf("charged %d against budgets, want %d", h.budgets.total(), ev.CostMicros)
	}
	if ev.OrgID != "org_1" || ev.ProjectID != "project_1" {
		t.Errorf("event = %+v, want the key's org and project for attribution", ev)
	}
}

// GitLab's agents send Anthropic's "any", which vLLM refuses with a 400.
func TestAChatCompletionThatMustCallAToolSaysSoInOpenAIsWords(t *testing.T) {
	h := newHarness(t, jsonBackend(`{"id":"1","choices":[{"message":{"content":"hi"}}]}`), nil, nil)

	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[],`+
		`"tools":[{"type":"function","function":{"name":"answer","parameters":{}}}],"tool_choice":"any"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var sent struct {
		ToolChoice string `json:"tool_choice"`
	}
	if err := json.Unmarshal(<-h.upstreamBodies, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.ToolChoice != "required" {
		t.Errorf("tool_choice = %q, want required", sent.ToolChoice)
	}
}

func TestStreamingHidesTheInjectedUsageChunkButStillBills(t *testing.T) {
	h := newHarness(t, sseBackend(
		`{"choices":[{"delta":{"content":"a"}}]}`,
		`{"choices":[{"delta":{"content":"b"}}]}`,
		`{"choices":[],"usage":{"prompt_tokens":30,"completion_tokens":2,"total_tokens":32}}`,
	), nil, nil)

	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[],"stream":true}`)
	body, _ := io.ReadAll(resp.Body)

	if got := resp.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Errorf("X-Accel-Buffering = %q, want \"no\" - without it an ingress buffers the stream", got)
	}
	if strings.Contains(string(body), `"usage"`) {
		t.Errorf("the gateway's own usage chunk reached the client:\n%s", body)
	}
	if !strings.Contains(string(body), `"content":"a"`) {
		t.Errorf("generated content was lost:\n%s", body)
	}

	// The upstream was asked for the usage the client did not know to request.
	if !strings.Contains(string(<-h.upstreamBodies), `"include_usage":true`) {
		t.Error("include_usage was not added, so the stream would have been billed as free")
	}

	ev := h.sink.last(t)
	if !ev.Stream {
		t.Error("the event does not record that this was a stream")
	}
	if ev.InputTokens != 30 || ev.OutputTokens != 2 {
		t.Errorf("tokens = %d/%d, want 30/2", ev.InputTokens, ev.OutputTokens)
	}
	if ev.TTFT <= 0 {
		t.Error("time to first token was not recorded")
	}
}

func TestStreamingPassesThroughAUsageChunkTheClientAskedFor(t *testing.T) {
	h := newHarness(t, sseBackend(
		`{"choices":[{"delta":{"content":"a"}}]}`,
		`{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`,
	), nil, nil)

	resp := h.post(t, "/v1/chat/completions",
		`{"model":"keera-code","messages":[],"stream":true,"stream_options":{"include_usage":true}}`)
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), `"usage"`) {
		t.Errorf("a client that asked for usage did not receive it:\n%s", body)
	}
}

func TestUnknownAndForbiddenModelsAreIndistinguishable(t *testing.T) {
	// A 403 for a model that exists would let any key discover another
	// project's models.
	restricted := policy.Resolve(
		policy.Key{ID: "key_1", OrgID: "org_1"},
		&policy.Limits{AllowedModels: []string{"keera-code"}}, nil, nil)

	models := map[string]policy.Model{
		"keera-code":    {Alias: "keera-code", Kind: policy.KindChat, BackendModel: "a", Enabled: true},
		"keera-premium": {Alias: "keera-premium", Kind: policy.KindChat, BackendModel: "b", Enabled: true},
		"keera-embed":   {Alias: "keera-embed", Kind: policy.KindEmbedding, BackendModel: "c", Enabled: true},
		"keera-off":     {Alias: "keera-off", Kind: policy.KindChat, BackendModel: "d"},
	}
	h := newHarness(t, jsonBackend(`{}`), models, restricted)

	for _, alias := range []string{"keera-premium", "keera-nonexistent", "keera-embed", "keera-off"} {
		t.Run(alias, func(t *testing.T) {
			resp := h.post(t, "/v1/chat/completions", `{"model":"`+alias+`","messages":[]}`)
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("status = %d, want 404", resp.StatusCode)
			}
		})
	}
	// Refused requests are recorded but not billed.
	if h.sink.count() != 4 {
		t.Errorf("recorded %d refusals, want 4; a refusal nobody kept cannot be "+
			"explained to the developer it happened to", h.sink.count())
	}
	for _, ev := range h.sink.all() {
		if ev.Status != http.StatusNotFound {
			t.Errorf("recorded status = %d, want 404", ev.Status)
		}
		if ev.CostMicros != 0 || ev.InputTokens != 0 || ev.OutputTokens != 0 {
			t.Errorf("a refusal was billed: %+v", ev)
		}
	}
}

func TestAuthenticationFailures(t *testing.T) {
	h := newHarness(t, jsonBackend(`{}`), nil, nil)
	tests := []struct{ name, key string }{
		{"no key at all", ""},
		{"a key that does not exist", auth.Prefix + "nope"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := h.postWithKey(t, "/v1/chat/completions", `{"model":"keera-code"}`, tc.key)
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("status = %d, want 401", resp.StatusCode)
			}
			var envelope struct {
				Error struct{ Type, Code string } `json:"error"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
				t.Fatalf("the error envelope is not parseable, which reads to a client as a blank failure: %v", err)
			}
			if envelope.Error.Type == "" {
				t.Error("the error envelope has no type")
			}
		})
	}
}

func TestAnUnknownInferencePathSaysHowToReachARoute(t *testing.T) {
	h := newHarness(t, jsonBackend(`{}`), nil, nil)
	tests := []struct{ method, path, want string }{
		// A client pointed at the base URL itself, as from a browser.
		{http.MethodGet, "/api/v1", "no route GET /api/v1; see https://docs.keera.ch/use/api/"},
		{http.MethodGet, "/api/v1/chat/completions", "/api/v1/chat/completions takes POST, not GET"},
		{http.MethodPut, "/api/mcp/files", "takes GET, POST or DELETE, not PUT"},
	}
	for _, tc := range tests {
		req, _ := http.NewRequest(tc.method, h.gw.URL+tc.path, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), tc.want) {
			t.Errorf("%s %s: %d %s; want 404 saying %q", tc.method, tc.path, resp.StatusCode, body, tc.want)
		}
	}
}

func TestAnUnknownInferencePathAnswersJSON(t *testing.T) {
	h := newHarness(t, jsonBackend(`{}`), nil, nil)
	for _, path := range []string{"/v1/chat/completion", "/v2/chat/completions"} {
		resp := h.post(t, path, `{}`)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", path, resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("%s: content type = %q, want JSON a client can parse", path, ct)
		}
		var envelope struct {
			Error struct{ Code string } `json:"error"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil ||
			envelope.Error.Code != "not_found" {
			t.Errorf("%s: envelope = %+v, %v; want code not_found", path, envelope, err)
		}
	}
}

func TestBudgetExceededIsNotRetryable(t *testing.T) {
	h := newHarness(t, jsonBackend(`{}`), nil, nil)
	h.budgets.err = &policy.ErrBudgetExceeded{
		Scope:  policy.Scope{Type: policy.ScopeProject, ID: "project_1", Period: policy.PeriodMonth},
		Spent:  2_000_000,
		Budget: 1_000_000,
	}
	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
	// 429 would make a client retry against a limit that lasts until the
	// period ends.
	if resp.StatusCode != http.StatusPaymentRequired {
		t.Errorf("status = %d, want 402", resp.StatusCode)
	}
}

func TestRateLimitReturns429WithRetryAfter(t *testing.T) {
	limited := policy.Resolve(policy.Key{ID: "key_1", OrgID: "org_1"},
		&policy.Limits{RateLimits: []policy.RateLimit{{Requests: 1}}}, nil, nil)
	h := newHarness(t, jsonBackend(`{"usage":{"prompt_tokens":1,"completion_tokens":1}}`), nil, limited)

	if resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`); resp.StatusCode != 200 {
		t.Fatalf("the first request should be admitted, got %d", resp.StatusCode)
	}
	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", resp.StatusCode)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Error("a 429 without Retry-After leaves a client guessing")
	}
}

func TestARateLimitPerDayCountsOnlyWhatItLetThrough(t *testing.T) {
	limited := policy.Resolve(policy.Key{ID: "key_1", OrgID: "org_1"},
		&policy.Limits{RateLimits: []policy.RateLimit{{Requests: 2, Period: policy.PeriodDay}}}, nil, nil)
	h := newHarness(t, jsonBackend(`{"usage":{"prompt_tokens":1,"completion_tokens":1}}`), nil, limited)

	const body = `{"model":"keera-code","messages":[]}`
	for i := range 2 {
		if resp := h.post(t, "/v1/chat/completions", body); resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d: status = %d, want 200", i, resp.StatusCode)
		}
	}
	if ev := h.sink.last(t); !slices.ContainsFunc(ev.Scopes, func(sc policy.Scope) bool {
		return sc.ID == "org_1|requests"
	}) {
		t.Errorf("scopes = %+v, want the admitted request counted against the day", ev.Scopes)
	}

	resp := h.post(t, "/v1/chat/completions", body)
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusTooManyRequests ||
		!strings.Contains(string(raw), "requests_quota_exceeded") {
		t.Fatalf("status = %d, want 429 over the daily limit: %s", resp.StatusCode, raw)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Error("a 429 without Retry-After leaves a client guessing")
	}
	if ev := h.sink.last(t); slices.ContainsFunc(ev.Scopes, func(sc policy.Scope) bool {
		return sc.Meter != policy.MeterCost
	}) {
		t.Errorf("scopes = %+v, want the refusal not counted against the day", ev.Scopes)
	}
	if got := h.budgets.Spent(policy.ScopeOrg, "org_1|requests", policy.PeriodDay, time.Now()); got != 2 {
		t.Errorf("counted %d requests, want the 2 let through", got)
	}
}

func TestARefusedRequestDoesNotSpendTheLevelsAboveIt(t *testing.T) {
	// One project is over its rate limit; another in the same organisation is
	// not. Refusals must not use up the organisation's limit.
	rpm := func(n int64) *policy.Limits {
		return &policy.Limits{RateLimits: []policy.RateLimit{{Requests: n}}}
	}
	org := rpm(3)
	busy := policy.Resolve(policy.Key{ID: "key_a", OrgID: "org_1", ProjectID: "project_1"},
		org, rpm(1), nil)
	quiet := policy.Resolve(policy.Key{ID: "key_b", OrgID: "org_1", ProjectID: "project_2"},
		org, nil, nil)

	h := newHarness(t, jsonBackend(`{"usage":{"prompt_tokens":1,"completion_tokens":1}}`),
		nil, busy)
	const otherKey = testKey + "_b"
	h.src.resolved[otherKey] = quiet

	const body = `{"model":"keera-code","messages":[]}`
	if resp := h.post(t, "/v1/chat/completions", body); resp.StatusCode != http.StatusOK {
		t.Fatalf("the busy project's first request should be admitted, got %d", resp.StatusCode)
	}
	for i := range 5 {
		resp := h.post(t, "/v1/chat/completions", body)
		if resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("refusal %d: status = %d, want 429", i, resp.StatusCode)
		}
		if got := resp.Header.Get("X-Keera-RateLimit-Scope"); got != string(policy.ScopeProject) {
			t.Errorf("the refusal names the %q limit, want the project's", got)
		}
	}

	// The organisation allows three a minute and one is used. The other
	// project gets the remaining two.
	for i := range 2 {
		resp := h.postWithKey(t, "/v1/chat/completions", body, otherKey)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("the quiet project's request %d: status = %d, want 200 - the "+
				"organisation was charged for requests it never forwarded",
				i, resp.StatusCode)
		}
	}
	resp := h.postWithKey(t, "/v1/chat/completions", body, otherKey)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("status = %d, want 429: the organisation's own limit should bind now",
			resp.StatusCode)
	}
	if got := resp.Header.Get("X-Keera-RateLimit-Scope"); got != string(policy.ScopeOrg) {
		t.Errorf("the refusal names the %q limit, want the organisation's", got)
	}
}

func TestUpstreamUnreachableIsRecorded(t *testing.T) {
	models := map[string]policy.Model{
		"keera-code": {
			Alias: "keera-code", Kind: policy.KindChat, BackendModel: "served",
			// A port nothing listens on.
			Backends: []string{"http://127.0.0.1:1/v1"}, Enabled: true, OrgID: testOrg,
		},
	}
	h := newHarness(t, jsonBackend(`{}`), models, nil)
	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
	if ev := h.sink.last(t); ev.Status != http.StatusBadGateway {
		t.Errorf("the failure was not recorded: %+v", ev)
	}
	var out strings.Builder
	h.metrics.Write(&out)
	if !strings.Contains(out.String(),
		`keera_upstream_errors_total{model="keera-code",org="org_1"} 1`) {
		t.Errorf("the failure was not counted exactly once:\n%s", out.String())
	}
}

func TestDispatchFailsOverToTheNextBackend(t *testing.T) {
	models := map[string]policy.Model{
		"keera-code": {
			Alias: "keera-code", Kind: policy.KindChat, BackendModel: "served", Enabled: true,
		},
	}
	h := newHarness(t, jsonBackend(`{"usage":{"prompt_tokens":2,"completion_tokens":2}}`), models, nil)
	// Put a dead backend in front of the live one.
	m := h.src.models["keera-code"]
	m.Backends = append([]string{"http://127.0.0.1:1/v1"}, m.Backends...)
	h.src.models["keera-code"] = m

	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200 - a dead replica must not fail the request", resp.StatusCode)
	}
}

// A slow backend may still be generating, so the request is not resent to the
// next one.
func TestASlowBackendIsNotFollowedByTheNextOne(t *testing.T) {
	release := make(chan struct{})
	var slowHits, nextHits atomic.Int32
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		slowHits.Add(1)
		<-release
	}))
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(release) })
	next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextHits.Add(1)
		jsonBackend(`{}`)(w, r)
	}))
	t.Cleanup(next.Close)

	models := map[string]policy.Model{
		"keera-code": {
			Alias: "keera-code", OrgID: testOrg, Kind: policy.KindChat, BackendModel: "served",
			Backends: []string{slow.URL + "/v1", next.URL + "/v1"}, Enabled: true,
		},
	}
	h := newHarnessWith(t, jsonBackend(`{}`), models, nil,
		Options{UpstreamHeaderTimeout: 50 * time.Millisecond})

	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
	if slowHits.Load() != 1 || nextHits.Load() != 0 {
		t.Errorf("slow backend hit %d times, next %d; want 1 and 0",
			slowHits.Load(), nextHits.Load())
	}
	var out strings.Builder
	h.metrics.Write(&out)
	if !strings.Contains(out.String(),
		`keera_upstream_errors_total{model="keera-code",org="org_1"} 1`) {
		t.Errorf("the failure was not counted exactly once:\n%s", out.String())
	}
}

func TestUpstreamErrorsArePassedThroughUnchanged(t *testing.T) {
	// vLLM's own error text tells a developer their prompt was too long.
	backend := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"maximum context length is 65536 tokens"}}`)
	}
	h := newHarness(t, backend, nil, nil)
	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want the upstream's 400", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "maximum context length") {
		t.Errorf("the upstream's message was lost:\n%s", body)
	}
	if ev := h.sink.last(t); ev.Status != http.StatusBadRequest {
		t.Errorf("a refused request must still be recorded, got %+v", ev)
	}
}

func TestAProvidersRetryHeadersReachTheClient(t *testing.T) {
	// Without them, a client told 429 or 529 can only guess when to retry.
	backend := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "7")
		w.Header().Set("Retry-After-Ms", "6500")
		w.Header().Set("X-Should-Retry", "true")
		w.WriteHeader(529)
		_, _ = io.WriteString(w, `{"error":{"message":"overloaded"}}`)
	}
	h := newHarness(t, backend, nil, nil)
	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
	if resp.StatusCode != 529 {
		t.Fatalf("status = %d, want the upstream's 529", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != "7" {
		t.Errorf("Retry-After = %q, want the provider's 7", got)
	}
	if got := resp.Header.Get("Retry-After-Ms"); got != "6500" {
		t.Errorf("Retry-After-Ms = %q, want the provider's 6500", got)
	}
	if got := resp.Header.Get("X-Should-Retry"); got != "true" {
		t.Errorf("X-Should-Retry = %q, want the provider's true", got)
	}
}

// A key reaches only its organisation's models, even when aliases clash.
func TestAKeyReachesItsOrganisationsOwnModelsAndNoOtherTenants(t *testing.T) {
	chat := func(alias, served string, org string) policy.Model {
		return policy.Model{
			OrgID: org, Alias: alias, Kind: policy.KindChat, BackendModel: served,
			Enabled: true,
		}
	}
	models := map[string]policy.Model{
		"org_1/fast":  chat("fast", "own-fast", "org_1"),
		"org_2/fast":  chat("fast", "their-fast", "org_2"),
		"org_1/mine":  chat("mine", "own-mine", "org_1"),
		"org_2/other": chat("other", "their-model", "org_2"),
	}
	h := newHarness(t, jsonBackend(`{"id":"1","choices":[{"message":{"content":"hi"}}]}`),
		models, nil)

	for alias, want := range map[string]string{"fast": "own-fast", "mine": "own-mine"} {
		resp := h.post(t, "/v1/chat/completions", `{"model":"`+alias+`","messages":[]}`)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", alias, resp.StatusCode)
		}
		var sent struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(<-h.upstreamBodies, &sent); err != nil {
			t.Fatal(err)
		}
		if sent.Model != want {
			t.Errorf("%s reached the backend as %q, want %q", alias, sent.Model, want)
		}
	}
	if resp := h.post(t, "/v1/chat/completions", `{"model":"other","messages":[]}`); resp.StatusCode != http.StatusNotFound {
		t.Errorf("another tenant's model answered with %d, want 404", resp.StatusCode)
	}

	resp := h.get(t, "/v1/models")
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, m := range out.Data {
		listed = append(listed, m.ID)
	}
	slices.Sort(listed)
	// One fast, not two: org_2's is not this key's.
	if want := []string{"fast", "mine"}; !slices.Equal(listed, want) {
		t.Errorf("/v1/models lists %v, want %v", listed, want)
	}
}

// A key of another organisation must not reach testOrg's models.
func TestAKeyOfAnotherOrganisationDoesNotReachTheDefaultModels(t *testing.T) {
	other := policy.Resolve(policy.Key{ID: "key_2", OrgID: "org_2"}, nil, nil, nil)
	h := newHarness(t, jsonBackend(`{"id":"1","choices":[{"message":{"content":"hi"}}]}`),
		nil, other)
	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("another organisation's model answered with %d, want 404", resp.StatusCode)
	}
}

// An alias may hold a slash, and clients send it escaped or not.
func TestGetModelTakesAnAliasWithASlash(t *testing.T) {
	models := map[string]policy.Model{
		"anthropic/claude-sonnet-4-5": {
			Alias: "anthropic/claude-sonnet-4-5",
			Kind:  policy.KindChat, BackendModel: "a", Enabled: true,
		},
	}
	h := newHarness(t, jsonBackend(`{}`), models, nil)
	for _, path := range []string{
		"/v1/models/anthropic/claude-sonnet-4-5", "/v1/models/anthropic%2Fclaude-sonnet-4-5",
	} {
		resp := h.get(t, path)
		var got modelEntry
		_ = json.NewDecoder(resp.Body).Decode(&got)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || got.ID != "anthropic/claude-sonnet-4-5" {
			t.Errorf("%s: status %d, id %q, want 200 and the alias", path, resp.StatusCode, got.ID)
		}
	}
}

func TestListModelsShowsOnlyWhatTheKeyMayUse(t *testing.T) {
	restricted := policy.Resolve(policy.Key{ID: "key_1", OrgID: "org_1"},
		&policy.Limits{AllowedModels: []string{"keera-code"}}, nil, nil)
	models := map[string]policy.Model{
		"keera-code": {
			Alias: "keera-code", Kind: policy.KindChat, BackendModel: "a", MaxContext: 65536,
			ReleaseDate: "2026-03-01", Location: "ch", Enabled: true,
		},
		"keera-premium": {Alias: "keera-premium", Kind: policy.KindChat, BackendModel: "b", Enabled: true},
		"keera-off":     {Alias: "keera-off", Kind: policy.KindChat, BackendModel: "c"},
	}
	h := newHarness(t, jsonBackend(`{}`), models, restricted)

	resp := h.get(t, "/v1/models")

	var out struct {
		Object string `json:"object"`
		Data   []struct {
			ID         string `json:"id"`
			Created    int64  `json:"created"`
			MaxContext int    `json:"max_context_tokens"`
			Location   string `json:"location"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Object != "list" {
		t.Errorf("object = %q, want \"list\" - clients parse the OpenAI shape", out.Object)
	}
	if len(out.Data) != 1 || out.Data[0].ID != "keera-code" {
		t.Fatalf("data = %+v, want only keera-code", out.Data)
	}
	if out.Data[0].MaxContext != 65536 {
		t.Errorf("max_context_tokens = %d, want it advertised so clients can size a request",
			out.Data[0].MaxContext)
	}
	// OpenAI's "created" is the model's release date.
	if want := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC).Unix(); out.Data[0].Created != want {
		t.Errorf("created = %d, want the release date %d", out.Data[0].Created, want)
	}
	if out.Data[0].Location != "ch" {
		t.Errorf("location = %q, want ch, so a client can tell where prompts go",
			out.Data[0].Location)
	}
}

func TestListModelsReadsAsAnthropicsListToo(t *testing.T) {
	// Anthropic's SDKs list models from the same path, and read other names.
	models := map[string]policy.Model{
		"keera-code": {
			Alias: "keera-code", Kind: policy.KindChat, BackendModel: "a",
			ReleaseDate: "2026-03-01", Enabled: true,
		},
	}
	h := newHarness(t, jsonBackend(`{}`), models, nil)
	req, _ := http.NewRequest(http.MethodGet, h.url("/v1/models"), nil)
	req.Header.Set("x-api-key", testKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		HasMore bool   `json:"has_more"`
		FirstID string `json:"first_id"`
		Data    []struct {
			Type        string `json:"type"`
			DisplayName string `json:"display_name"`
			CreatedAt   string `json:"created_at"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.HasMore || out.FirstID != "keera-code" || len(out.Data) != 1 {
		t.Fatalf("list = %+v, want one page starting at keera-code", out)
	}
	m := out.Data[0]
	if m.Type != "model" || m.DisplayName != "keera-code" || m.CreatedAt != "2026-03-01T00:00:00Z" {
		t.Errorf("model = %+v, want type model, the alias as its name and the release date", m)
	}
}

func TestEmbeddingsGoToTheirOwnSurface(t *testing.T) {
	models := map[string]policy.Model{
		"keera-embed": {Alias: "keera-embed", Kind: policy.KindEmbedding, BackendModel: "e", Enabled: true},
	}
	h := newHarness(t, jsonBackend(`{"data":[],"usage":{"prompt_tokens":9}}`), models, nil)
	resp := h.post(t, "/v1/embeddings", `{"model":"keera-embed","input":"hello"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if ev := h.sink.last(t); ev.InputTokens != 9 {
		t.Errorf("embedding tokens = %d, want 9", ev.InputTokens)
	}
}

// Both rerank paths go to the backend's /rerank. vLLM and Infomaniak count
// only total_tokens, which is billed as input.
func TestRerankGoesToTheBackendsRerankFromBothPaths(t *testing.T) {
	paths := make(chan string, 2)
	backend := func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
		jsonBackend(`{"id":"r1","model":"bge-served","results":[{"index":1,"relevance_score":0.9}],`+
			`"usage":{"total_tokens":12}}`)(w, r)
	}
	models := map[string]policy.Model{
		"keera-rerank": {
			Alias: "keera-rerank", Kind: policy.KindRerank, BackendModel: "bge-served",
			InputMicrosPerMTok: 1_000_000, Enabled: true,
		},
	}
	h := newHarness(t, backend, models, nil)
	for _, path := range []string{"/v1/rerank", "/v2/rerank"} {
		resp := h.post(t, path, `{"model":"keera-rerank","query":"q","documents":["a","b"]}`)
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status = %d, body = %s", path, resp.StatusCode, body)
		}
		if got := <-paths; got != "/v1/rerank" {
			t.Errorf("%s went to %s, want /v1/rerank", path, got)
		}
		if !strings.Contains(string(body), `"model":"keera-rerank"`) {
			t.Errorf("%s: the answer names the backend's model: %s", path, body)
		}
		if ev := h.sink.last(t); ev.InputTokens != 12 || ev.OutputTokens != 0 {
			t.Errorf("%s: tokens = %d/%d, want 12/0", path, ev.InputTokens, ev.OutputTokens)
		}
	}
	// A rerank model answers nowhere else, and a chat model not here.
	resp := h.post(t, "/v1/embeddings", `{"model":"keera-rerank","input":"q"}`)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "/v1/rerank") {
		t.Errorf("status = %d, body = %s; want a 404 naming /v1/rerank", resp.StatusCode, body)
	}
}

// The window holds one document at a time, and a reranker shortens a long one
// itself, so the total is no reason to refuse.
func TestALongRerankIsNotRefusedForItsLength(t *testing.T) {
	models := map[string]policy.Model{
		"keera-rerank": {
			Alias: "keera-rerank", Kind: policy.KindRerank, BackendModel: "bge-served",
			MaxContext: 100, Enabled: true,
		},
	}
	h := newHarness(t, jsonBackend(`{"results":[],"usage":{"total_tokens":1}}`), models, nil)
	doc := strings.Repeat("word ", 1000)
	resp := h.post(t, "/v1/rerank",
		`{"model":"keera-rerank","query":"q","documents":["`+doc+`","`+doc+`"]}`)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
}

func TestAModelAtTheWrongEndpointIsToldWhereItIsServed(t *testing.T) {
	// "Does not exist" sent people looking for a model that was there.
	models := map[string]policy.Model{
		"keera-code": {Alias: "keera-code", Kind: policy.KindChat, BackendModel: "c", Enabled: true},
	}
	h := newHarness(t, jsonBackend(`{}`), models, nil)
	resp := h.post(t, "/v1/completions", `{"model":"keera-code","prompt":"x"}`)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "/v1/chat/completions") {
		t.Errorf("status = %d, body = %s; want a 404 naming /v1/chat/completions", resp.StatusCode, body)
	}
}

func TestMalformedRequestsAreRejectedBeforeTheInferencePlane(t *testing.T) {
	h := newHarness(t, jsonBackend(`{}`), nil, nil)
	tests := []struct {
		name, body string
	}{
		{"not JSON", `{"model":`},
		{"no model", `{"messages":[]}`},
		{"an empty model", `{"model":"","messages":[]}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := h.post(t, "/v1/chat/completions", tc.body)
			if resp.StatusCode < 400 || resp.StatusCode >= 500 {
				t.Errorf("status = %d, want a 4xx", resp.StatusCode)
			}
		})
	}
	select {
	case body := <-h.upstreamBodies:
		t.Errorf("a malformed request reached the inference plane: %s", body)
	default:
	}
}

func TestACancelledStreamIsStillCharged(t *testing.T) {
	// The tokens were generated, so a cancelled request is still charged, or
	// cancelling would dodge any budget.
	released := make(chan struct{})
	backend := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		rc := http.NewResponseController(w)
		for range 3 {
			_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"x"}}]}`+"\n\n")
			_ = rc.Flush()
		}
		<-released // the usage chunk never arrives, because the client leaves first
	}
	h := newHarness(t, backend, nil, nil)
	t.Cleanup(func() { close(released) })

	ctx, cancel := context.WithCancel(t.Context())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost,
		h.url("/v1/chat/completions"),
		strings.NewReader(`{"model":"keera-code","messages":[],"stream":true}`))
	req.Header.Set("Authorization", "Bearer "+testKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	buf := make([]byte, 64)
	if _, err := resp.Body.Read(buf); err != nil {
		t.Fatalf("reading the first chunk: %v", err)
	}
	cancel()
	_ = resp.Body.Close()

	deadline := time.Now().Add(2 * time.Second)
	for h.sink.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	ev := h.sink.last(t)
	if !ev.Canceled {
		t.Error("the event does not record that the client disconnected")
	}
	if !ev.Estimated {
		t.Error("token counts inferred from a cut-short stream must be marked as estimates")
	}
	if ev.OutputTokens == 0 {
		t.Error("generated tokens were not counted, so the request would be free")
	}
	if ev.InputTokens == 0 {
		t.Error("the prompt was not estimated, so the input side would be free")
	}
	if h.budgets.total() == 0 {
		t.Error("nothing was charged against the budget for a cancelled stream")
	}
}

func TestServeChatEnforcesTheKeysGuardrails(t *testing.T) {
	// The playground hands a request here for one of the user's keys. It
	// takes the key's own path: alias rewritten, allow-list held, key billed.
	models := map[string]policy.Model{
		"keera-code": {
			Alias: "keera-code", Kind: policy.KindChat, BackendModel: "served-name",
			InputMicrosPerMTok: 1_000_000, OutputMicrosPerMTok: 4_000_000, Enabled: true,
		},
		"keera-premium": {
			Alias: "keera-premium", Kind: policy.KindChat, BackendModel: "premium", Enabled: true,
		},
	}
	h := newHarness(t, jsonBackend(`{"choices":[{"message":{"content":"hi"}}],`+
		`"usage":{"prompt_tokens":1000,"completion_tokens":500}}`), models, nil)
	res := policy.Resolve(policy.Key{ID: "key_1", OrgID: "org_1", UserID: "user_7"},
		&policy.Limits{AllowedModels: []string{"keera-code"}}, nil, nil)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.server().ServeChat(w, r, res)
	}))
	t.Cleanup(srv.Close)

	post := func(body string) *http.Response {
		t.Helper()
		resp, err := http.Post(srv.URL, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}

	resp := post(`{"model":"keera-code","messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var sent map[string]any
	if err := json.Unmarshal(<-h.upstreamBodies, &sent); err != nil {
		t.Fatal(err)
	}
	if sent["model"] != "served-name" {
		t.Errorf("model = %v, want the backend name", sent["model"])
	}

	ev := h.sink.last(t)
	if ev.OrgID != "org_1" || ev.UserID != "user_7" || ev.KeyID != "key_1" {
		t.Errorf("event = %+v; a panel request is the key's and the person's", ev)
	}
	if h.budgets.total() == 0 {
		t.Error("a request made from the panel has to be charged like any other")
	}

	// A model outside the allow-list is refused here too, or the panel would
	// bypass every guardrail.
	if got := post(`{"model":"keera-premium","messages":[]}`).StatusCode; got != http.StatusNotFound {
		t.Errorf("status = %d for a disallowed alias, want 404", got)
	}
}

// A model on a hosted endpoint sends that endpoint's credential, not the
// developer's.
func TestHostedModelSendsTheEndpointsOwnCredential(t *testing.T) {
	seen := make(chan string, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"hi"}}]}`)
	}))
	defer upstream.Close()

	models := map[string]policy.Model{"keera-frontier": {
		Alias: "keera-frontier", Kind: policy.KindChat,
		Backends: []string{upstream.URL + "/v1"}, BackendModel: "claude-opus-5",
		APIKey: "sk-ant-upstream", Enabled: true,
	}}
	src := &fakeSource{
		resolved: map[string]*policy.Resolved{testKey: policy.Resolve(
			policy.Key{ID: "key_1", OrgID: "org_1"}, nil, nil, nil)},
		models: models,
	}

	srv := New(src, &fakeBudgets{}, ratelimit.New(), &fakeSink{}, metrics.New(),
		Options{}, slog.New(slog.DiscardHandler))
	gw := httptest.NewServer(srv.Handler())
	defer gw.Close()

	post := func(t *testing.T) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, gw.URL+httpx.InferencePrefix+"/v1/chat/completions",
			strings.NewReader(`{"model":"keera-frontier","messages":[{"role":"user","content":"hi"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+testKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
	}

	post(t)
	if got := <-seen; got != "Bearer sk-ant-upstream" {
		t.Errorf("upstream saw %q, want the model's stored credential", got)
	}

	// With no key stored the request still goes, so the endpoint's own 401
	// shows.
	m := models["keera-frontier"]
	m.APIKey = ""
	models["keera-frontier"] = m
	post(t)
	if got := <-seen; got != "" {
		t.Errorf("upstream saw %q, want no credential at all", got)
	}
}

// budgeted is a key with both kinds of limit, for the header assertions.
func budgeted() *policy.Resolved {
	return policy.Resolve(policy.Key{ID: "key_1", OrgID: "org_1"},
		&policy.Limits{
			RateLimits: []policy.RateLimit{{Requests: 10}},
			Budgets:    []policy.Budget{{BudgetMicros: 1_000_000, Period: policy.PeriodMonth}},
		}, nil, nil)
}

func TestLimitHeadersRideEveryAnswer(t *testing.T) {
	// Without headers, a developer first learns of a budget when their agent
	// stops.
	h := newHarnessWith(t, jsonBackend(`{"usage":{"prompt_tokens":1,"completion_tokens":1}}`),
		nil, budgeted(), Options{})
	h.budgets.spent = 400_000

	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	for header, want := range map[string]string{
		"X-Keera-Budget-Scope":           "org",
		"X-Keera-Budget-Limit":           "1.00",
		"X-Keera-Budget-Remaining":       "0.60",
		"X-RateLimit-Limit-Requests":     "10",
		"X-RateLimit-Remaining-Requests": "9",
	} {
		if got := resp.Header.Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	if _, err := time.Parse(time.RFC3339, resp.Header.Get("X-Keera-Budget-Reset")); err != nil {
		t.Errorf("X-Keera-Budget-Reset is not a timestamp a client can act on: %v", err)
	}
}

func TestASpentBudgetSaysWhenItLiftsAndWhereToLook(t *testing.T) {
	h := newHarnessWith(t, jsonBackend(`{}`), nil, budgeted(),
		Options{PanelURL: "https://keera.example.ch"})
	h.budgets.err = &policy.ErrBudgetExceeded{
		Scope:    policy.Scope{Type: policy.ScopeProject, ID: "project_1", Period: policy.PeriodMonth},
		Spent:    2_000_000,
		Budget:   1_000_000,
		ResetsAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC),
	}

	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
	if resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402", resp.StatusCode)
	}
	var envelope struct {
		Error struct{ Message string } `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		t.Fatal(err)
	}
	// This message is all the user sees, so it must say what to do.
	for _, want := range []string{"your project", "1 October 2026", "https://keera.example.ch/access"} {
		if !strings.Contains(envelope.Error.Message, want) {
			t.Errorf("the refusal does not say %q: %s", want, envelope.Error.Message)
		}
	}
}

func TestAnExpiredKeySaysItCanBeRotated(t *testing.T) {
	h := newHarnessWith(t, jsonBackend(`{}`), nil, nil,
		Options{PanelURL: "https://keera.example.ch"})
	h.src.refused = map[string]error{testKey: policy.ErrKeyExpired}

	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
	var envelope struct {
		Error struct{ Message, Code string } `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Error.Code != "expired_api_key" {
		t.Errorf("code = %q, want expired_api_key", envelope.Error.Code)
	}
	// A member can rotate their own expired key, so the message says how.
	for _, want := range []string{"https://keera.example.ch/keys", "keera key rotate"} {
		if !strings.Contains(envelope.Error.Message, want) {
			t.Errorf("the refusal does not say %q: %s", want, envelope.Error.Message)
		}
	}
}

func TestRefusalsAreRecordedWithTheirReason(t *testing.T) {
	// Every refusal must be in the usage log, where the panel reads it.
	limited := policy.Resolve(policy.Key{ID: "key_1", OrgID: "org_1"},
		&policy.Limits{RateLimits: []policy.RateLimit{{Requests: 1}}}, nil, nil)
	h := newHarness(t, jsonBackend(`{"usage":{"prompt_tokens":1,"completion_tokens":1}}`),
		nil, limited)

	h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
	if resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", resp.StatusCode)
	}

	ev := h.sink.last(t)
	if ev.Status != http.StatusTooManyRequests {
		t.Errorf("recorded status = %d, want 429", ev.Status)
	}
	if ev.Alias != "keera-code" || ev.KeyID != "key_1" {
		t.Errorf("a refusal that names neither the model nor the key cannot be "+
			"attributed to anyone: %+v", ev)
	}
	if ev.CostMicros != 0 {
		t.Errorf("a refusal was billed %d", ev.CostMicros)
	}
}

func TestTheSystemPromptReachesTheInferencePlaneAheadOfTheConversation(t *testing.T) {
	// The org's prompt, then the project's, then the client's own system
	// message.
	res := policy.Resolve(policy.Key{ID: "key_1", OrgID: "org_1", ProjectID: "project_1"},
		&policy.Limits{SystemPrompt: new("Answer in British English.")},
		&policy.Limits{SystemPrompt: new("Never suggest a new dependency.")}, nil)
	h := newHarness(t, jsonBackend(`{"usage":{"prompt_tokens":1,"completion_tokens":1}}`), nil, res)

	h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[`+
		`{"role":"system","content":"You are a poet."},{"role":"user","content":"hi"}]}`)

	var sent struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(<-h.upstreamBodies, &sent); err != nil {
		t.Fatal(err)
	}
	if len(sent.Messages) != 3 {
		t.Fatalf("the backend received %d messages, want 3: %+v", len(sent.Messages), sent.Messages)
	}
	if sent.Messages[0].Role != "system" {
		t.Errorf("first message role = %q, want system", sent.Messages[0].Role)
	}
	want := "Answer in British English.\n\nNever suggest a new dependency."
	if sent.Messages[0].Content != want {
		t.Errorf("first message = %q, want %q", sent.Messages[0].Content, want)
	}
	if sent.Messages[1].Content != "You are a poet." || sent.Messages[2].Content != "hi" {
		t.Errorf("the client's own conversation did not survive: %+v", sent.Messages[1:])
	}
}

func TestAKeyWithNoSystemPromptSendsTheBodyUntouched(t *testing.T) {
	h := newHarness(t, jsonBackend(`{"usage":{"prompt_tokens":1,"completion_tokens":1}}`), nil, nil)
	const conversation = `{"role":"user","content":"hi"}`
	h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[`+conversation+`]}`)

	got := string(<-h.upstreamBodies)
	if !strings.Contains(got, `"messages":[`+conversation+`]`) {
		t.Errorf("a request under no prompt guardrail was rewritten: %s", got)
	}
}

func TestASystemPromptIsNotAddedToEmbeddings(t *testing.T) {
	// An embedding has no messages array.
	res := policy.Resolve(policy.Key{ID: "key_1", OrgID: "org_1"},
		&policy.Limits{SystemPrompt: new("Answer in British English.")}, nil, nil)
	models := map[string]policy.Model{
		"keera-embed": {
			Alias: "keera-embed", Kind: policy.KindEmbedding,
			BackendModel: "served-embed", Enabled: true,
		},
	}
	h := newHarness(t, jsonBackend(`{"data":[],"usage":{"prompt_tokens":8}}`), models, res)

	resp := h.post(t, "/v1/embeddings", `{"model":"keera-embed","input":"hello"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	got := string(<-h.upstreamBodies)
	if strings.Contains(got, "messages") {
		t.Errorf("an embedding request grew a messages array: %s", got)
	}
}

func TestAChatBodyWithNoMessagesArrayIsRefusedWhenAPromptIsSet(t *testing.T) {
	// Forwarding this would skip the guardrail, so it is refused.
	res := policy.Resolve(policy.Key{ID: "key_1", OrgID: "org_1"},
		&policy.Limits{SystemPrompt: new("Answer in British English.")}, nil, nil)
	h := newHarness(t, jsonBackend(`{}`), nil, res)

	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":"hi"}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", resp.StatusCode)
	}
	select {
	case body := <-h.upstreamBodies:
		t.Errorf("the request reached the inference plane anyway: %s", body)
	default:
	}
	if ev := h.sink.last(t); ev.Status != http.StatusBadRequest {
		t.Errorf("a refused request must still be recorded, got %+v", ev)
	}
}

func TestAnOverLongAliasIsRefusedWithoutBeingRecordedOrQuoted(t *testing.T) {
	// 'model' is client text that ends up in a usage row and a refusal, so an
	// oversized alias is refused first.
	h := newHarness(t, jsonBackend(`{}`), nil, nil)
	alias := strings.Repeat("a", maxAliasBytes+1)

	resp := h.post(t, "/v1/chat/completions", `{"model":"`+alias+`","messages":[]}`)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d, want 404", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(body), alias) {
		t.Errorf("the answer quoted the whole alias back: %s", body)
	}
	if ev := h.sink.last(t); ev.Alias != "" {
		t.Errorf("recorded alias is %d bytes; an over-long one must not reach a "+
			"usage row: %q", len(ev.Alias), ev.Alias)
	}
}

func TestUnknownModelsShareOneMetricLabel(t *testing.T) {
	// A metric label lives as long as the process, so a label from 'model'
	// would let any key grow the registry without limit.
	h := newHarness(t, jsonBackend(`{}`), nil, nil)

	for _, alias := range []string{"nope-1", "nope-2", "nope-3"} {
		if resp := h.post(t, "/v1/chat/completions",
			`{"model":"`+alias+`","messages":[]}`); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s: status = %d, want 404", alias, resp.StatusCode)
		}
	}
	// The alias is still on the usage row.
	if ev := h.sink.last(t); ev.Alias != "nope-3" {
		t.Errorf("recorded alias = %q, want nope-3", ev.Alias)
	}

	var out strings.Builder
	h.metrics.Write(&out)
	exposition := out.String()
	for _, alias := range []string{"nope-1", "nope-2", "nope-3"} {
		if strings.Contains(exposition, alias) {
			t.Errorf("%q became a metric label; the exposition grows with every "+
				"string a client invents", alias)
		}
	}
	if got := strings.Count(exposition, `keera_requests_total{model="unknown"`); got != 1 {
		t.Errorf("three unknown models produced %d series, want 1", got)
	}
}

func TestAKnownModelKeepsItsMetricLabelWhenRefused(t *testing.T) {
	// A model that exists keeps its name as label; the catalogue limits them.
	restricted := policy.Resolve(policy.Key{ID: "key_1", OrgID: "org_1"},
		&policy.Limits{AllowedModels: []string{"keera-code"}}, nil, nil)
	models := map[string]policy.Model{
		"keera-code":    {Alias: "keera-code", Kind: policy.KindChat, BackendModel: "a", Enabled: true},
		"keera-premium": {Alias: "keera-premium", Kind: policy.KindChat, BackendModel: "b", Enabled: true},
	}
	h := newHarness(t, jsonBackend(`{}`), models, restricted)

	if resp := h.post(t, "/v1/chat/completions",
		`{"model":"keera-premium","messages":[]}`); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
	var out strings.Builder
	h.metrics.Write(&out)
	if !strings.Contains(out.String(), `keera_requests_total{model="keera-premium"`) {
		t.Errorf("a refusal for a model the catalogue holds lost its label:\n%s", out.String())
	}
}

func TestAFailedCallRecordsWhatTheBackendSaid(t *testing.T) {
	// "400" alone can mean many things, so the row keeps the message.
	backend := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"message":"CUDA out of memory"}}`)
	}
	h := newHarness(t, backend, nil, nil)
	h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)

	ev := h.sink.last(t)
	if ev.Status != http.StatusInternalServerError {
		t.Fatalf("recorded status = %d, want 500", ev.Status)
	}
	if ev.Error != "CUDA out of memory" {
		t.Errorf("the backend's own wording was lost: %q", ev.Error)
	}
	if ev.Alias != "keera-code" || ev.KeyID != "key_1" {
		t.Errorf("a failure that names neither the model nor the key cannot be "+
			"acted on: %+v", ev)
	}
}

func TestAnAnswerOverTheSizeLimitIsAFailureNotACut(t *testing.T) {
	// Cut JSON under a 200 breaks the client and loses the usage record, so
	// an answer too large is a 502 the row explains.
	big := `{"choices":[{"message":{"content":"` + strings.Repeat("x", 200) + `"}}],` +
		`"usage":{"prompt_tokens":1,"completion_tokens":1}}`
	for _, tc := range []struct{ name, provider, path, body string }{
		{
			"translated", "", "/v1/chat/completions",
			`{"model":"keera-frontier","messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			"native", "anthropic", "/v1/messages",
			`{"model":"keera-frontier","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := providerHarness(t, tc.provider, "served-name", jsonBackend(big), nil)
			h.srv.opts.MaxResponseBytes = 100

			resp := h.post(t, tc.path, tc.body)
			if resp.StatusCode != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502", resp.StatusCode)
			}
			raw, _ := io.ReadAll(resp.Body)
			if strings.Contains(string(raw), "xxx") {
				t.Errorf("part of the answer was passed on: %s", raw)
			}
			ev := h.sink.last(t)
			if ev.Status != http.StatusBadGateway ||
				!strings.Contains(ev.Error, "larger than the limit of 100 bytes") {
				t.Errorf("recorded %d %q, want 502 and the reason", ev.Status, ev.Error)
			}
		})
	}
}

func TestAnAnswerExactlyAtTheSizeLimitIsServed(t *testing.T) {
	answer := `{"choices":[{"message":{"content":"hi"}}],` +
		`"usage":{"prompt_tokens":1,"completion_tokens":1}}`
	h := newHarnessWith(t, jsonBackend(answer), nil, nil,
		Options{MaxResponseBytes: int64(len(answer))})

	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if ev := h.sink.last(t); ev.OutputTokens != 1 {
		t.Errorf("output tokens = %d, want the usage record read", ev.OutputTokens)
	}
}

func TestAnUnreachableBackendRecordsWhichOneAndWhy(t *testing.T) {
	// The client is told little about the network; the row keeps the detail.
	models := map[string]policy.Model{
		"keera-code": {
			Alias: "keera-code", Kind: policy.KindChat, BackendModel: "served",
			Backends: []string{"http://127.0.0.1:1/v1"}, Enabled: true,
		},
	}
	h := newHarness(t, jsonBackend(`{}`), models, nil)
	h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)

	ev := h.sink.last(t)
	if ev.Status != http.StatusBadGateway {
		t.Fatalf("recorded status = %d, want 502", ev.Status)
	}
	if !strings.Contains(ev.Error, "127.0.0.1:1") {
		t.Errorf("the recorded failure does not name the endpoint that could not be "+
			"reached: %q", ev.Error)
	}
}

func TestARefusalRecordsTheSentenceWithoutThePanelAddress(t *testing.T) {
	// The row stores the refusal without the client's "where to look" link.
	h := newHarnessWith(t, jsonBackend(`{}`), nil, budgeted(),
		Options{PanelURL: "https://keera.example.ch"})
	h.budgets.err = &policy.ErrBudgetExceeded{
		Scope:  policy.Scope{Type: policy.ScopeProject, ID: "project_1", Period: policy.PeriodMonth},
		Spent:  2_000_000,
		Budget: 1_000_000,
	}

	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
	if resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402", resp.StatusCode)
	}
	var envelope struct {
		Error struct{ Message string } `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(envelope.Error.Message, "https://keera.example.ch/access") {
		t.Errorf("the client was not told where to look: %s", envelope.Error.Message)
	}

	ev := h.sink.last(t)
	if ev.Error == "" || !strings.Contains(ev.Error, "your project") {
		t.Errorf("the recorded refusal does not say what stopped the request: %q", ev.Error)
	}
	if strings.Contains(ev.Error, "keera.example.ch") {
		t.Errorf("the panel address was stored on the usage row: %q", ev.Error)
	}
}

func TestASuccessfulCallRecordsNoError(t *testing.T) {
	h := newHarness(t, jsonBackend(`{"usage":{"prompt_tokens":2,"completion_tokens":2}}`),
		nil, nil)
	h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
	if ev := h.sink.last(t); ev.Error != "" {
		t.Errorf("a served request carries a failure message: %q", ev.Error)
	}
}

func TestATranslationFailureIsNotRecordedAsTheBackendsWords(t *testing.T) {
	// The Messages shape turns an unreadable 200 into a 502. The row says the
	// gateway failed and does not quote the body, which is a completion.
	backend := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"not":"a completion","secret":"the customer's prompt"}`)
	}
	h := newHarness(t, backend, nil, nil)
	resp := h.post(t, "/v1/messages",
		`{"model":"keera-code","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}

	ev := h.sink.last(t)
	if !strings.Contains(ev.Error, "could not translate") {
		t.Errorf("the recorded failure does not say whose it is: %q", ev.Error)
	}
	if strings.Contains(ev.Error, "the customer's prompt") {
		t.Errorf("the response body was stored as though it were an error: %q", ev.Error)
	}
}

// keera_request_duration is mostly model time, so overhead is its own metric.
func TestOverheadIsRecordedForAServedRequest(t *testing.T) {
	h := newHarness(t, jsonBackend(`{"id":"1","choices":[{"message":{"content":"hi"}}],`+
		`"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`), nil, nil)

	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	var out strings.Builder
	h.metrics.Write(&out)
	if !strings.Contains(out.String(),
		`keera_gateway_overhead_seconds_count{model="keera-code",org="org_1"} 1`) {
		t.Errorf("the served request added no overhead observation:\n%s", out.String())
	}
}

// Refusals are left out of the overhead metric: a quick "no" would hide a
// slow gateway. Their latency is on the usage row.
func TestOverheadIsNotRecordedForARefusal(t *testing.T) {
	h := newHarness(t, jsonBackend(`{}`), nil, nil)

	resp := h.post(t, "/v1/chat/completions", `{"model":"no-such-model","messages":[]}`)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}

	var out strings.Builder
	h.metrics.Write(&out)
	if strings.Contains(out.String(), "keera_gateway_overhead_seconds_count") {
		t.Errorf("a refusal was counted as gateway overhead:\n%s", out.String())
	}
}

// Providers charge cache reads and writes at their own rates, so the row
// keeps both counts. Prices are tested in policy.
func TestChatCompletionRecordsCacheReadsAndWrites(t *testing.T) {
	models := map[string]policy.Model{
		"keera-code": {
			Alias: "keera-code", Kind: policy.KindChat, BackendModel: "served-name",
			// 1.00 in, 0.10 read from the cache, 1.25 written to it, 4.00 out.
			InputMicrosPerMTok:       1_000_000,
			CachedInputMicrosPerMTok: 100_000,
			CacheWriteMicrosPerMTok:  1_250_000,
			OutputMicrosPerMTok:      4_000_000,
			MaxContext:               65536, Enabled: true,
		},
	}
	h := newHarness(t, jsonBackend(`{"id":"1","choices":[{"message":{"content":"hi"}}],`+
		`"usage":{"prompt_tokens":1000,"completion_tokens":500,"total_tokens":1500,`+
		`"prompt_tokens_details":{"cached_tokens":600,"cache_write_tokens":300}}}`), models, nil)

	if resp := h.post(t, "/v1/chat/completions",
		`{"model":"keera-code","messages":[]}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	ev := h.sink.last(t)
	// The prompt count is the whole prompt; cached and written are parts of it.
	if ev.InputTokens != 1000 || ev.CachedInputTokens != 600 || ev.CacheWriteTokens != 300 ||
		ev.OutputTokens != 500 {
		t.Errorf("tokens = %d in (%d read, %d written) / %d out, want 1000 (600, 300) / 500",
			ev.InputTokens, ev.CachedInputTokens, ev.CacheWriteTokens, ev.OutputTokens)
	}
	// 100 in at 1.00/M, 600 read at 0.10/M, 300 written at 1.25/M, 500 out
	// at 4.00/M.
	if want := int64(100 + 60 + 375 + 2000); ev.CostMicros != want {
		t.Errorf("cost = %d, want %d", ev.CostMicros, want)
	}
	if h.budgets.total() != ev.CostMicros {
		t.Errorf("charged %d against budgets, want %d", h.budgets.total(), ev.CostMicros)
	}
}

func TestAChatAnswerNamesTheAliasNotTheBackendModel(t *testing.T) {
	// The client sees the alias, never the backend's name for the model.
	t.Run("buffered", func(t *testing.T) {
		h := newHarness(t, jsonBackend(`{"id":"1","model":"served-name",`+
			`"choices":[{"message":{"content":"the \"model\":\"served-name\" field"}}]}`), nil, nil)
		resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
		raw, _ := io.ReadAll(resp.Body)
		if !strings.Contains(string(raw), `"model":"keera-code"`) {
			t.Errorf("the answer does not name the alias: %s", raw)
		}
		if !strings.Contains(string(raw), `the \"model\":\"served-name\" field`) {
			t.Errorf("the content was changed: %s", raw)
		}
	})
	t.Run("streamed", func(t *testing.T) {
		h := newHarness(t, sseBackend(
			`{"id":"1","model":"served-name","choices":[{"delta":{"content":"x"}}]}`,
			`{"id":"1","model":"served-name","choices":[{"delta":{"content":"y"}}]}`,
		), nil, nil)
		resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[],"stream":true}`)
		raw, _ := io.ReadAll(resp.Body)
		if strings.Contains(string(raw), "served-name") {
			t.Errorf("the stream names the backend model: %s", raw)
		}
		if strings.Count(string(raw), `"model":"keera-code"`) != 2 {
			t.Errorf("not every chunk names the alias: %s", raw)
		}
	})
}

func TestAMissingModelIsRefusedAlikeOnEveryAPI(t *testing.T) {
	// A client gets the same refusal whichever API it speaks.
	h := newHarness(t, jsonBackend(`{}`), nil, nil)
	for path, body := range map[string]string{
		"/v1/chat/completions": `{"messages":[{"role":"user","content":"hi"}]}`,
		"/v1/messages":         `{"max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`,
		"/v1/responses":        `{"input":"hi"}`,
	} {
		resp := h.post(t, path, body)
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), "'model' field is required") {
			t.Errorf("%s: status = %d: %s", path, resp.StatusCode, raw)
		}
	}
}

// roundTripFunc lets a test see the request the gateway hands its transport.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestUpstreamRequestsCanBeResentOnAStaleConnection(t *testing.T) {
	// Go retries on a keep-alive connection the backend just closed only if
	// it can reread the body. Without GetBody that is a needless 502.
	h := newHarness(t, jsonBackend(`{"id":"1","choices":[{"message":{"content":"hi"}}],`+
		`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`), nil, nil)
	next := h.srv.client.Transport
	resendable := make(chan bool, 1)
	h.srv.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resendable <- r.GetBody != nil
		return next.RoundTrip(r)
	})

	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-code","messages":[]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !<-resendable {
		t.Error("the upstream request has no GetBody, so Go cannot resend it")
	}
}
