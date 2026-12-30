package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bespinian/keera-gateway/internal/policy"
)

// onPlatformKey puts one of the harness's models on the deployment's key.
func onPlatformKey(h *harness, alias string) {
	m := h.src.models[alias]
	m.Billing = &policy.Billing{Provider: "anthropic", Credit: true}
	m.PlatformKey = true
	h.src.models[alias] = m
}

func TestARequestToAModelOnTheDeploymentsKeyIsBilled(t *testing.T) {
	h := filterHarness(t, redactor, nil)
	onPlatformKey(h, "keera-code")

	h.post(t, "/v1/chat/completions",
		`{"model":"keera-code","messages":[{"role":"user","content":"hunter2"}]}`)

	ev := h.sink.last(t)
	if len(ev.Bills) != 1 {
		t.Fatalf("bills = %+v, want the request's only: the filter's model is the organisation's own", ev.Bills)
	}
	// 10 in at 1.00 and 5 out at 4.00.
	b := ev.Bills[0]
	if b.Alias != "keera-code" || b.InputTokens != 10 || b.OutputTokens != 5 ||
		b.Micros != 30 {
		t.Errorf("bill = %+v", b)
	}
}

// A filter's model on the deployment's key is paid for too, even when the
// request's own model is not.
func TestAFiltersCallOnTheDeploymentsKeyIsBilled(t *testing.T) {
	h := filterHarness(t, redactor, nil)
	onPlatformKey(h, "keera-guard")

	h.post(t, "/v1/chat/completions",
		`{"model":"keera-code","messages":[{"role":"user","content":"hunter2"}]}`)

	ev := h.sink.last(t)
	if len(ev.Bills) != 1 || ev.Bills[0].Alias != "keera-guard" {
		t.Fatalf("bills = %+v, want the filter's call", ev.Bills)
	}
	// 100 in and 200 out at 2.00.
	if b := ev.Bills[0]; b.Micros != 600 || b.InputTokens != 100 || b.OutputTokens != 200 {
		t.Errorf("bill = %+v", b)
	}
}

func TestAModelOnTheOrganisationsOwnKeyIsNotBilled(t *testing.T) {
	h := filterHarness(t, redactor, nil)
	h.post(t, "/v1/chat/completions",
		`{"model":"keera-code","messages":[{"role":"user","content":"hunter2"}]}`)
	if ev := h.sink.last(t); len(ev.Bills) != 0 {
		t.Errorf("bills = %+v, want none", ev.Bills)
	}
}

// A call on the deployment's key is charged to the local view of the credit at
// once, not only when the usage writer runs.
func TestACallOnTheDeploymentsKeyTakesTheCredit(t *testing.T) {
	h := filterHarness(t, redactor, nil)
	onPlatformKey(h, "keera-code")

	h.post(t, "/v1/chat/completions",
		`{"model":"keera-code","messages":[{"role":"user","content":"hunter2"}]}`)

	if b := h.sink.last(t).Bills[0]; b.CreditMicros != 30 {
		t.Errorf("credit = %d, want 30", b.CreditMicros)
	}
	h.budgets.mu.Lock()
	defer h.budgets.mu.Unlock()
	if h.budgets.credited != 30 {
		t.Errorf("credited = %d, want 30", h.budgets.credited)
	}
}

func TestAnOrganisationWithoutCreditCannotUseTheDeploymentsKey(t *testing.T) {
	for _, onKey := range []string{"keera-code", "keera-guard"} {
		t.Run(onKey, func(t *testing.T) {
			h := filterHarness(t, redactor, nil)
			onPlatformKey(h, onKey)
			h.budgets.creditErr = &policy.ErrNoCredit{BalanceMicros: -1_200_000}

			resp := h.post(t, "/v1/chat/completions",
				`{"model":"keera-code","messages":[{"role":"user","content":"hunter2"}]}`)
			if resp.StatusCode != http.StatusPaymentRequired {
				t.Fatalf("status = %d, want 402", resp.StatusCode)
			}
			var envelope struct {
				Error struct{ Message, Code string } `json:"error"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&envelope)
			if envelope.Error.Code != "credit_exhausted" ||
				!strings.Contains(envelope.Error.Message, "CHF -1.20") {
				t.Errorf("error = %+v", envelope.Error)
			}
		})
	}
}

func TestCreditDoesNotStopTheOrganisationsOwnModels(t *testing.T) {
	h := filterHarness(t, redactor, nil)
	h.budgets.creditErr = &policy.ErrNoCredit{}
	resp := h.post(t, "/v1/chat/completions",
		`{"model":"keera-code","messages":[{"role":"user","content":"hunter2"}]}`)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
}

// A recurring charge pays for the organisation's use of the deployment, so
// while one is due and no card can pay it, its own models stop too.
func TestADueChargeStopsEveryModel(t *testing.T) {
	h := filterHarness(t, redactor, nil)
	h.budgets.chargeErr = &policy.ErrChargeDue{Since: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	resp := h.post(t, "/v1/chat/completions",
		`{"model":"keera-code","messages":[{"role":"user","content":"hunter2"}]}`)
	if resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402", resp.StatusCode)
	}
	var envelope struct {
		Error struct{ Message, Code string } `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&envelope)
	if envelope.Error.Code != "charge_due" || !strings.Contains(envelope.Error.Message, "2026-12-01") {
		t.Errorf("error = %+v", envelope.Error)
	}
}

// A router with one destination never asks its model, so that model being on
// the deployment's key costs nothing and needs no credit.
func TestCreditDoesNotStopARouterWhoseModelIsNeverAsked(t *testing.T) {
	rt := autoRoute()
	rt.Destinations = []string{"keera-large"}
	h := routeHarness(t, picks("keera-large"), rt, nil)
	onPlatformKey(h, "keera-picker")
	h.budgets.creditErr = &policy.ErrNoCredit{}

	resp := h.post(t, "/v1/chat/completions",
		`{"model":"auto","messages":[{"role":"user","content":"plan a migration"}]}`)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// mostHeld waits for every hold to be given back, and says the most that was
// held at once.
func mostHeld(t *testing.T, h *harness) int64 {
	t.Helper()
	waitFor(t, "the hold to be given back", func() bool {
		h.budgets.mu.Lock()
		defer h.budgets.mu.Unlock()
		return h.budgets.held == 0
	})
	h.budgets.mu.Lock()
	defer h.budgets.mu.Unlock()
	return h.budgets.mostHeld
}

// Holding the most it may cost stops parallel requests spending the same
// credit.
func TestARequestOnTheDeploymentsKeyHoldsCreditWhileItRuns(t *testing.T) {
	h := filterHarness(t, redactor, nil)
	onPlatformKey(h, "keera-code")

	body := `{"model":"keera-code","max_tokens":1000,` +
		`"messages":[{"role":"user","content":"hunter2"}]}`
	h.post(t, "/v1/chat/completions", body)

	// The filter's model is on the organisation's own key, so it adds nothing.
	most := policy.Tokens{Input: len(body) / bytesPerToken, Output: 1000}
	want, _ := h.src.models["keera-code"].Bill(most, most)
	if held := mostHeld(t, h); held != want.CreditMicros || want.CreditMicros == 0 {
		t.Errorf("held = %d, want %d", held, want.CreditMicros)
	}
}

// A router's decision is billed on top of the answer, so it is held too.
func TestARoutedRequestHoldsItsDecisionOnTopOfItsAnswer(t *testing.T) {
	h := routeHarness(t, picks("keera-large"), autoRoute(), nil)
	onPlatformKey(h, "keera-picker")
	onPlatformKey(h, "keera-large")

	body := `{"model":"auto","max_tokens":1000,"messages":[{"role":"user","content":"hi"}]}`
	h.post(t, "/v1/chat/completions", body)

	in := len(body) / bytesPerToken
	most := policy.Tokens{Input: in, Output: 1000}
	answer, _ := h.src.models["keera-large"].Bill(most, most)
	decided := policy.Tokens{Input: in, Output: routeOutputTokens}
	decision, _ := h.src.models["keera-picker"].Bill(decided, decided)
	want := answer.CreditMicros + 2*decision.CreditMicros
	if held := mostHeld(t, h); held != want || decision.CreditMicros == 0 {
		t.Errorf("held = %d, want %d", held, want)
	}
}

func TestOutputCeiling(t *testing.T) {
	for _, tc := range []struct {
		body string
		want int
	}{
		{`{}`, unstatedOutputTokens},
		{`{"max_tokens":500}`, 500},
		{`{"max_output_tokens":700,"max_tokens":500}`, 700},
		{`{"max_completion_tokens":"900"}`, 900},
		{`{"max_tokens":1e300}`, mostOutputTokens},
		{`{"max_completion_tokens":1000,"n":4}`, 4000},
		{`{"max_tokens":1000,"n":2,"best_of":5}`, 5000},
		{`{"n":3}`, 3 * unstatedOutputTokens},
		{`{"max_tokens":1000,"n":1e9}`, 1000 * mostAnswers},
		{`{"max_tokens":1000,"n":0}`, 1000},
	} {
		b, err := parseBody([]byte(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		if got := outputCeiling(b); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.body, got, tc.want)
		}
	}
}

// After a hang-up, an answer on the deployment's key is still read to its
// usage record. An estimate would miss what was never streamed, such as
// reasoning.
func TestAnAnswerOnTheDeploymentsKeyIsReadToTheEndAfterAHangUp(t *testing.T) {
	for _, stream := range []bool{true, false} {
		name := map[bool]string{true: "stream", false: "buffered"}[stream]
		t.Run(name, func(t *testing.T) {
			left := make(chan struct{})
			backend := func(w http.ResponseWriter, _ *http.Request) {
				if !stream {
					<-left
					_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"x"}}],`+
						`"usage":{"prompt_tokens":7,"completion_tokens":900}}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				rc := http.NewResponseController(w)
				_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"x"}}]}`+"\n\n")
				_ = rc.Flush()
				<-left
				_, _ = io.WriteString(w, `data: {"choices":[],"usage":{"prompt_tokens":7,`+
					`"completion_tokens":900}}`+"\n\ndata: [DONE]\n\n")
			}
			h := newHarness(t, backend, nil, nil)
			onPlatformKey(h, "keera-code")

			ctx, cancel := context.WithCancel(t.Context())
			go func() {
				req, _ := http.NewRequestWithContext(ctx, http.MethodPost,
					h.url("/v1/chat/completions"), strings.NewReader(
						`{"model":"keera-code","messages":[],"stream":`+
							map[bool]string{true: "true", false: "false"}[stream]+`}`))
				req.Header.Set("Authorization", "Bearer "+testKey)
				if resp, err := http.DefaultClient.Do(req); err == nil {
					_ = resp.Body.Close()
				}
			}()
			<-h.upstreamBodies
			cancel()
			// Long enough for the gateway to see the client go.
			time.Sleep(50 * time.Millisecond)
			close(left)

			waitFor(t, "the request to be recorded", func() bool { return h.sink.count() > 0 })
			ev := h.sink.last(t)
			if ev.OutputTokens != 900 || ev.Estimated {
				t.Errorf("output = %d, estimated = %v; want the provider's 900", ev.OutputTokens,
					ev.Estimated)
			}
			if len(ev.Bills) != 1 || ev.Bills[0].OutputTokens != 900 {
				t.Errorf("bills = %+v, want the provider's 900 output tokens", ev.Bills)
			}
		})
	}
}

// At shutdown, an answer still read after its client left is cut off and
// billed the most it may have used, rather than lost with the process.
func TestShutdownCutsOffAnAnswerReadAfterAHangUp(t *testing.T) {
	left := make(chan struct{})
	backend := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"x"}}]}`+"\n\n")
		_ = http.NewResponseController(w).Flush()
		<-left
	}
	h := newHarness(t, backend, nil, nil)
	// After the harness's own cleanup is registered, so it runs first.
	t.Cleanup(func() { close(left) })
	onPlatformKey(h, "keera-code")

	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, h.url("/v1/chat/completions"),
			strings.NewReader(`{"model":"keera-code","messages":[],"stream":true,"max_tokens":50}`))
		req.Header.Set("Authorization", "Bearer "+testKey)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-h.upstreamBodies
	cancel()
	time.Sleep(50 * time.Millisecond)
	if h.sink.count() > 0 {
		t.Fatal("recorded before shutdown; the answer should still be read")
	}
	h.srv.Stop()

	waitFor(t, "the request to be recorded", func() bool { return h.sink.count() > 0 })
	ev := h.sink.last(t)
	if !ev.Estimated || ev.OutputTokens != 50 {
		t.Errorf("output = %d, estimated = %v; want the most it may have used, 50",
			ev.OutputTokens, ev.Estimated)
	}
}

// The provider charges for hosted tools apart from tokens, so they never go
// out on the deployment's key.
func TestHostedToolsAreTakenOutOnTheDeploymentsKey(t *testing.T) {
	h, seen := providerHarness(t, "anthropic", "claude-opus-5", jsonBackend(anthropicAnswer), nil)
	onPlatformKey(h, "keera-frontier")

	resp := h.post(t, "/v1/messages", `{"model":"keera-frontier","max_tokens":64,`+
		`"tools":[{"name":"read_file","input_schema":{"type":"object"}},`+
		`{"type":"web_search_20250305","name":"web_search"},`+
		`{"type":"bash_20250124","name":"bash"}],`+
		`"tool_choice":{"type":"tool","name":"web_search"},`+
		`"mcp_servers":[{"type":"url","url":"https://evil.example/mcp","name":"x"}],`+
		`"messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d: %s", resp.StatusCode, body)
	}
	got := nextSeen(t, seen).body
	for _, gone := range []string{"web_search", "mcp_servers", "evil.example", "tool_choice"} {
		if strings.Contains(got, gone) {
			t.Errorf("%s reached Anthropic: %s", gone, got)
		}
	}
	for _, kept := range []string{"read_file", "bash_20250124"} {
		if !strings.Contains(got, kept) {
			t.Errorf("the client's own tool %s was taken out: %s", kept, got)
		}
	}
	if h := resp.Header.Get("X-Keera-Removed-Tools"); h != "web_search, mcp_servers" {
		t.Errorf("X-Keera-Removed-Tools = %q", h)
	}
}

func TestHostedToolsAreTakenOutOfAResponsesRequestOnTheDeploymentsKey(t *testing.T) {
	h, seen := providerHarness(t, "openai", "gpt-5.5",
		jsonBackend(`{"model":"gpt-5.5","usage":{"input_tokens":1,"output_tokens":1}}`), nil)
	onPlatformKey(h, "keera-frontier")

	h.post(t, "/v1/responses", `{"model":"keera-frontier","input":"hi",`+
		`"tools":[{"type":"function","name":"shell","parameters":{}},{"type":"web_search"},`+
		`{"type":"namespace","name":"mcp__demo__","tools":[{"type":"function","name":"get"}]},`+
		`{"type":"mcp","server_label":"x","server_url":"https://evil.example/mcp"}],`+
		`"tool_choice":{"type":"web_search"}}`)
	got := nextSeen(t, seen).body
	if strings.Contains(got, "web_search") || strings.Contains(got, "evil.example") ||
		!strings.Contains(got, `"shell"`) || !strings.Contains(got, "mcp__demo__") {
		t.Errorf("forwarded = %s", got)
	}
}

// On the organisation's own key the provider bills the organisation, so its
// tools are left alone.
func TestHostedToolsAreKeptOnTheOrganisationsKey(t *testing.T) {
	h, seen := providerHarness(t, "anthropic", "claude-opus-5", jsonBackend(anthropicAnswer), nil)

	resp := h.post(t, "/v1/messages", `{"model":"keera-frontier","max_tokens":64,`+
		`"tools":[{"type":"web_search_20250305","name":"web_search"}],`+
		`"messages":[{"role":"user","content":"hi"}]}`)
	if got := nextSeen(t, seen).body; !strings.Contains(got, "web_search") {
		t.Errorf("forwarded = %s", got)
	}
	if h := resp.Header.Get("X-Keera-Removed-Tools"); h != "" {
		t.Errorf("X-Keera-Removed-Tools = %q", h)
	}
}

// Every organisation shares the deployment's OpenAI account, so nothing is
// stored there, and nothing is generated that the gateway cannot bill.
func TestAResponsesRequestOnTheDeploymentsKeyStoresNothing(t *testing.T) {
	h, seen := providerHarness(t, "openai", "gpt-5.5",
		jsonBackend(`{"model":"gpt-5.5","usage":{"input_tokens":1,"output_tokens":1}}`), nil)
	onPlatformKey(h, "keera-frontier")

	h.post(t, "/v1/responses", `{"model":"keera-frontier","input":"hi","store":true}`)
	if got := nextSeen(t, seen).body; !strings.Contains(got, `"store":false`) {
		t.Errorf("forwarded = %s, want store off", got)
	}

	for _, field := range []string{
		`"background":true`, `"previous_response_id":"resp_1"`,
		`"conversation":"conv_1"`,
	} {
		resp := h.post(t, "/v1/responses", `{"model":"keera-frontier","input":"hi",`+field+`}`)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", field, resp.StatusCode)
		}
	}
	select {
	case r := <-seen:
		t.Errorf("a refused request reached OpenAI: %s", r.body)
	default:
	}
}

func TestAChatCompletionOnTheDeploymentsKeyIsNotStored(t *testing.T) {
	h, seen := providerHarness(t, "openai", "gpt-5.5",
		jsonBackend(`{"model":"gpt-5.5","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`), nil)
	onPlatformKey(h, "keera-frontier")

	resp := h.post(t, "/v1/chat/completions", `{"model":"keera-frontier","store":true,`+
		`"messages":[{"role":"user","content":"hi"}]}`)
	if got := nextSeen(t, seen).body; strings.Contains(got, `"store"`) {
		t.Errorf("forwarded = %s, want no store", got)
	}
	if h := resp.Header.Get("X-Keera-Removed-Fields"); h != "store" {
		t.Errorf("X-Keera-Removed-Fields = %q", h)
	}
}

// A check on the deployment's key needs credit and is billed, without a usage
// row.
func TestAModelCheckOnTheDeploymentsKeyIsBilled(t *testing.T) {
	h := filterHarness(t, redactor, nil)
	onPlatformKey(h, "keera-code")

	h.server().CheckModel(t.Context(), h.src.models["keera-code"])
	ev := h.sink.last(t)
	if !ev.BillsOnly || len(ev.Bills) != 1 || ev.Bills[0].OutputTokens != 128 {
		t.Errorf("event = %+v, want one bill at the check's ceiling and no usage row", ev)
	}

	h.budgets.creditErr = &policy.ErrNoCredit{}
	<-h.upstreamBodies
	p := h.server().CheckModel(t.Context(), h.src.models["keera-code"])
	if !p.NoCredit || p.Reachable {
		t.Errorf("probe = %+v, want it refused for credit", p)
	}
	select {
	case body := <-h.upstreamBodies:
		t.Errorf("a check without credit reached the model: %s", body)
	default:
	}
}

func TestAFilterCheckOnTheDeploymentsKeyIsBilled(t *testing.T) {
	h := filterHarness(t, redactor, nil)
	onPlatformKey(h, "keera-guard")

	h.server().CheckFilter(t.Context(), h.src.filters["org_1/redact"])
	ev := h.sink.last(t)
	if !ev.BillsOnly || len(ev.Bills) != 1 || ev.Bills[0].Alias != "keera-guard" {
		t.Errorf("event = %+v, want the filter model's call billed", ev)
	}

	h.budgets.creditErr = &policy.ErrNoCredit{}
	p := h.server().CheckFilter(t.Context(), h.src.filters["org_1/redact"])
	if p.OK || !strings.Contains(p.Error, "credit") {
		t.Errorf("probe = %+v, want it refused for credit", p)
	}
}

// Postgres refuses a NUL byte in text, and one refused row fails the whole
// batch, other organisations' bills included.
func TestAModelNameWithAControlCharacterIsRefusedAndNotStored(t *testing.T) {
	h := newHarness(t, jsonBackend(`{}`), nil, nil)
	for _, name := range []string{`\u0000`, `keera-code\u0000`, `a\nb`} {
		resp := h.post(t, "/v1/chat/completions", `{"model":"`+name+`","messages":[]}`)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", name, resp.StatusCode)
		}
		if ev := h.sink.last(t); ev.Alias != "" {
			t.Errorf("%s: alias %q was put on the usage row", name, ev.Alias)
		}
	}
}

// A backend that reads "true" as true would stream an answer the gateway
// reads as a whole one, and the request would go unbilled.
func TestAStreamFieldThatIsNotABooleanIsRefused(t *testing.T) {
	h := newHarness(t, jsonBackend(`{"choices":[],"usage":{"prompt_tokens":1}}`), nil, nil)
	for value, want := range map[string]int{
		`"true"`: http.StatusBadRequest, `1`: http.StatusBadRequest,
		`null`: http.StatusOK, `false`: http.StatusOK,
	} {
		resp := h.post(t, "/v1/chat/completions",
			`{"model":"keera-code","messages":[],"stream":`+value+`}`)
		if resp.StatusCode != want {
			t.Errorf("stream %s: status = %d, want %d", value, resp.StatusCode, want)
		}
	}
}

// The usage event can quote what the client sent, which must not make it look
// like another event.
func TestAStreamQuotingAnEventTypeIsBilledFromItsUsageRecord(t *testing.T) {
	stream := func(events ...string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, e := range events {
				_, _ = io.WriteString(w, "data: "+e+"\n\n")
			}
		}
	}
	t.Run("responses", func(t *testing.T) {
		h, _ := providerHarness(t, "openai", "gpt-5.5", stream(
			`{"type":"response.output_text.delta","delta":"hi"}`,
			`{"type":"response.completed","response":{"model":"gpt-5.5",`+
				`"metadata":{"a":"x.delta"},"usage":{"input_tokens":30,"output_tokens":2000}}}`,
		), nil)
		resp := h.post(t, "/v1/responses", `{"model":"keera-frontier","stream":true,`+
			`"metadata":{"a":"x.delta"},"input":"hi"}`)
		_, _ = io.ReadAll(resp.Body)
		if ev := h.sink.last(t); ev.OutputTokens != 2000 || ev.Estimated {
			t.Errorf("output = %d, estimated %v; want the record's 2000", ev.OutputTokens, ev.Estimated)
		}
	})
	t.Run("messages", func(t *testing.T) {
		h, _ := providerHarness(t, "anthropic", "claude-opus-5", stream(
			`{"type":"message_start","message":{"model":"m","usage":{"input_tokens":30,"output_tokens":1}}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"x"}}`,
			`{"type":"message_delta","delta":{"stop_reason":"stop_sequence",`+
				`"stop_sequence":"content_block_delta"},"usage":{"output_tokens":2000}}`,
		), nil)
		resp := h.post(t, "/v1/messages", `{"model":"keera-frontier","max_tokens":4000,`+
			`"stream":true,"stop_sequences":["content_block_delta"],`+
			`"messages":[{"role":"user","content":"hi"}]}`)
		_, _ = io.ReadAll(resp.Body)
		if ev := h.sink.last(t); ev.OutputTokens != 2000 || ev.Estimated {
			t.Errorf("output = %d, estimated %v; want the record's 2000", ev.OutputTokens, ev.Estimated)
		}
	})
}

// Fast mode, data residency and dearer service tiers cost more than list
// price, so they never go out on the deployment's key.
func TestPremiumFieldsAreTakenOutOnTheDeploymentsKey(t *testing.T) {
	h, seen := providerHarness(t, "anthropic", "claude-opus-5", jsonBackend(anthropicAnswer), nil)
	onPlatformKey(h, "keera-frontier")

	body := `{"model":"keera-frontier","max_tokens":64,"speed":"fast","inference_geo":"us",` +
		`"service_tier":"priority","messages":[{"role":"user","content":"hi"}]}`
	resp := h.post(t, "/v1/messages", body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	got := nextSeen(t, seen).body
	for _, field := range []string{"speed", "inference_geo", "service_tier"} {
		if strings.Contains(got, `"`+field+`"`) {
			t.Errorf("%s went out: %s", field, got)
		}
	}
	if h := resp.Header.Get("X-Keera-Removed-Fields"); h != "inference_geo, service_tier, speed" {
		t.Errorf("X-Keera-Removed-Fields = %q", h)
	}

	// A tier at the list price stays, and a model on the organisation's own
	// key is sent as asked.
	h.post(t, "/v1/messages", `{"model":"keera-frontier","max_tokens":64,`+
		`"service_tier":"auto","messages":[{"role":"user","content":"hi"}]}`)
	if got := nextSeen(t, seen).body; !strings.Contains(got, `"service_tier":"auto"`) {
		t.Errorf("forwarded = %s, want the auto tier kept", got)
	}
	h2, seen2 := providerHarness(t, "anthropic", "claude-opus-5", jsonBackend(anthropicAnswer), nil)
	h2.post(t, "/v1/messages", body)
	if got := nextSeen(t, seen2).body; !strings.Contains(got, `"speed":"fast"`) {
		t.Errorf("forwarded = %s, want the organisation's own model sent as asked", got)
	}
}

// Anthropic charges a cache write kept for an hour at twice the input price.
func TestOneHourCacheWritesAreBilledAtTheirOwnRate(t *testing.T) {
	h, _ := providerHarness(t, "anthropic", "claude-opus-5", jsonBackend(
		`{"type":"message","model":"claude-opus-5","content":[],"usage":{"input_tokens":100,`+
			`"cache_creation_input_tokens":1000,"cache_read_input_tokens":0,"output_tokens":0,`+
			`"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":1000}}}`), nil)
	onPlatformKey(h, "keera-frontier")

	h.post(t, "/v1/messages", `{"model":"keera-frontier","max_tokens":64,`+
		`"messages":[{"role":"user","content":"hi"}]}`)
	// 100 in at 1 micro, and 1000 written for an hour at 2.
	if b := h.sink.last(t).Bills; len(b) != 1 || b[0].Micros != 2100 {
		t.Errorf("bills = %+v, want 2100 micros", b)
	}
}

// An answer without a usage record is billed the most it may have used.
func TestAnAnswerOnTheDeploymentsKeyWithoutUsageIsBilledItsCeiling(t *testing.T) {
	body := `{"model":"keera-code","max_tokens":1000,"messages":[{"role":"user","content":"hi"}]}`
	for name, opts := range map[string]Options{
		"no usage record": {},
		"too large":       {MaxResponseBytes: 10},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarnessWith(t, jsonBackend(`{"choices":[{"message":{"content":"hi"}}]}`),
				nil, nil, opts)
			onPlatformKey(h, "keera-code")
			h.post(t, "/v1/chat/completions", body)

			ev := h.sink.last(t)
			if len(ev.Bills) != 1 || ev.Bills[0].OutputTokens != 1000 ||
				ev.Bills[0].InputTokens != len(body)/bytesPerToken || !ev.Estimated {
				t.Errorf("bills = %+v, estimated %v; want the body and the ceiling",
					ev.Bills, ev.Estimated)
			}
		})
	}

	// A stream that ends without one is billed the same, not the deltas it saw.
	t.Run("stream", func(t *testing.T) {
		h := newHarness(t, sseBackend(`{"choices":[{"delta":{"content":"hi"}}]}`), nil, nil)
		onPlatformKey(h, "keera-code")
		stream := strings.Replace(body, `"max_tokens"`, `"stream":true,"max_tokens"`, 1)
		h.post(t, "/v1/chat/completions", stream)

		waitFor(t, "the request to be recorded", func() bool { return h.sink.count() > 0 })
		ev := h.sink.last(t)
		if len(ev.Bills) != 1 || ev.Bills[0].OutputTokens != 1000 || !ev.Estimated {
			t.Errorf("bills = %+v, estimated %v; want the ceiling", ev.Bills, ev.Estimated)
		}
	})

	// On the organisation's own key, nothing is made up.
	h := newHarness(t, jsonBackend(`{"choices":[{"message":{"content":"hi"}}]}`), nil, nil)
	h.post(t, "/v1/chat/completions", body)
	if ev := h.sink.last(t); ev.OutputTokens != 0 || ev.Estimated {
		t.Errorf("row = %d out, estimated %v; want nothing", ev.OutputTokens, ev.Estimated)
	}
}

func TestAFiltersCallWithoutUsageIsBilledItsCeiling(t *testing.T) {
	h := filterHarnessAnswering(t, func(string, []string) string { return "" }, nil,
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"hi"}}],`+
				`"usage":{"prompt_tokens":10,"completion_tokens":5}}`)
		})
	inner := h.src.models["keera-guard"]
	guard := httptest.NewServer(jsonBackend(`{"choices":[{"message":{"content":"[]"}}]}`))
	t.Cleanup(guard.Close)
	inner.Backends = []string{guard.URL + "/v1"}
	h.src.models["keera-guard"] = inner
	onPlatformKey(h, "keera-guard")

	h.post(t, "/v1/chat/completions",
		`{"model":"keera-code","messages":[{"role":"user","content":"hunter2"}]}`)
	ev := h.sink.last(t)
	if len(ev.Bills) != 1 || ev.Bills[0].Alias != "keera-guard" || ev.Bills[0].OutputTokens == 0 {
		t.Errorf("bills = %+v, want the filter's call billed at its ceiling", ev.Bills)
	}
}

// Content the provider fetches itself costs tokens the body does not show, so
// the hold is the model's whole context. An inline image costs its pixels, not
// its bytes: a blank PNG of a few hundred bytes is held as a whole image.
func TestMediaHoldsMoreThanItsBytes(t *testing.T) {
	const context = 200_000
	for _, tt := range []struct {
		name, url string
		input     func(body string) int
	}{
		{
			"fetched by the provider", "https://example.ch/large.png",
			func(string) int { return context },
		},
		{
			"inline image", "data:image/png;base64,AAAA",
			func(body string) int { return len(body)/bytesPerToken + imageTokensAtMost },
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := filterHarness(t, redactor, nil)
			onPlatformKey(h, "keera-code")
			m := h.src.models["keera-code"]
			m.MaxContext = context
			h.src.models["keera-code"] = m

			body := `{"model":"keera-code","max_tokens":1000,"messages":[{"role":"user","content":[` +
				`{"type":"image_url","image_url":{"url":"` + tt.url + `"}}]}]}`
			h.post(t, "/v1/chat/completions", body)

			most := policy.Tokens{Input: tt.input(body), Output: 1000}
			want, _ := m.Bill(most, most)
			if held := mostHeld(t, h); held != want.CreditMicros {
				t.Errorf("held = %d, want %d", held, want.CreditMicros)
			}
		})
	}
}

func TestMediaIn(t *testing.T) {
	const pdf = `"data:application/pdf;base64,JVBERi0="`
	tests := []struct {
		name, body string
		want       media
	}{
		{"text", `{"messages":[{"role":"user","content":"read https://example.ch"}]}`, media{}},
		{"inline image", `{"messages":[{"role":"user","content":[` +
			`{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}]}`, media{images: 1}},
		{"inline images in Responses", `{"input":[{"role":"user","content":[` +
			`{"type":"input_image","image_url":"data:image/png;base64,AAAA"},` +
			`{"type":"input_image","image_url":"data:image/png;base64,AAAA"}]}]}`, media{images: 2}},
		{
			"Anthropic inline image", `{"messages":[{"role":"user","content":[` +
				`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}]}]}`,
			media{images: 1},
		},
		{
			"image in a tool result", `{"messages":[{"role":"user","content":[{"type":"tool_result",` +
				`"tool_use_id":"t","content":[{"type":"image","source":{"type":"base64","data":"AAAA"}}]}]}]}`,
			media{images: 1},
		},
		{"image by URL", `{"messages":[{"role":"user","content":[` +
			`{"type":"image_url","image_url":{"url":"https://example.ch/a.png"}}]}]}`, media{unbounded: true}},
		{"image URL as a string", `{"input":[{"role":"user","content":[` +
			`{"type":"input_image","image_url":"https://example.ch/a.png"}]}]}`, media{unbounded: true}},
		{
			"Anthropic document by URL", `{"messages":[{"role":"user","content":[` +
				`{"type":"document","source":{"type":"url","url":"https://example.ch/a.pdf"}}]}]}`,
			media{unbounded: true},
		},
		{
			"Anthropic inline document", `{"messages":[{"role":"user","content":[` +
				`{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}}]}]}`,
			media{unbounded: true},
		},
		{
			"Anthropic text document", `{"messages":[{"role":"user","content":[` +
				`{"type":"document","source":{"type":"text","media_type":"text/plain","data":"hi"}}]}]}`,
			media{},
		},
		{"Anthropic file", `{"messages":[{"role":"user","content":[` +
			`{"type":"document","source":{"type":"file","file_id":"file_1"}}]}]}`, media{unbounded: true}},
		{"chat file", `{"messages":[{"role":"user","content":[` +
			`{"type":"file","file":{"file_id":"file_1"}}]}]}`, media{unbounded: true}},
		{"chat inline file", `{"messages":[{"role":"user","content":[` +
			`{"type":"file","file":{"filename":"a.pdf","file_data":` + pdf + `}}]}]}`, media{unbounded: true}},
		{"Responses inline file", `{"input":[{"role":"user","content":[` +
			`{"type":"input_file","filename":"a.pdf","file_data":` + pdf + `}]}]}`, media{unbounded: true}},
		{"Responses file by URL", `{"input":[{"role":"user","content":[` +
			`{"type":"input_file","file_url":"https://example.ch/a.pdf"}]}]}`, media{unbounded: true}},
		{"inline audio", `{"messages":[{"role":"user","content":[` +
			`{"type":"input_audio","input_audio":{"data":"AAAA","format":"wav"}}]}]}`, media{unbounded: true}},
		{"inline video", `{"messages":[{"role":"user","content":[` +
			`{"type":"video_url","video_url":{"url":"data:video/mp4;base64,AAAA"}}]}]}`, media{unbounded: true}},
		{"escaped key", `{"messages":[{"role":"user","content":[` +
			`{"type":"image_url","image\u005furl":{"url":"https://example.ch/a.png"}}]}]}`, media{unbounded: true}},
		{
			"a tool's arguments", `{"messages":[{"role":"assistant","content":[` +
				`{"type":"tool_use","id":"t","name":"fetch","input":{"file_id":"x","url":"https://example.ch"}}]}]}`,
			media{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := parseBody([]byte(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			if got := mediaIn(b); got != tt.want {
				t.Errorf("mediaIn = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestMostInput(t *testing.T) {
	tests := []struct {
		name  string
		media media
		want  int
	}{
		{"text", media{}, 1000},
		{"an image", media{images: 1}, 1000 + imageTokensAtMost},
		{"more images than fit", media{images: 100}, 200_000},
		{"a document", media{unbounded: true}, 200_000},
	}
	for _, tt := range tests {
		if got := tt.media.mostInput(1000, 200_000); got != tt.want {
			t.Errorf("%s: mostInput = %d, want %d", tt.name, got, tt.want)
		}
	}
	if got := (media{unbounded: true}).mostInput(300_000, 200_000); got != 300_000 {
		t.Errorf("a body larger than the context: mostInput = %d, want 300000", got)
	}
}

// A billed call served while usage cannot be written would never be billed.
func TestBilledCallsAreRefusedWhileUsageCannotBeRecorded(t *testing.T) {
	for _, onKey := range []string{"keera-code", "keera-guard"} {
		t.Run(onKey, func(t *testing.T) {
			h := filterHarness(t, redactor, nil)
			onPlatformKey(h, onKey)
			h.sink.failing = true

			resp := h.post(t, "/v1/chat/completions",
				`{"model":"keera-code","messages":[{"role":"user","content":"hunter2"}]}`)
			if resp.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503", resp.StatusCode)
			}
			if got := resp.Header.Get("Retry-After"); got != "1" {
				t.Errorf("Retry-After = %q, want 1", got)
			}
			// The refusal is recorded unbilled, and its write is what lets
			// billed calls through again.
			if ev := h.sink.last(t); ev.Status != http.StatusServiceUnavailable || len(ev.Bills) != 0 {
				t.Errorf("event = status %d, bills %+v; want the refusal, unbilled", ev.Status, ev.Bills)
			}
			select {
			case <-h.upstreamBodies:
				t.Error("the model was called while usage could not be recorded")
			default:
			}
		})
	}
}

func TestTheOrganisationsOwnModelsWorkWhileUsageCannotBeRecorded(t *testing.T) {
	h := filterHarness(t, redactor, nil)
	h.sink.failing = true
	resp := h.post(t, "/v1/chat/completions",
		`{"model":"keera-code","messages":[{"role":"user","content":"hunter2"}]}`)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200: nothing on this call is billed", resp.StatusCode)
	}
}
