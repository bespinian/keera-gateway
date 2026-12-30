package gateway

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// metricsText is the harness's metrics as Prometheus scrapes them.
func metricsText(h *harness) string {
	var buf bytes.Buffer
	h.metrics.Write(&buf)
	return buf.String()
}

func TestACallOnTheDeploymentsKeyIsCountedOnBothSides(t *testing.T) {
	h := filterHarness(t, redactor, nil)
	onPlatformKey(h, "keera-code")

	h.post(t, "/v1/chat/completions",
		`{"model":"keera-code","messages":[{"role":"user","content":"hunter2"}]}`)

	got := metricsText(h)
	for _, want := range []string{
		// Where it left the gateway.
		`keera_provider_key_calls_total{provider="anthropic",outcome="answered"} 1`,
		// What was billed for it: 10 in and 5 out.
		`keera_billed_calls_total{provider="anthropic"} 1`,
		`keera_billed_tokens_total{provider="anthropic",type="input"} 10`,
		`keera_billed_tokens_total{provider="anthropic",type="output"} 5`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
	if !strings.Contains(got, `keera_provider_key_bytes_total{provider="anthropic",direction="sent"}`) ||
		strings.Contains(got, `keera_provider_key_bytes_total{provider="anthropic",direction="received"} 0`) {
		t.Errorf("the call's bytes are not counted:\n%s", got)
	}
}

func TestACallOnTheOrganisationsOwnKeyIsNotCounted(t *testing.T) {
	// The filter's model is the organisation's, so nothing goes out on the
	// deployment's key.
	h := filterHarness(t, redactor, nil)
	h.post(t, "/v1/chat/completions",
		`{"model":"keera-code","messages":[{"role":"user","content":"hunter2"}]}`)
	if got := metricsText(h); strings.Contains(got, "keera_provider_key_calls_total{") {
		t.Errorf("a call on the organisation's key was counted as the deployment's:\n%s", got)
	}
}

func TestAKeyCallEndsAsItsStatusSays(t *testing.T) {
	for status, want := range map[int]string{200: "answered", 204: "answered", 400: "refused", 429: "refused", 500: "failed", 503: "failed"} {
		if got := keyOutcome(status); got != want {
			t.Errorf("keyOutcome(%d) = %q, want %q", status, got, want)
		}
	}
}

func TestACallOnTheDeploymentsKeyWithNoBillingRecordIsNotSent(t *testing.T) {
	// As a new code path would call it, forgetting to bill.
	h := filterHarness(t, redactor, nil)
	onPlatformKey(h, "keera-code")
	m := h.src.models["keera-code"]

	_, err := h.srv.send(t.Context(), m, outbound{
		path: "/chat/completions", payload: []byte(`{"model":"served-name"}`),
	})
	if !errors.Is(err, errUnbilled) {
		t.Fatalf("err = %v, want errUnbilled", err)
	}
	select {
	case body := <-h.upstreamBodies:
		t.Errorf("the provider was sent %s", body)
	default:
	}
	if got := metricsText(h); !strings.Contains(got,
		`keera_provider_key_calls_total{provider="anthropic",outcome="unbilled"} 1`) {
		t.Errorf("the refused call is not counted:\n%s", got)
	}
}

func TestACallOnTheOrganisationsOwnKeyNeedsNoBillingRecord(t *testing.T) {
	h := filterHarness(t, redactor, nil)
	resp, err := h.srv.send(t.Context(), h.src.models["keera-code"], outbound{
		path: "/chat/completions", payload: []byte(`{"model":"served-name"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}
