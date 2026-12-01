package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/bespinian/keera-gateway/internal/policy"
)

const throttleBody = `{"model":"keera-code","messages":[]}`

// throttledOrg has a spent monthly budget on the organisation that throttles.
func throttledOrg(t *testing.T, throttle policy.Throttle, backend http.HandlerFunc) *harness {
	t.Helper()
	res := policy.Resolve(policy.Key{ID: "key_1", OrgID: "org_1"},
		&policy.Limits{Budgets: []policy.Budget{{BudgetMicros: 1_000_000, Throttle: &throttle}}},
		nil, nil)
	h := newHarness(t, backend, nil, res)
	h.budgets.spentType = policy.ScopeOrg
	return h
}

func errorCode(t *testing.T, resp *http.Response) string {
	t.Helper()
	var envelope struct {
		Error struct{ Code string } `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	return envelope.Error.Code
}

func TestASpentBudgetWithAThrottleSlowsRequestsDown(t *testing.T) {
	h := throttledOrg(t, policy.Throttle{Requests: 1},
		jsonBackend(`{"usage":{"prompt_tokens":1,"completion_tokens":1}}`))

	if resp := h.post(t, "/v1/chat/completions", throttleBody); resp.StatusCode != http.StatusOK {
		t.Fatalf("the first request should go through the throttle, got %d", resp.StatusCode)
	}
	if ev := h.sink.last(t); !strings.Contains(ev.Note, "budget is spent") {
		t.Errorf("note = %q, want it to say why spend went past the budget", ev.Note)
	}

	resp := h.post(t, "/v1/chat/completions", throttleBody)
	// 429, not 402: waiting lets the next request through.
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", resp.StatusCode)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Error("a throttled request needs a Retry-After")
	}
	if code := errorCode(t, resp); code != "budget_throttled" {
		t.Errorf("code = %q, want budget_throttled", code)
	}
}

func TestAThrottleCountsTheTokensItLetThrough(t *testing.T) {
	h := throttledOrg(t, policy.Throttle{Tokens: 10},
		jsonBackend(`{"usage":{"prompt_tokens":20,"completion_tokens":5}}`))

	if resp := h.post(t, "/v1/chat/completions", throttleBody); resp.StatusCode != http.StatusOK {
		t.Fatalf("the first request should go through the throttle, got %d", resp.StatusCode)
	}
	resp := h.post(t, "/v1/chat/completions", throttleBody)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429 once the tokens are used", resp.StatusCode)
	}
	if code := errorCode(t, resp); code != "budget_token_throttled" {
		t.Errorf("code = %q, want budget_token_throttled", code)
	}
}

func TestASpentBudgetWithoutAThrottleStillRefuses(t *testing.T) {
	// The org throttles, but the key's spent budget does not: it must hold.
	h := throttledOrg(t, policy.Throttle{Requests: 100}, jsonBackend(`{}`))
	h.budgets.err = &policy.ErrBudgetExceeded{
		Scope:  policy.Scope{Type: policy.ScopeKey, ID: "key_1", Period: policy.PeriodMonth},
		Spent:  2_000_000,
		Budget: 1_000_000,
	}
	resp := h.post(t, "/v1/chat/completions", throttleBody)
	if resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402", resp.StatusCode)
	}
	if code := errorCode(t, resp); code != "budget_exceeded" {
		t.Errorf("code = %q, want budget_exceeded", code)
	}
}
