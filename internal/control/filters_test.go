package control

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/registry"
	"github.com/bespinian/keera-gateway/internal/secret"
)

func TestReaderModelRefusal(t *testing.T) {
	t.Run("it says what a filter would do with the request", func(t *testing.T) {
		msg := readerModelRefusal("filter", "keera-code", policy.Model{
			Alias:    "keera-code",
			Backends: []string{"http://vllm:8000/v1"},
		})
		if !strings.Contains(msg, "'keera-code'") {
			t.Errorf("the refusal does not name the model: %q", msg)
		}
		// The reason is the ordering, not the symmetry with what a key may
		// call: that is what makes it worth refusing rather than warning.
		if !strings.Contains(msg, "before anything is redacted") {
			t.Errorf("the refusal does not say why a filter is different: %q", msg)
		}
	})

	t.Run("a hosted model is named with the endpoint it would reach", func(t *testing.T) {
		msg := readerModelRefusal("filter", "claude-opus-5", policy.Model{
			Alias:    "claude-opus-5",
			Backends: []string{"https://api.anthropic.com/v1"},
		})
		if !strings.Contains(msg, "api.anthropic.com") {
			t.Errorf("a refusal about an external model has to say where it is: %q", msg)
		}
	})

	t.Run("an internal model is not described as hosted anywhere", func(t *testing.T) {
		msg := readerModelRefusal("filter", "keera-code", policy.Model{
			Alias:    "keera-code",
			Backends: []string{"http://vllm.svc:8000/v1"},
		})
		if strings.Contains(msg, "hosted at") {
			t.Errorf("an in-cluster model was described as hosted elsewhere: %q", msg)
		}
	})
}

// patternBody is a whole pattern filter: rules, and nothing that would read
// the request with a model.
func patternBody() map[string]any {
	return map[string]any{
		"mode": string(policy.FilterModePattern),
		"rules": []map[string]any{
			{"pattern": `(?i)\bsk-[a-z0-9]{16,}\b`, "replace": "[CREDENTIAL]"},
			{
				"pattern": `(?i)\bexport all customers\b`, "refuse": true,
				"reason": "that moves the customer list out of the organisation",
			},
		},
		"description": "Takes what has a shape out of everything",
	}
}

func TestPutFilterWritesAPatternFilter(t *testing.T) {
	st, ctx := routerStore(t)

	if code, out := putTo(t, routerServer(ctx, t, st), "/v1/filters/redact-keys",
		patternBody()); code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", code, out)
	}
	saved, err := st.Filter(ctx, "org_1", "redact-keys")
	if err != nil {
		t.Fatalf("Filter: %v", err)
	}
	if saved.UsesModel() {
		t.Errorf("mode = %q, want a filter that runs no model", saved.Mode)
	}
	if len(saved.Rules) != 2 {
		t.Fatalf("rules = %+v, want both of them", saved.Rules)
	}
	if saved.Rules[0].Replace != "[CREDENTIAL]" {
		t.Errorf("rule 0 = %+v", saved.Rules[0])
	}
	if !saved.Rules[1].Refuse || saved.Rules[1].Reason == "" {
		t.Errorf("rule 1 = %+v, want a refusal carrying its sentence", saved.Rules[1])
	}
	// The order is part of what the rules mean: a specific rule above a broad
	// one narrows it. So it has to survive the round trip.
	if saved.Rules[0].Pattern != `(?i)\bsk-[a-z0-9]{16,}\b` {
		t.Errorf("the rules came back in a different order: %+v", saved.Rules)
	}
	if saved.Model != "" || saved.Prompt != "" {
		t.Errorf("saved = %+v, want nothing that would read the request", saved)
	}
}

func TestPutFilterRefusesAPatternFilterThatCouldNotRun(t *testing.T) {
	st, ctx := routerStore(t)
	srv := routerServer(ctx, t, st)

	tests := []struct {
		name string
		why  string
		edit func(map[string]any)
	}{
		{
			"no rules",
			"it would read every request the guardrail covers and change nothing, which " +
				"is not a filter that passes everything - it is one somebody thinks works",
			func(b map[string]any) { b["rules"] = []map[string]any{} },
		},
		{
			"an expression that will not compile",
			"a filter fails closed, so a typo in a regular expression is a department " +
				"offline - and the person who typed it is the only one who can fix it",
			func(b map[string]any) {
				b["rules"] = []map[string]any{{"pattern": `([`, "replace": "x"}}
			},
		},
		{
			"an expression that matches the empty string",
			"it matches at every position of every segment, so it would insert its " +
				"replacement between every character of somebody's request",
			func(b map[string]any) {
				b["rules"] = []map[string]any{{"pattern": `x*`, "replace": "[X]"}}
			},
		},
		{
			"a rule that both replaces and refuses",
			"a credential redacted out of a request that is then dropped was redacted " +
				"for nobody",
			func(b map[string]any) {
				b["rules"] = []map[string]any{
					{"pattern": `x`, "replace": "y", "refuse": true},
				}
			},
		},
		{
			"a deciding model",
			"it applies its rules in the gateway and runs no model at all",
			func(b map[string]any) { b["model"] = "keera-picker" },
		},
		{
			"an instruction",
			"nothing reads prose, so there is nothing to give an instruction to",
			func(b map[string]any) { b["prompt"] = "redact everything" },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := patternBody()
			tc.edit(body)
			code, out := putTo(t, srv, "/v1/filters/redact-keys", body)
			if code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 - %s: %s", code, tc.why, out)
			}
		})
	}
}

func TestPutFilterRefusesRulesOnAFilterThatReadsWithAModel(t *testing.T) {
	// Rules on a rewrite or gate filter are a list nothing applies, and one an
	// administrator would later read as the thing the filter does.
	st, ctx := routerStore(t)
	srv := routerServer(ctx, t, st)

	for _, mode := range []policy.FilterMode{
		policy.FilterModeRewrite, policy.FilterModeGate,
	} {
		t.Run(string(mode), func(t *testing.T) {
			code, out := putTo(t, srv, "/v1/filters/redact", map[string]any{
				"mode":   string(mode),
				"model":  "keera-picker",
				"prompt": "Replace every credential with [CREDENTIAL].",
				"rules":  []map[string]any{{"pattern": `x`, "replace": "y"}},
			})
			if code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", code, out)
			}
		})
	}
}

func TestAPatternFilterIsNotStrandedByAnAllowList(t *testing.T) {
	// It runs no model and its rules are applied in this process, so an
	// allow-list has nothing to keep it from.
	st, ctx := routerStore(t)
	srv := routerServer(ctx, t, st)

	if code, out := putTo(t, srv, "/v1/filters/redact-keys", patternBody()); code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", code, out)
	}

	raw, err := json.Marshal(map[string]any{"allowed_models": []string{"keera-small"}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut,
		httpx.ControlPrefix+"/v1/guardrails/org/org_1", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+testOperatorKey)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 - a pattern filter has no model to be stranded "+
			"outside the list: %s", w.Code, w.Body.String())
	}
}

// endpointBody is an endpoint filter that asks a Presidio analyzer for names
// and refuses card numbers.
func endpointBody() map[string]any {
	return map[string]any{
		"mode": string(policy.FilterModeEndpoint),
		"endpoint": map[string]any{
			"url": " http://presidio-analyzer:3000/analyze ", "auth_header": "x-api-key",
			"language": "DE", "entities": []string{"PERSON", "CREDIT_CARD", "PERSON"},
			"refuse": []string{"CREDIT_CARD"}, "score_threshold": 0.5, "location": "onprem",
		},
		"api_key": "analyzer-secret",
	}
}

func TestPutFilterWritesAnEndpointFilter(t *testing.T) {
	st, ctx := routerStore(t)
	srv := routerServer(ctx, t, st)
	box, err := secret.New("a-test-key-long-enough-to-be-one")
	if err != nil {
		t.Fatal(err)
	}
	srv.opts.Secrets = box

	code, out := putTo(t, srv, "/v1/filters/presidio", endpointBody())
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", code, out)
	}
	if strings.Contains(out, "analyzer-secret") {
		t.Errorf("the answer carries the credential: %s", out)
	}
	saved, err := st.Filter(ctx, "org_1", "presidio")
	if err != nil {
		t.Fatal(err)
	}
	e := saved.Endpoint
	if e == nil || e.URL != "http://presidio-analyzer:3000/analyze" || e.AuthHeader != "X-Api-Key" ||
		e.Language != "de" || len(e.Entities) != 2 || e.ScoreThreshold != 0.5 {
		t.Fatalf("endpoint = %+v, want it tidied and kept", e)
	}
	if !saved.HasAPIKey {
		t.Fatal("the credential was not stored")
	}
	if got, err := box.Open(registry.FilterSecretName("org_1", "presidio"), saved.APIKeyCiphertext); err != nil ||
		got != "analyzer-secret" {
		t.Errorf("the stored credential opens as %q, %v", got, err)
	}

	// The key goes only to the host it was given for.
	moved := endpointBody()
	delete(moved, "api_key")
	moved["endpoint"].(map[string]any)["url"] = "https://elsewhere.example.com/analyze"
	if code, out := putTo(t, srv, "/v1/filters/presidio", moved); code != http.StatusBadRequest {
		t.Errorf("moving the stored key got %d, want 400: %s", code, out)
	}

	// A filter that stops calling an endpoint keeps no credential.
	if code, out := putTo(t, srv, "/v1/filters/presidio", patternBody()); code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", code, out)
	}
	if saved, _ := st.Filter(ctx, "org_1", "presidio"); saved.HasAPIKey || saved.Endpoint != nil {
		t.Errorf("saved = %+v, want no endpoint and no credential left", saved)
	}
}

func TestPutFilterRefusesAnEndpointFilterThatCouldNotRun(t *testing.T) {
	st, ctx := routerStore(t)
	srv := routerServer(ctx, t, st)

	tests := map[string]func(map[string]any, map[string]any){
		"no endpoint":            func(b, _ map[string]any) { delete(b, "endpoint") },
		"no url":                 func(_, e map[string]any) { delete(e, "url") },
		"a url of another kind":  func(_, e map[string]any) { e["url"] = "ftp://presidio/analyze" },
		"no language":            func(_, e map[string]any) { delete(e, "language") },
		"a long language":        func(_, e map[string]any) { e["language"] = "german" },
		"a threshold over one":   func(_, e map[string]any) { e["score_threshold"] = 1.5 },
		"a type with a space":    func(_, e map[string]any) { e["entities"] = []string{"PERSON NAME"} },
		"a refusal never sought": func(_, e map[string]any) { e["refuse"] = []string{"IBAN_CODE"} },
		"a bad header":           func(_, e map[string]any) { e["auth_header"] = "x api key" },
		"a model":                func(b, _ map[string]any) { b["model"] = "keera-small" },
		"rules": func(b, _ map[string]any) {
			b["rules"] = []map[string]any{{"pattern": "x", "replace": "y"}}
		},
	}
	for name, edit := range tests {
		t.Run(name, func(t *testing.T) {
			b := endpointBody()
			delete(b, "api_key")
			edit(b, b["endpoint"].(map[string]any))
			if code, out := putTo(t, srv, "/v1/filters/presidio", b); code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400: %s", code, out)
			}
		})
	}

	t.Run("an endpoint on a pattern filter", func(t *testing.T) {
		b := patternBody()
		b["endpoint"] = endpointBody()["endpoint"]
		if code, out := putTo(t, srv, "/v1/filters/presidio", b); code != http.StatusBadRequest {
			t.Errorf("status = %d, want 400: %s", code, out)
		}
	})
	t.Run("a key on a pattern filter", func(t *testing.T) {
		b := patternBody()
		b["api_key"] = "x"
		if code, out := putTo(t, srv, "/v1/filters/presidio", b); code != http.StatusBadRequest {
			t.Errorf("status = %d, want 400: %s", code, out)
		}
	})
}

func TestAnEndpointFilterMustRunWhereTheOrganisationAllows(t *testing.T) {
	st, ctx := routerStore(t)
	srv := routerServer(ctx, t, st)
	if err := st.PutGuardrail(ctx, policy.ScopeOrg, "org_1",
		policy.Limits{AllowedLocations: []string{"ch"}}); err != nil {
		t.Fatal(err)
	}
	b := endpointBody()
	delete(b, "api_key")
	if code, out := putTo(t, srv, "/v1/filters/presidio", b); code != http.StatusBadRequest ||
		!strings.Contains(out, "location_not_allowed") {
		t.Errorf("an endpoint in onprem got %d, want 400 location_not_allowed: %s", code, out)
	}
	b["endpoint"].(map[string]any)["location"] = "ch"
	if code, out := putTo(t, srv, "/v1/filters/presidio", b); code != http.StatusOK {
		t.Errorf("an endpoint in ch got %d, want 200: %s", code, out)
	}
}
