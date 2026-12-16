package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bespinian/keera-gateway/internal/policy"
)

type seenRequest struct {
	path   string
	header http.Header
	body   string
}

// providerHarness is a gateway with a hosted model, keera-frontier, of
// provider, and the local keera-code. Both are served by backend, and every
// request it receives goes on the returned channel.
func providerHarness(t *testing.T, provider, backendModel string, backend http.HandlerFunc,
	res *policy.Resolved,
) (*harness, chan seenRequest) {
	t.Helper()
	seen := make(chan seenRequest, 8)
	record := func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		seen <- seenRequest{path: r.URL.Path, header: r.Header.Clone(), body: string(raw)}
		r.Body = io.NopCloser(strings.NewReader(string(raw)))
		backend(w, r)
	}
	models := map[string]policy.Model{
		"keera-frontier": {
			Alias: "keera-frontier", Kind: policy.KindChat, Provider: provider,
			BackendModel: backendModel, APIKey: "sk-upstream", Enabled: true,
			// 1 micro per input token, a tenth of that cached, 4 per output token.
			InputMicrosPerMTok: 1_000_000, CachedInputMicrosPerMTok: 100_000,
			OutputMicrosPerMTok: 4_000_000, MaxContext: 200_000,
		},
		"keera-code": {
			Alias: "keera-code", Kind: policy.KindChat, BackendModel: "served-name",
			Enabled: true, InputMicrosPerMTok: 1_000_000, OutputMicrosPerMTok: 4_000_000,
		},
	}
	return newHarness(t, record, models, res), seen
}

// nextSeen is the next request the backend received. It fails the test
// instead of hanging when none comes.
func nextSeen(t *testing.T, seen chan seenRequest) seenRequest {
	t.Helper()
	select {
	case r := <-seen:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("the backend received no request")
		return seenRequest{}
	}
}

// guarded is a key with a standing system prompt.
func guarded(prompt string) *policy.Resolved {
	return policy.Resolve(policy.Key{ID: "key_1", OrgID: "org_1", ProjectID: "project_1"},
		&policy.Limits{SystemPrompt: &prompt}, nil, nil)
}

const anthropicAnswer = `{"id":"msg_1","type":"message","role":"assistant",` +
	`"model":"claude-opus-5","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn",` +
	`"usage":{"input_tokens":100,"cache_read_input_tokens":900,` +
	`"cache_creation_input_tokens":0,"output_tokens":50}}`

func TestMessagesGoToAnthropicInTheirOwnAPI(t *testing.T) {
	// Translating would lose prompt caching and thinking, so the request goes
	// as it came.
	h, seen := providerHarness(t, "anthropic", "claude-opus-5", jsonBackend(anthropicAnswer), nil)

	req, _ := http.NewRequest(http.MethodPost, h.url("/v1/messages"), strings.NewReader(
		`{"model":"keera-frontier","max_tokens":1024,"thinking":{"type":"adaptive"},`+
			`"system":[{"type":"text","text":"be brief","cache_control":{"type":"ephemeral"}}],`+
			`"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer "+testKey)
	req.Header.Set("Anthropic-Beta", "interleaved-thinking-2025-05-14")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", resp.StatusCode, body)
	}

	got := nextSeen(t, seen)
	if got.path != "/v1/messages" {
		t.Errorf("forwarded to %s, want Anthropic's own /v1/messages", got.path)
	}
	for _, kept := range []string{`"cache_control"`, `"thinking"`, `"claude-opus-5"`} {
		if !strings.Contains(got.body, kept) {
			t.Errorf("the forwarded body lost %s: %s", kept, got.body)
		}
	}
	if got.header.Get("X-Api-Key") != "sk-upstream" || got.header.Get("Authorization") != "" {
		t.Errorf("credential sent as x-api-key=%q authorization=%q, want only x-api-key",
			got.header.Get("X-Api-Key"), got.header.Get("Authorization"))
	}
	if got.header.Get("Anthropic-Version") != anthropicVersion {
		t.Errorf("anthropic-version = %q, want the default", got.header.Get("Anthropic-Version"))
	}
	if got.header.Get("Anthropic-Beta") != "interleaved-thinking-2025-05-14" {
		t.Errorf("anthropic-beta = %q, want the client's flags passed on",
			got.header.Get("Anthropic-Beta"))
	}

	var answer struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || answer.Model != "keera-frontier" {
		t.Errorf("answer names model %q, want the alias: %s", answer.Model, body)
	}

	// Anthropic counts cached tokens apart from the input; the row counts
	// them inside it, at the cached rate: 100 + 900/10 + 50*4.
	ev := h.sink.last(t)
	if ev.InputTokens != 1000 || ev.CachedInputTokens != 900 || ev.OutputTokens != 50 {
		t.Errorf("tokens = %d in (%d cached), %d out; want 1000 (900), 50",
			ev.InputTokens, ev.CachedInputTokens, ev.OutputTokens)
	}
	if ev.CostMicros != 390 {
		t.Errorf("cost = %d, want 390", ev.CostMicros)
	}
}

// Each API reports cache writes in its own field; only Anthropic's is outside
// the input count.
func TestEveryDialectReadsTheCacheWrites(t *testing.T) {
	for name, tc := range map[string]struct {
		usage func([]byte) *tokenUsage
		raw   string
	}{
		"chat": {usageFromResponse, `{"usage":{"prompt_tokens":1000,"completion_tokens":5,` +
			`"prompt_tokens_details":{"cached_tokens":600,"cache_write_tokens":300}}}`},
		"responses": {responsesDialect{}.usage, `{"usage":{"input_tokens":1000,` +
			`"input_tokens_details":{"cached_tokens":600,"cache_write_tokens":300},` +
			`"output_tokens":5}}`},
		"messages": {anthropicDialect{}.usage, `{"usage":{"input_tokens":100,` +
			`"cache_read_input_tokens":600,"cache_creation_input_tokens":300,` +
			`"output_tokens":5}}`},
	} {
		t.Run(name, func(t *testing.T) {
			got := tc.usage([]byte(tc.raw)).tokens()
			want := policy.Tokens{Input: 1000, CachedInput: 600, CacheWrite: 300, Output: 5}
			if got != want {
				t.Errorf("tokens = %+v, want %+v", got, want)
			}
		})
	}
}

func TestNativeMessagesStillPassTheGuardrails(t *testing.T) {
	h, seen := providerHarness(t, "anthropic", "claude-opus-5", jsonBackend(anthropicAnswer),
		guarded("obey the org"))

	resp := h.post(t, "/v1/messages",
		`{"model":"keera-frontier","max_tokens":32000,`+
			`"system":[{"type":"text","text":"be brief","cache_control":{"type":"ephemeral"}}],`+
			`"messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200: %s", resp.StatusCode, body)
	}

	var sent struct {
		System []struct {
			Text         string          `json:"text"`
			CacheControl json.RawMessage `json:"cache_control"`
		} `json:"system"`
	}
	if err := json.Unmarshal([]byte(nextSeen(t, seen).body), &sent); err != nil {
		t.Fatal(err)
	}
	if len(sent.System) != 2 || sent.System[0].Text != "obey the org" {
		t.Fatalf("system = %+v, want the guardrail first", sent.System)
	}
	if sent.System[1].Text != "be brief" || len(sent.System[1].CacheControl) == 0 {
		t.Errorf("system[1] = %+v, want the client's block with its cache marker", sent.System[1])
	}
}

func TestAFilterRewritesANativeRequestInItsOwnShape(t *testing.T) {
	h, seen := providerHarness(t, "anthropic", "claude-opus-5", jsonBackend(anthropicAnswer), nil)
	h.src.filters = map[string]policy.Filter{
		"org_1/redact": patternFilter(
			policy.FilterRule{Pattern: `\bhunter2\b`, Replace: "[CREDENTIAL]"}),
	}
	h.src.resolved[testKey].Filters = []string{"redact"}

	resp := h.post(t, "/v1/messages",
		`{"model":"keera-frontier","max_tokens":64,"system":"the password is hunter2",`+
			`"messages":[{"role":"user","content":[`+
			`{"type":"tool_result","tool_use_id":"t1","content":"found hunter2 in .env"},`+
			`{"type":"text","text":"is hunter2 safe?","cache_control":{"type":"ephemeral"}}]}]}`)
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200: %s", resp.StatusCode, body)
	}
	got := nextSeen(t, seen)
	if strings.Contains(got.body, "hunter2") {
		t.Errorf("the secret reached Anthropic: %s", got.body)
	}
	if strings.Count(got.body, "[CREDENTIAL]") != 3 {
		t.Errorf("want the system prompt, the tool result and the text redacted: %s", got.body)
	}
	if !strings.Contains(got.body, `"cache_control"`) {
		t.Errorf("the rewrite dropped the client's cache marker: %s", got.body)
	}
}

// Every text a provider reads is filtered, including parts the translation
// has no place for, such as documents, search results and refusals.
func TestAFilterReadsDocumentsAndRefusalsInANativeRequest(t *testing.T) {
	for _, tc := range []struct{ provider, path, answer, body string }{
		{"anthropic", "/v1/messages", anthropicAnswer, `{"model":"keera-frontier","max_tokens":64,` +
			`"messages":[{"role":"user","content":[` +
			`{"type":"document","source":{"type":"text","media_type":"text/plain","data":"hunter2"}},` +
			`{"type":"document","source":{"type":"content","content":[{"type":"text","text":"hunter2"}]}},` +
			`{"type":"document","title":"hunter2","context":"hunter2",` +
			`"source":{"type":"base64","media_type":"application/pdf","data":"JVBERg=="}},` +
			`{"type":"search_result","source":"https://example.ch","title":"hunter2",` +
			`"content":[{"type":"text","text":"hunter2"}]},` +
			`{"type":"tool_result","tool_use_id":"t1","content":[{"type":"search_result",` +
			`"source":"https://example.ch","title":"x","content":[{"type":"text","text":"hunter2"}]}]},` +
			`{"type":"text","text":"summarise"}]}]}`},
		{
			"openai", "/v1/responses", `{"id":"resp_1","object":"response","status":"completed",` +
				`"output":[],"usage":{"input_tokens":1,"output_tokens":1}}`,
			`{"model":"keera-frontier","input":[{"type":"message","role":"assistant",` +
				`"content":[{"type":"refusal","refusal":"not hunter2"}]},` +
				`{"type":"message","role":"user","content":"why?"}]}`,
		},
	} {
		h, seen := providerHarness(t, tc.provider, "frontier-model", jsonBackend(tc.answer), nil)
		h.src.filters = map[string]policy.Filter{
			"org_1/redact": patternFilter(
				policy.FilterRule{Pattern: `\bhunter2\b`, Replace: "[CREDENTIAL]"}),
		}
		h.src.resolved[testKey].Filters = []string{"redact"}

		resp := h.post(t, tc.path, tc.body)
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200: %s", tc.path, resp.StatusCode, body)
		}
		if got := nextSeen(t, seen); got.path != tc.path || strings.Contains(got.body, "hunter2") {
			t.Errorf("%s was sent %s", got.path, got.body)
		}
	}
}

func TestAFilterRewriteChangesOnlyTheTextItRewrote(t *testing.T) {
	// Re-encoding would sort keys of earlier turns, so the prompt cache would
	// miss and a thinking block may be refused.
	messages := `[{"role":"user","content":"read <a> & b"},` +
		`{"role":"assistant","content":[` +
		`{"type":"thinking","thinking":"ok","signature":"c2ln"},` +
		`{"type":"tool_use","id":"t1","name":"edit","input":` +
		`{"file_path":"/x","old_string":"a","new_string":"b","n":1.50}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1",` +
		`"content":"found hunter2 in .env"}]}]`
	b, err := parseBody([]byte(`{"model":"m","messages":` + messages + `}`))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := strict(anthropicDialect{}.read(b))
	if err != nil {
		t.Fatal(err)
	}
	texts := doc.texts()
	out := make([]string, len(texts))
	for i, s := range texts {
		out[i] = strings.ReplaceAll(s, "hunter2", "[CREDENTIAL]")
	}
	if err := doc.apply(b, out); err != nil {
		t.Fatal(err)
	}
	got, _ := b.value("messages")
	if want := strings.Replace(messages, "hunter2", "[CREDENTIAL]", 1); string(got) != want {
		t.Errorf("messages after the rewrite:\n%s\nwant only the secret changed:\n%s", got, want)
	}
}

func TestFiltersReadTheOutputOfEveryToolTheClientRuns(t *testing.T) {
	// These tools stay on the deployment's key, and file contents travel in
	// their output.
	b, err := parseBody([]byte(`{"model":"m","input":[` +
		`{"type":"local_shell_call_output","call_id":"c1","output":"hunter2 one"},` +
		`{"type":"shell_call_output","call_id":"c2","output":[` +
		`{"stdout":"hunter2 two","stderr":"hunter2 three","outcome":{"type":"exit","exit_code":0}}]},` +
		`{"type":"apply_patch_call_output","call_id":"c3","status":"completed",` +
		`"output":"hunter2 four"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := strict(responsesDialect{}.read(b))
	if err != nil {
		t.Fatal(err)
	}
	out := append([]string(nil), doc.texts()...)
	for i, s := range out {
		out[i] = strings.ReplaceAll(s, "hunter2", "[CREDENTIAL]")
	}
	if err := doc.apply(b, out); err != nil {
		t.Fatal(err)
	}
	got, _ := b.value("input")
	if strings.Contains(string(got), "hunter2") || strings.Count(string(got), "[CREDENTIAL]") != 4 {
		t.Errorf("input after the rewrite: %s", got)
	}
}

func TestEveryTextTheTranslationKeepsIsFiltered(t *testing.T) {
	// The filters and the translation each walk the body. Text only the
	// translation reads would reach a fallback model unfiltered.
	for _, tc := range []struct {
		name string
		d    dialect
		sh   shape
		body string
	}{
		{"responses", responsesDialect{}, responsesShape{}, `{"model":"m",` +
			`"instructions":"hunter2","input":[{"type":"message","role":"user","content":[` +
			`{"type":"input_text","text":"hunter2"},` +
			`{"type":"input_file","filename":"hunter2.txt","file_data":"data:text/plain;base64,aHVudGVyMiBpbiBhIGZpbGU="},` +
			`{"type":"input_file","filename":"notes.md","file_data":"data:text/markdown,hunter2 inline"}]},` +
			`{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"hunter2"}]},` +
			`{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},` +
			`{"type":"function_call_output","call_id":"c1","output":"hunter2"}]}`},
		{"anthropic", anthropicDialect{}, anthropicShape{}, `{"model":"m","max_tokens":64,` +
			`"system":"hunter2","messages":[{"role":"user","content":[` +
			`{"type":"text","text":"hunter2"},` +
			`{"type":"document","title":"hunter2","source":{"type":"text","media_type":"text/plain","data":"hunter2"}},` +
			`{"type":"document","source":{"type":"content","content":[{"type":"text","text":"hunter2"}]}},` +
			`{"type":"search_result","title":"hunter2","source":"https://example.com",` +
			`"content":[{"type":"text","text":"hunter2"}]}]},` +
			`{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"f","input":{}}]},` +
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1",` +
			`"content":[{"type":"text","text":"hunter2"}]}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			translate := func(raw []byte) string {
				t.Helper()
				out, _, err := tc.sh.decodeBody(raw)
				if err != nil {
					t.Fatal(err)
				}
				return string(out.encode())
			}
			if got := translate([]byte(tc.body)); strings.Count(got, "hunter2") < 6 {
				t.Fatalf("the translation lost text it should keep: %s", got)
			}
			b, err := parseBody([]byte(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			doc, err := strict(tc.d.read(b))
			if err != nil {
				t.Fatal(err)
			}
			out := append([]string(nil), doc.texts()...)
			for i, s := range out {
				out[i] = strings.ReplaceAll(s, "hunter2", "[CREDENTIAL]")
			}
			if err := doc.apply(b, out); err != nil {
				t.Fatal(err)
			}
			if got := translate(b.encode()); strings.Contains(got, "hunter2") {
				t.Errorf("text no filter saw reaches the model: %s", got)
			}
		})
	}
}

func TestPromptVariablesAreFiltered(t *testing.T) {
	// OpenAI fills a stored prompt with these, so the model reads them.
	b, err := parseBody([]byte(`{"model":"m","input":"what is it?",` +
		`"prompt":{"id":"pmpt_1","version":"2","variables":{"plain":"hunter2",` +
		`"part":{"type":"input_text","text":"hunter2"},` +
		`"file":{"type":"input_file","filename":"a.txt","file_data":"data:text/plain,hunter2"},` +
		`"count":3}}}`))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := strict(responsesDialect{}.read(b))
	if err != nil {
		t.Fatal(err)
	}
	out := append([]string(nil), doc.texts()...)
	for i, s := range out {
		out[i] = strings.ReplaceAll(s, "hunter2", "[CREDENTIAL]")
	}
	if err := doc.apply(b, out); err != nil {
		t.Fatal(err)
	}
	got, _ := b.value("prompt")
	if strings.Contains(string(got), "hunter2") || strings.Count(string(got), "[CREDENTIAL]") != 3 {
		t.Errorf("prompt after the rewrite: %s", got)
	}

	for _, body := range []string{
		`{"model":"m","prompt":{"id":"p","variables":{"x":["hunter2"]}}}`,
		`{"model":"m","prompt":{"id":"p","variables":{"x":{"type":"new_part","text":"hunter2"}}}}`,
		`{"model":"m","prompt":{"id":"p","Variables":{"x":"hunter2"}}}`,
		`{"model":"m","prompt":"hunter2"}`,
	} {
		b, err := parseBody([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := strict((responsesDialect{}).read(b)); err == nil {
			t.Errorf("a filter could read %s", body)
		}
	}
}

func TestARewriteOfAnInlineFileKeepsItsEncoding(t *testing.T) {
	b, err := parseBody([]byte(`{"model":"m","input":[{"type":"message","role":"user","content":[` +
		`{"type":"input_file","filename":"a.txt","file_data":"data:text/plain;base64,aHVudGVyMg=="},` +
		`{"type":"input_file","filename":"b.txt","file_data":"data:text/plain,hunter2"},` +
		`{"type":"input_file","filename":"c.pdf","file_data":"data:application/pdf;base64,aHVudGVyMg=="}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := strict(responsesDialect{}.read(b))
	if err != nil {
		t.Fatal(err)
	}
	out := append([]string(nil), doc.texts()...)
	for i, s := range out {
		out[i] = strings.ReplaceAll(s, "hunter2", "secret")
	}
	if err := doc.apply(b, out); err != nil {
		t.Fatal(err)
	}
	got, _ := b.value("input")
	for _, want := range []string{
		`"data:text/plain;base64,c2VjcmV0"`,
		`"data:text/plain,secret"`,
		// A file no model but OpenAI's can read is left as it came.
		`"data:application/pdf;base64,aHVudGVyMg=="`,
	} {
		if !strings.Contains(string(got), want) {
			t.Errorf("input after the rewrite is missing %s: %s", want, got)
		}
	}
}

func TestARewriteOfABodyWithAKeyTwiceKeepsOnlyTheFilteredOne(t *testing.T) {
	// The filters read the last copy of a duplicate key. A provider reading
	// the first would get unfiltered text, so such a body is re-encoded.
	b, err := parseBody([]byte(`{"model":"m","messages":[{"role":"user",` +
		`"content":"hunter2 one","content":"hunter2 two"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := strict(anthropicDialect{}.read(b))
	if err != nil {
		t.Fatal(err)
	}
	out := append([]string(nil), doc.texts()...)
	for i, s := range out {
		out[i] = strings.ReplaceAll(s, "hunter2", "[CREDENTIAL]")
	}
	if err := doc.apply(b, out); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.value("messages"); strings.Contains(string(got), "hunter2") {
		t.Errorf("unfiltered text survived the rewrite: %s", got)
	}
}

func TestAKeyInOtherCaseCannotCarryTextPastAFilter(t *testing.T) {
	// The filters look up "content" exactly, but the translation also reads
	// "Content", which would pass unfiltered.
	for _, tc := range []struct{ provider, path, body string }{
		{"anthropic", "/v1/messages", `{"model":"ha","max_tokens":64,` +
			`"messages":[{"role":"user","Content":"hunter2"}]}`},
		{"anthropic", "/v1/messages", `{"model":"ha","max_tokens":64,` +
			`"messages":[{"role":"user","content":[{"Type":"text","Text":"hunter2"}]}]}`},
		{"anthropic", "/v1/messages", `{"model":"ha","max_tokens":64,"System":"hunter2",` +
			`"messages":[{"role":"user","content":"hi"}]}`},
		{"anthropic", "/v1/messages", `{"model":"ha","max_tokens":64,"messages":[{"role":"user",` +
			`"content":[{"type":"tool_result","tool_use_id":"t1","Content":"hunter2"}]}]}`},
		{"openai", "/v1/responses", `{"model":"ha","Input":"hunter2"}`},
		{"openai", "/v1/responses", `{"model":"ha","input":[{"type":"message","role":"user",` +
			`"Content":"hunter2"}]}`},
		{"openai", "/v1/responses", `{"model":"ha","input":[{"type":"function_call_output",` +
			`"Type":"message","role":"user","content":"hunter2","call_id":"c1","output":"ok"}]}`},
	} {
		backend := func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/chat/completions" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			jsonBackend(`{"choices":[{"message":{"content":"hi"},"finish_reason":"stop"}],`+
				`"usage":{"prompt_tokens":10,"completion_tokens":5}}`)(w, r)
		}
		h, seen := providerHarness(t, tc.provider, "frontier-model", backend, nil)
		h.withRouters(policy.Route{
			OrgID: "org_1", Router: "ha", Mode: policy.RouteModeFallback,
			Destinations: []string{"keera-frontier", "keera-code"},
		})
		h.src.filters = map[string]policy.Filter{
			"org_1/redact": patternFilter(
				policy.FilterRule{Pattern: `\bhunter2\b`, Replace: "[CREDENTIAL]"}),
		}
		h.src.resolved[testKey].Filters = []string{"redact"}

		resp := h.post(t, tc.path, tc.body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", tc.body, resp.StatusCode)
		}
		for len(seen) > 0 {
			if got := <-seen; strings.Contains(got.body, "hunter2") {
				t.Errorf("%s: %s was sent %s", tc.body, got.path, got.body)
			}
		}
	}
}

func TestNativeMessagesStreamPassesThrough(t *testing.T) {
	events := []string{
		`event: message_start` + "\n" + `data: {"type":"message_start","message":{"id":"msg_1",` +
			`"model":"claude-opus-5","usage":{"input_tokens":10,"cache_read_input_tokens":90,"output_tokens":1}}}`,
		`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":0,` +
			`"content_block":{"type":"thinking","thinking":""}}`,
		`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,` +
			`"delta":{"type":"thinking_delta","thinking":"hm"}}`,
		`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,` +
			`"delta":{"type":"text_delta","text":"hi"}}`,
		`event: message_delta` + "\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},` +
			`"usage":{"output_tokens":20}}`,
		`event: message_stop` + "\n" + `data: {"type":"message_stop"}`,
	}
	backend := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range events {
			_, _ = io.WriteString(w, e+"\n\n")
		}
	}
	h, _ := providerHarness(t, "anthropic", "claude-opus-5", backend, nil)

	resp := h.post(t, "/v1/messages", `{"model":"keera-frontier","max_tokens":64,"stream":true,`+
		`"messages":[{"role":"user","content":"hi"}]}`)
	body, _ := io.ReadAll(resp.Body)
	out := string(body)

	// The thinking block is Anthropic's own and reaches the client untouched.
	if !strings.Contains(out, `"thinking_delta"`) {
		t.Errorf("the thinking block was lost: %s", out)
	}
	if strings.Contains(out, "claude-opus-5") || !strings.Contains(out, `"model":"keera-frontier"`) {
		t.Errorf("the stream names the backend model rather than the alias: %s", out)
	}
	if !strings.Contains(out, "event: message_stop") {
		t.Errorf("the stream was not forwarded to its end: %s", out)
	}

	ev := h.sink.last(t)
	if ev.InputTokens != 100 || ev.CachedInputTokens != 90 || ev.OutputTokens != 20 || ev.Estimated {
		t.Errorf("tokens = %d in (%d cached), %d out, estimated %v; want 100 (90), 20, reported",
			ev.InputTokens, ev.CachedInputTokens, ev.OutputTokens, ev.Estimated)
	}
}

func TestANativeStreamCutShortKeepsItsInputCount(t *testing.T) {
	backend := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"type":"message_start","message":{"model":"m",`+
			`"usage":{"input_tokens":400,"output_tokens":1}}}`+"\n\n")
		for range 3 {
			_, _ = io.WriteString(w, `data: {"type":"content_block_delta","index":0,`+
				`"delta":{"type":"text_delta","text":"x"}}`+"\n\n")
		}
	}
	h, _ := providerHarness(t, "anthropic", "claude-opus-5", backend, nil)

	resp := h.post(t, "/v1/messages", `{"model":"keera-frontier","max_tokens":64,"stream":true,`+
		`"messages":[{"role":"user","content":"hi"}]}`)
	_, _ = io.ReadAll(resp.Body)

	ev := h.sink.last(t)
	if ev.InputTokens != 400 || ev.OutputTokens != 3 || !ev.Estimated {
		t.Errorf("tokens = %d in, %d out, estimated %v; want the exact 400 in, 3 out counted "+
			"from the deltas, and the row marked as an estimate",
			ev.InputTokens, ev.OutputTokens, ev.Estimated)
	}
}

// On the deployment's key, a stream cut before its output count is billed its
// ceiling: the provider may have written on after the cut. One the provider
// ended with an error stopped there, so the streamed estimate stands.
func TestANativeStreamCutShortOnTheDeploymentsKeyIsBilledItsCeiling(t *testing.T) {
	for _, tc := range []struct {
		name, end string
		want      int
	}{
		{"cut", "", 64},
		{"failed", `data: {"type":"error","error":{"type":"overloaded_error","message":"busy"}}` + "\n\n", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, `data: {"type":"message_start","message":{"model":"m",`+
					`"usage":{"input_tokens":400,"output_tokens":1}}}`+"\n\n")
				for range 3 {
					_, _ = io.WriteString(w, `data: {"type":"content_block_delta","index":0,`+
						`"delta":{"type":"text_delta","text":"x"}}`+"\n\n")
				}
				_, _ = io.WriteString(w, tc.end)
			}
			h, _ := providerHarness(t, "anthropic", "claude-opus-5", backend, nil)
			onPlatformKey(h, "keera-frontier")

			resp := h.post(t, "/v1/messages", `{"model":"keera-frontier","max_tokens":64,"stream":true,`+
				`"messages":[{"role":"user","content":"hi"}]}`)
			_, _ = io.ReadAll(resp.Body)

			ev := h.sink.last(t)
			if ev.InputTokens != 400 || ev.OutputTokens != tc.want || !ev.Estimated {
				t.Errorf("tokens = %d in, %d out, estimated %v; want the exact 400 in, %d out, "+
					"marked as an estimate", ev.InputTokens, ev.OutputTokens, ev.Estimated, tc.want)
			}
			if len(ev.Bills) != 1 || ev.Bills[0].OutputTokens != tc.want {
				t.Errorf("bills = %+v, want %d output tokens", ev.Bills, tc.want)
			}
		})
	}
}

func TestANativeStreamDoesNotCountMessageStartAsTheFirstToken(t *testing.T) {
	// Anthropic opens the message, and pings, before the model writes.
	synctest.Test(t, func(t *testing.T) {
		opening := `data: {"type":"message_start","message":{"model":"m",` +
			`"usage":{"input_tokens":4,"output_tokens":1}}}` + "\n\n" +
			`data: {"type":"ping"}` + "\n\n"
		rest := `data: {"type":"content_block_delta","index":0,` +
			`"delta":{"type":"thinking_delta","thinking":"hm"}}` + "\n\n"
		start := time.Now()
		stats, err := pipeNative(io.Discard, func() {}, paused(pause, opening, rest),
			anthropicDialect{}.stream("keera-frontier"), DefaultMaxResponseBytes)
		if err != nil {
			t.Fatal(err)
		}
		if got := stats.firstAt.Sub(start); got < pause {
			t.Errorf("first token after %v, want at least %v: message_start was counted", got, pause)
		}
	})
}

func TestAFallbackFromAnthropicToALocalModelIsTranslated(t *testing.T) {
	backend := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/messages" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		jsonBackend(`{"choices":[{"message":{"content":"hi"},"finish_reason":"stop"}],`+
			`"usage":{"prompt_tokens":10,"completion_tokens":5}}`)(w, r)
	}
	h, seen := providerHarness(t, "anthropic", "claude-opus-5", backend, guarded("obey the org"))
	h.withRouters(policy.Route{
		OrgID: "org_1", Router: "ha", Mode: policy.RouteModeFallback,
		Destinations: []string{"keera-frontier", "keera-code"},
	})

	resp := h.post(t, "/v1/messages",
		`{"model":"ha","max_tokens":1024,"system":"be brief","messages":[{"role":"user","content":"hi"}]}`)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 from the local model: %s", resp.StatusCode, body)
	}
	if first := nextSeen(t, seen); first.path != "/v1/messages" {
		t.Errorf("first attempt went to %s, want Anthropic's own API", first.path)
	}
	second := nextSeen(t, seen)
	if second.path != "/v1/chat/completions" || !strings.Contains(second.body, "obey the org") {
		t.Errorf("the local model was sent %s %s, want a translated body with the guardrail",
			second.path, second.body)
	}
	if !strings.Contains(string(body), `"type":"message"`) {
		t.Errorf("the local answer was not translated back: %s", body)
	}
}

// A router that reads nothing needs no translation, so a body only the
// provider can read still reaches it when every destination is that
// provider's.
func TestARouterThatReadsNothingLeavesANativeRequestUntranslated(t *testing.T) {
	h, seen := providerHarness(t, "openai", "gpt-frontier", jsonBackend(
		`{"id":"resp_2","object":"response","status":"completed","output":[],`+
			`"usage":{"input_tokens":10,"output_tokens":5}}`), nil)
	h.withRouters(policy.Route{
		OrgID: "org_1", Router: "ha", Mode: policy.RouteModeFallback,
		Destinations: []string{"keera-frontier"},
	})

	resp := h.post(t, "/v1/responses", `{"model":"ha","previous_response_id":"resp_1"}`)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", resp.StatusCode, body)
	}
	if got := nextSeen(t, seen); got.path != "/v1/responses" {
		t.Errorf("sent to %s, want OpenAI's own API", got.path)
	}
}

func TestCountTokensIsAnsweredWithoutForwarding(t *testing.T) {
	// Forwarding would send the prompt to Anthropic past its filters.
	h, seen := providerHarness(t, "anthropic", "claude-opus-5", jsonBackend(`{}`), nil)

	resp := h.post(t, "/v1/messages/count_tokens",
		`{"model":"keera-frontier","messages":[{"role":"user","content":"`+strings.Repeat("a", 3000)+`"}]}`)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", resp.StatusCode, body)
	}
	var out struct {
		InputTokens int `json:"input_tokens"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.InputTokens != 1000 {
		t.Errorf("input_tokens = %d, want 1000: %s", out.InputTokens, body)
	}
	if len(seen) != 0 {
		t.Error("count_tokens reached a backend")
	}

	resp = h.post(t, "/v1/messages/count_tokens", `{"model":"nope","messages":[]}`)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status for an unknown model = %d, want 404", resp.StatusCode)
	}
	// As /v1/messages answers: no model is a bad request, not a missing one.
	resp = h.post(t, "/v1/messages/count_tokens", `{"messages":[]}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status without a model = %d, want 400", resp.StatusCode)
	}
}

func TestCountTokensCountsTheGuardrailsSystemPrompt(t *testing.T) {
	// Every request gets the guardrail's prompt, so a count without it is
	// too low and a client would compact too late.
	prompt := strings.Repeat("b", 3000)
	h, _ := providerHarness(t, "anthropic", "claude-opus-5", jsonBackend(`{}`), guarded(prompt))

	resp := h.post(t, "/v1/messages/count_tokens",
		`{"model":"keera-frontier","messages":[{"role":"user","content":"`+strings.Repeat("a", 3000)+`"}]}`)
	body, _ := io.ReadAll(resp.Body)
	var out struct {
		InputTokens int `json:"input_tokens"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.InputTokens != 2000 {
		t.Errorf("input_tokens = %d, want 2000 with the guardrail's prompt: %s", out.InputTokens, body)
	}
}

// A router's prompts are counted along the branch that adds the most, since
// the path is not known until the request is sent.
func TestCountTokensTakesTheLongestWayThroughARouter(t *testing.T) {
	prompt := func(n int, next *policy.Step) *policy.Step {
		return &policy.Step{Kind: policy.StepSystemPrompt, Prompt: strings.Repeat("p", n), Next: next}
	}
	start := prompt(10, &policy.Step{Kind: policy.StepRoute, Branches: map[string]*policy.Step{
		"a": prompt(100, nil),
		"b": prompt(30, prompt(40, nil)),
	}})
	if got := mostPromptBytes(start); got != 110 {
		t.Errorf("mostPromptBytes = %d, want 110", got)
	}
	if got := mostPromptBytes(nil); got != 0 {
		t.Errorf("mostPromptBytes(nil) = %d, want 0", got)
	}
}

func TestRenameModelChangesOnlyTheModelField(t *testing.T) {
	cases := []struct{ in, want string }{
		{`{"id":"1","model":"served","x":1}`, `{"id":"1","model":"alias","x":1}`},
		{`{"model": "served"}`, `{"model": "alias"}`},
		{`{"model":"a\"b"}`, `{"model":"alias"}`},
		{`{"content":"say \"model\":\"x\""}`, `{"content":"say \"model\":\"x\""}`},
		{`{"model":null}`, `{"model":null}`},
		{`{"model":"unterminated`, `{"model":"unterminated`},
		{`data: {"model":"served"}` + "\n\n", `data: {"model":"alias"}` + "\n\n"},
	}
	for _, tc := range cases {
		if got := string(renameModel([]byte(tc.in), "alias")); got != tc.want {
			t.Errorf("renameModel(%s) = %s, want %s", tc.in, got, tc.want)
		}
	}
}

// OpenAI records X-Client-Request-Id, so its support can find a lost request.
// Other backends do not get it.
func TestTheClientsRequestIDGoesOnlyToOpenAI(t *testing.T) {
	h, seen := providerHarness(t, "openai", "gpt-5.5",
		jsonBackend(`{"model":"gpt-5.5","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`), nil)

	for alias, want := range map[string]string{"keera-frontier": "job-12", "keera-code": ""} {
		req, _ := http.NewRequest(http.MethodPost, h.url("/v1/chat/completions"), strings.NewReader(
			`{"model":"`+alias+`","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer "+testKey)
		req.Header.Set("X-Client-Request-Id", "job-12")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if got := nextSeen(t, seen).header.Get("X-Client-Request-Id"); got != want {
			t.Errorf("%s was sent X-Client-Request-Id %q, want %q", alias, got, want)
		}
		// The usage row always keeps both ids.
		ev := h.sink.last(t)
		if ev.RequestID != resp.Header.Get("X-Request-Id") || ev.ClientRequestID != "job-12" {
			t.Errorf("%s: row has ids %q and %q, want %q and job-12", alias,
				ev.RequestID, ev.ClientRequestID, resp.Header.Get("X-Request-Id"))
		}
	}
}

// A block the gateway cannot read is refused rather than forwarded, as the
// model may read text no filter saw.
func TestANativeRequestWithABlockItCannotReadIsRefused(t *testing.T) {
	for _, tc := range []struct {
		d    dialect
		body string
	}{
		{anthropicDialect{}, `{"model":"m","messages":[{"role":"user","content":[` +
			`{"type":"future_block","text":"hunter2"}]}]}`},
		{anthropicDialect{}, `{"model":"m","messages":[{"role":"user","content":[` +
			`{"type":"tool_result","tool_use_id":"t1","content":[{"type":"future_block","text":"hunter2"}]}]}]}`},
		{anthropicDialect{}, `{"model":"m","messages":[{"role":"user","content":[{"text":"hunter2"}]}]}`},
		{responsesDialect{}, `{"model":"m","input":[{"type":"future_item","text":"hunter2"}]}`},
		{responsesDialect{}, `{"model":"m","input":[{"role":"user","content":[` +
			`{"type":"future_part","text":"hunter2"}]}]}`},
		{responsesDialect{}, `{"model":"m","input":[{"type":"function_call_output","call_id":"c1",` +
			`"output":[{"type":"future_part","text":"hunter2"}]}]}`},
	} {
		b, err := parseBody([]byte(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := strict(tc.d.read(b)); err == nil || !strings.Contains(err.Error(), "cannot be read") {
			t.Errorf("%s: err = %v, want it refused", tc.body, err)
		}
	}
}

// Results of the providers' own tools come back from the client, so a forged
// one must not carry text past a filter. Their encrypted parts are left alone.
func TestFiltersReadWhatBuiltInToolsFound(t *testing.T) {
	for _, tc := range []struct {
		d    dialect
		body string
		want int
	}{
		{anthropicDialect{}, `{"model":"m","messages":[{"role":"assistant","content":[` +
			`{"type":"server_tool_use","id":"s1","name":"web_search","input":{"query":"q"}},` +
			`{"type":"web_search_tool_result","tool_use_id":"s1","content":[{"type":"web_search_result",` +
			`"title":"hunter2","url":"https://a.ch","encrypted_content":"hunter2"}]},` +
			`{"type":"code_execution_tool_result","tool_use_id":"s2","content":` +
			`{"type":"code_execution_result","stdout":"hunter2","stderr":"","return_code":0}},` +
			`{"type":"web_fetch_tool_result","tool_use_id":"s3","content":{"type":"web_fetch_result",` +
			`"url":"https://a.ch","content":{"type":"document","source":{"type":"text","data":"hunter2"}}}},` +
			`{"type":"mcp_tool_result","tool_use_id":"s4","content":[{"type":"text","text":"hunter2"}]},` +
			`{"type":"mcp_tool_result","tool_use_id":"s5","content":"hunter2"},` +
			`{"type":"compaction","content":"hunter2"}]}]}`, 6},
		// A fetched PDF is no text: its data and media type are left alone.
		{anthropicDialect{}, `{"model":"m","messages":[{"role":"assistant","content":[` +
			`{"type":"web_fetch_tool_result","tool_use_id":"s1","content":{"type":"web_fetch_result",` +
			`"url":"https://a.ch/hunter2.pdf","content":{"type":"document","title":"hunter2",` +
			`"source":{"type":"base64","media_type":"application/pdf","data":"hunter2"}}}},` +
			`{"type":"web_search_tool_result","tool_use_id":"s2",` +
			`"content":{"type":"web_search_tool_result_error","error_code":"hunter2"}}]}]}`, 2},
		{responsesDialect{}, `{"model":"m","input":[` +
			`{"type":"mcp_call","id":"m1","name":"f","arguments":"{}","output":"hunter2"},` +
			`{"type":"file_search_call","id":"f1","results":[{"file_id":"hunter2","text":"hunter2"}]},` +
			`{"type":"code_interpreter_call","id":"c1","outputs":[{"type":"logs","logs":"hunter2"}]},` +
			`{"type":"reasoning","id":"r1","encrypted_content":"hunter2","summary":[]}]}`, 3},
	} {
		b, err := parseBody([]byte(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		doc, err := strict(tc.d.read(b))
		if err != nil {
			t.Fatalf("%s: %v", tc.body, err)
		}
		out := append([]string(nil), doc.texts()...)
		for i, s := range out {
			out[i] = strings.ReplaceAll(s, "hunter2", "[CREDENTIAL]")
		}
		if err := doc.apply(b, out); err != nil {
			t.Fatal(err)
		}
		got := string(b.encode())
		if n := strings.Count(got, "[CREDENTIAL]"); n != tc.want {
			t.Errorf("%d texts rewritten, want %d: %s", n, tc.want, got)
		}
	}
}

// A token count is an estimate, so a block it cannot read is skipped.
func TestCountTokensSkipsABlockItCannotRead(t *testing.T) {
	b, err := parseBody([]byte(`{"model":"m","messages":[{"role":"user","content":[` +
		`{"type":"future_block"},{"type":"text","text":"hi"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := anthropicDialect{}.read(b)
	if err != nil || !slices.Equal(doc.texts(), []string{"hi"}) {
		t.Errorf("texts = %v, %v; want the text alone", doc, err)
	}
}

// A gate that reads images is shown those a Messages request carries, a tool's
// among them. A file id only Anthropic can open is left out.
func TestFiltersCollectTheImagesOfAMessagesRequest(t *testing.T) {
	b, err := parseBody([]byte(`{"model":"m","messages":[{"role":"user","content":[` +
		`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBOR"}},` +
		`{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}},` +
		`{"type":"image","source":{"type":"file","file_id":"file_1"}},` +
		`{"type":"tool_result","tool_use_id":"t1","content":[` +
		`{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"/9j"}}]}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := strict(anthropicDialect{}.read(b))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"data:image/png;base64,iVBOR", "https://example.com/a.png",
		"data:image/jpeg;base64,/9j",
	}
	if got := doc.images(); !slices.Equal(got, want) {
		t.Errorf("images = %q, want %q", got, want)
	}
}

func TestFiltersCollectTheImagesOfAResponsesRequest(t *testing.T) {
	b, err := parseBody([]byte(`{"model":"m","input":[{"role":"user","content":[` +
		`{"type":"input_text","text":"what is this?"},` +
		`{"type":"input_image","image_url":"data:image/png;base64,iVBOR"},` +
		`{"type":"input_image","file_id":"file_1"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := strict(responsesDialect{}.read(b))
	if err != nil {
		t.Fatal(err)
	}
	if got := doc.images(); !slices.Equal(got, []string{"data:image/png;base64,iVBOR"}) {
		t.Errorf("images = %q, want the inline image only", got)
	}
}

// A route step may translate the body to read it, then send it only to the
// client's own API. The translation is then dropped, so the request is sized,
// filtered and billed as it is sent.
func TestATranslationNoDestinationGetsIsDropped(t *testing.T) {
	native, err := parseBody([]byte(`{"model":"m","max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	translated, err := parseBody([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	anthropic := policy.Model{Alias: "keera-frontier", Provider: "anthropic"}
	local := policy.Model{Alias: "keera-code"}
	for _, tc := range []struct {
		name  string
		chain []policy.Model
		want  *body
	}{
		{"every destination native", []policy.Model{anthropic}, nil},
		{"one translated", []policy.Model{anthropic, local}, translated},
	} {
		c := &call{surf: messagesSurface, native: native, chain: tc.chain}
		b, ok := (&Server{}).useNative(c, translated)
		if !ok || b != tc.want {
			t.Errorf("%s: body = %p, ok %v; want %p", tc.name, b, ok, tc.want)
		}
	}
}
