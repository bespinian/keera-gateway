package control

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/registry"
)

func TestAccessSaysTheOperatorKeyIsNobody(t *testing.T) {
	// The operator key is not a person, so it has no keys or budget. An empty
	// screen would read as a deployment with nothing in it.
	s := New(nil, nil, nil, nil, Options{
		OperatorKey: testOperatorKey,
	}, slog.New(slog.DiscardHandler))

	r := httptest.NewRequest(http.MethodGet, httpx.ControlPrefix+"/v1/access", nil)
	r.Header.Set("Authorization", "Bearer "+testOperatorKey)
	w := httptest.NewRecorder()
	s.authenticated(s.access).ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var got struct {
		Anonymous bool              `json:"anonymous"`
		Keys      []json.RawMessage `json:"keys"`
	}
	if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if !got.Anonymous {
		t.Error("the operator key is not a person and the screen has to say so")
	}
	if got.Keys == nil {
		t.Error("keys must be an empty list rather than null, which renders as a broken screen")
	}
}

func TestAllowedModelsIsWhatTheKeyCanActuallyCall(t *testing.T) {
	models := []policy.Model{
		{Alias: "keera-code", Enabled: true, Location: "ch"},
		{Alias: "keera-frontier", Enabled: true, Location: "usa"},
		{Alias: "keera-retired", Location: "ch"}, // disabled
		// Decision models serve only routers and gates; the gateway refuses
		// them by name.
		{Alias: "keera-decide", Enabled: true, Kind: policy.KindDecision, Location: "ch"},
	}
	tests := []struct {
		name  string
		limit *policy.Limits
		want  []string
	}{
		{
			// A nil allow-list means every enabled alias. The screen names
			// them rather than saying "no restriction".
			name:  "no restriction resolves to the catalogue",
			limit: nil,
			want:  []string{"keera-code", "keera-frontier"},
		},
		{
			name:  "an allow-list narrows it",
			limit: &policy.Limits{AllowedModels: []string{"keera-code", "keera-retired"}},
			want:  []string{"keera-code"},
		},
		{
			name:  "an empty allow-list allows nothing",
			limit: &policy.Limits{AllowedModels: []string{}},
			want:  []string{},
		},
		{
			name:  "a location narrows it",
			limit: &policy.Limits{AllowedLocations: []string{"ch"}},
			want:  []string{"keera-code"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := policy.Resolve(policy.Key{ID: "key_1", OrgID: "org_1"}, tc.limit, nil, nil)
			if got := allowedModels(res, models, nil); !slices.Equal(got, tc.want) {
				t.Errorf("allowedModels = %v, want %v", got, tc.want)
			}
		})
	}
}

// A developer is shown each level's own wording, not the joined text the
// gateway sends, so they can tell whom to ask about changing it.
func TestScopeStatesNameEachLevelsOwnPrompt(t *testing.T) {
	s := newServer()

	const (
		fromOrg = "Answer in British English."
		fromKey = "Prefer the standard library."
	)
	// The project sets none: that must read as nothing, not as the level above
	// repeated.
	res := policy.Resolve(
		policy.Key{ID: "key_1", OrgID: "org_1", ProjectID: "project_1"},
		&policy.Limits{SystemPrompt: new(fromOrg)},
		&policy.Limits{},
		&policy.Limits{SystemPrompt: new(fromKey)},
	)
	got := s.scopeStates(res, "Example Bank",
		map[string]string{"project_1": "Payments Platform"}, "a developer's laptop",
		time.Now(), map[policy.ScopeType]scopeSays{
			policy.ScopeOrg: {prompt: fromOrg, filters: []string{"redact-secrets"}},
			policy.ScopeKey: {prompt: fromKey},
		})

	want := []struct {
		scope  policy.ScopeType
		name   string
		prompt string
	}{
		{policy.ScopeOrg, "Example Bank", fromOrg},
		{policy.ScopeProject, "Payments Platform", ""},
		{policy.ScopeKey, "a developer's laptop", fromKey},
	}
	if len(got) != len(want) {
		t.Fatalf("%d scopes, want %d - outermost first", len(got), len(want))
	}
	for i, w := range want {
		if got[i].Type != w.scope {
			t.Errorf("scope %d is %q, want %q: they are sent in this order",
				i, got[i].Type, w.scope)
		}
		if got[i].Name != w.name {
			t.Errorf("scope %d name = %q, want %q", i, got[i].Name, w.name)
		}
		if got[i].SystemPrompt != w.prompt {
			t.Errorf("scope %d prompt = %q, want %q", i, got[i].SystemPrompt, w.prompt)
		}
	}
	// Filters are reported against the level that applied them, so a developer
	// reading this screen can see who put their prompt through what.
	if len(got[0].Filters) != 1 || got[0].Filters[0] != "redact-secrets" {
		t.Errorf("the organisation's filters = %q, want them named", got[0].Filters)
	}
	if len(got[1].Filters) != 0 {
		t.Errorf("the project's filters = %q; a level that applies none must not "+
			"inherit the display of one above it", got[1].Filters)
	}
}

func TestSaysOf(t *testing.T) {
	// A scope with no guardrail row at all, and one whose prompt was cleared, are
	// both levels that say nothing.
	if got := saysOf(nil); got.prompt != "" || got.filters != nil {
		t.Errorf("saysOf(nil) = %+v, want nothing", got)
	}
	if got := saysOf(&policy.Limits{}); got.prompt != "" || got.filters != nil {
		t.Errorf("saysOf(unset) = %+v, want nothing", got)
	}
	got := saysOf(&policy.Limits{
		SystemPrompt: new("Be brief."), Filters: []string{"redact-secrets"},
	})
	if got.prompt != "Be brief." {
		t.Errorf("prompt = %q, want the wording", got.prompt)
	}
	if len(got.filters) != 1 || got.filters[0] != "redact-secrets" {
		t.Errorf("filters = %q, want the filter named", got.filters)
	}
}

// A level with a budget per day and one per month is one row with both, not
// two rows that read as two levels.
func TestScopeStatesKeepALevelsLimitsTogether(t *testing.T) {
	st, ctx := routerStore(t)
	reg, err := registry.New(ctx, st, registry.Options{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("registry.New: %v", err)
	}
	s := New(st, reg, nil, nil, Options{}, slog.New(slog.DiscardHandler))

	res := policy.Resolve(
		policy.Key{ID: "key_1", OrgID: "org_1"},
		&policy.Limits{
			RateLimits: []policy.RateLimit{
				{Requests: 60, Period: policy.PeriodMinute},
				{Requests: 1000, Tokens: 5_000_000, Period: policy.PeriodDay},
			},
			Budgets: []policy.Budget{
				{BudgetMicros: 500_000_000, Period: policy.PeriodMonth},
				{BudgetMicros: 30_000_000, Period: policy.PeriodDay},
			},
		},
		nil, nil,
	)
	got := s.scopeStates(res, "Example Bank", nil, "a laptop", time.Now(), nil)
	if len(got) != 2 || got[0].Type != policy.ScopeOrg || got[1].Type != policy.ScopeKey {
		t.Fatalf("scopes = %+v, want the organisation and the key", got)
	}
	org := got[0]
	wantRates := []AccessRate{
		{Requests: 60, Period: policy.PeriodMinute},
		{Requests: 1000, Tokens: 5_000_000, Period: policy.PeriodDay},
	}
	if !slices.Equal(org.Rates, wantRates) {
		t.Errorf("rates = %+v, want %+v", org.Rates, wantRates)
	}
	if len(org.Budgets) != 2 || org.Budgets[0].Period != policy.PeriodMonth ||
		org.Budgets[1].Period != policy.PeriodDay || org.Budgets[1].BudgetMicros != 30_000_000 {
		t.Errorf("budgets = %+v, want the month's and the day's", org.Budgets)
	}
	if len(got[1].Rates) != 0 || len(got[1].Budgets) != 0 {
		t.Errorf("key = %+v, want no limits of its own", got[1])
	}
}
