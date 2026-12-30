package gateway

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// keyAnswer is a chat answer of "hi" with usage as the provider wrote it.
func keyAnswer(usage string) string {
	return `{"id":"1","choices":[{"message":{"content":"hi"}}],"usage":` + usage + `}`
}

// onKeyAnswering is a harness whose keera-code is on the deployment's key and
// answers with usage.
func onKeyAnswering(t *testing.T, usage string) *harness {
	t.Helper()
	h := newHarness(t, jsonBackend(keyAnswer(usage)), nil, nil)
	onPlatformKey(h, "keera-code")
	return h
}

const hiRequest = `{"model":"keera-code","max_tokens":100,"messages":[{"role":"user","content":"hunter2"}]}`

func TestAUsageRecordThatIsRightIsBilledAsReported(t *testing.T) {
	h := onKeyAnswering(t, `{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,`+
		`"prompt_tokens_details":{"cached_tokens":2}}`)
	h.post(t, "/v1/chat/completions", hiRequest)

	ev := h.sink.last(t)
	if ev.Estimated || ev.InputTokens != 10 || ev.OutputTokens != 5 || ev.CachedInputTokens != 2 {
		t.Errorf("event = in %d, out %d, cached %d, estimated %v; want 10, 5, 2, as reported",
			ev.InputTokens, ev.OutputTokens, ev.CachedInputTokens, ev.Estimated)
	}
	if got := metricsText(h); strings.Contains(got, "keera_usage_checks_failed_total{") ||
		strings.Contains(got, "keera_usage_unknown_fields_total{") {
		t.Errorf("a right record failed a check:\n%s", got)
	}
}

// logged collects what the server logs, safely across the handler's
// goroutine.
type logged struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logged) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logged) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// logTo sends the harness's server log to a buffer.
func logTo(h *harness) *logged {
	l := &logged{}
	h.srv.log = slog.New(slog.NewTextHandler(l, nil))
	return l
}

// A provider renames its output count: decoding reads it as 0. The bill
// stays as reported; the alert and the log are what a fix starts from.
func TestARenamedOutputCountIsCountedAndLogged(t *testing.T) {
	h := onKeyAnswering(t, `{"prompt_tokens":10,"output_count":5}`)
	log := logTo(h)
	h.post(t, "/v1/chat/completions", hiRequest)

	if ev := h.sink.last(t); ev.Estimated || ev.InputTokens != 10 || ev.OutputTokens != 0 {
		t.Errorf("event = in %d, out %d, estimated %v; want 10 and 0, as reported",
			ev.InputTokens, ev.OutputTokens, ev.Estimated)
	}
	got := metricsText(h)
	for _, want := range []string{
		`keera_usage_checks_failed_total{provider="anthropic",check="missing_field"} 1`,
		`keera_usage_unknown_fields_total{provider="anthropic",field="output_count"} 1`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
	if strings.Contains(got, "keera_usage_estimated_total{") {
		t.Error("the call was counted as an estimate")
	}
	// The raw record is what the usage row is corrected from.
	if !strings.Contains(log.String(), `output_count\":5`) {
		t.Errorf("the log lacks the raw record:\n%s", log.String())
	}
}

func TestImpossibleNumbersAreCountedAndLogged(t *testing.T) {
	big := strings.Repeat("word ", 5000) // 25 KB, about 5000 tokens
	tests := []struct {
		name, usage, request, check string
	}{
		{
			"no output for an answer", `{"prompt_tokens":10,"completion_tokens":0}`,
			hiRequest, checkOutput,
		},
		{
			"no input", `{"prompt_tokens":0,"completion_tokens":5}`,
			hiRequest, checkInput,
		},
		{
			"far less input than was sent", `{"prompt_tokens":10,"completion_tokens":5}`,
			`{"model":"keera-code","max_tokens":100,"messages":[{"role":"user","content":"` + big + `"}]}`,
			checkInput,
		},
		{
			"more cached than input",
			`{"prompt_tokens":10,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":20}}`,
			hiRequest, checkCache,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := onKeyAnswering(t, tc.usage)
			log := logTo(h)
			h.post(t, "/v1/chat/completions", tc.request)

			if ev := h.sink.last(t); ev.Estimated {
				t.Error("the call was billed as an estimate; a failed check only alerts")
			}
			want := `keera_usage_checks_failed_total{provider="anthropic",check="` + tc.check + `"} 1`
			if got := metricsText(h); !strings.Contains(got, want) {
				t.Errorf("metrics lack %s", want)
			}
			if !strings.Contains(log.String(), "check="+tc.check) {
				t.Errorf("the failed check is not logged:\n%s", log.String())
			}
		})
	}
}

func TestAnUnknownFieldIsCountedAndTheCallBilledAsReported(t *testing.T) {
	h := onKeyAnswering(t, `{"prompt_tokens":10,"completion_tokens":5,"reasoning_count":3}`)
	h.post(t, "/v1/chat/completions", hiRequest)

	if ev := h.sink.last(t); ev.Estimated || ev.OutputTokens != 5 {
		t.Errorf("event = out %d, estimated %v; want 5, as reported", ev.OutputTokens, ev.Estimated)
	}
	want := `keera_usage_unknown_fields_total{provider="anthropic",field="reasoning_count"} 1`
	if got := metricsText(h); !strings.Contains(got, want) {
		t.Errorf("metrics lack %s", want)
	}
}

// A total above the parts may be reasoning the parts leave out.
func TestATotalAboveItsPartsIsCounted(t *testing.T) {
	h := onKeyAnswering(t, `{"prompt_tokens":10,"completion_tokens":5,"total_tokens":40}`)
	h.post(t, "/v1/chat/completions", hiRequest)

	if ev := h.sink.last(t); ev.Estimated {
		t.Error("the call was billed as an estimate; a failed check only alerts")
	}
	want := `keera_usage_checks_failed_total{provider="anthropic",check="total_above_parts"} 1`
	if got := metricsText(h); !strings.Contains(got, want) {
		t.Errorf("metrics lack %s", want)
	}
}

func TestTheOrganisationsOwnKeyIsNotChecked(t *testing.T) {
	// A self-hosted plane reports what it likes, and nothing is billed.
	h := newHarness(t, jsonBackend(keyAnswer(`{"prompt_tokens":10,"output_count":5}`)), nil, nil)
	h.post(t, "/v1/chat/completions", hiRequest)

	if ev := h.sink.last(t); ev.Estimated {
		t.Error("a call on the organisation's own key was billed as an estimate")
	}
	if got := metricsText(h); strings.Contains(got, "keera_usage_unknown_fields_total{") {
		t.Errorf("a call on the organisation's own key was checked:\n%s", got)
	}
}

// Anthropic's stream sends the input count in message_start and the output
// count in message_delta. Together they are a whole record.
func TestARecordInPartsIsCheckedWhole(t *testing.T) {
	var u anthropicUsage
	for _, part := range []string{
		`{"input_tokens":10,"cache_read_input_tokens":0,"output_tokens":1}`,
		`{"output_tokens":5,"server_tool_use":{"web_search_requests":0}}`,
	} {
		var p anthropicUsage
		if err := p.UnmarshalJSON([]byte(part)); err != nil {
			t.Fatal(err)
		}
		u.merge(p)
	}
	missing, unknown := u.tokens().seen.against(anthropicUsageFields)
	if len(missing) > 0 || len(unknown) > 0 {
		t.Errorf("missing %v, unknown %v; want none", missing, unknown)
	}

	var cut anthropicUsage
	_ = cut.UnmarshalJSON([]byte(`{"input_tokens":10,"thinking_tokens":40}`))
	missing, unknown = cut.tokens().seen.against(anthropicUsageFields)
	if !slices.Equal(missing, []string{"output_tokens"}) || !slices.Equal(unknown, []string{"thinking_tokens"}) {
		t.Errorf("missing %v, unknown %v; want output_tokens and thinking_tokens", missing, unknown)
	}
}

// A field every record carries would otherwise be logged on every call.
func TestAnUnknownFieldIsLoggedOncePerProvider(t *testing.T) {
	s := &Server{}
	if !s.firstTime("anthropic", "field speed") {
		t.Error("the first time was not first")
	}
	if s.firstTime("anthropic", "field speed") {
		t.Error("the second time was logged again")
	}
	if !s.firstTime("openai", "field speed") {
		t.Error("another provider shares the first one's log")
	}
}

// Real answers from the providers, recorded through a dev gateway on
// 2026-12-30. When a provider changes its format, add the new answer here.
func TestRecordedAnswersPassEveryCheck(t *testing.T) {
	tests := []struct {
		file    string
		usage   func([]byte) *tokenUsage
		fields  usageFields
		in, out int
	}{
		// Adaptive thinking: 49 of the 165 output tokens are thinking.
		{"anthropic_messages.json", anthropicDialect{}.usage, anthropicUsageFields, 26, 165},
		{"anthropic_chat_completions.json", usageFromResponse, chatUsageFields, 10, 14},
	}
	for _, tc := range tests {
		t.Run(tc.file, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", "usage", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			u := tc.usage(raw)
			if u == nil {
				t.Fatal("no usage record read")
			}
			if u.InputTokens != tc.in || u.OutputTokens != tc.out {
				t.Errorf("in %d, out %d; want %d, %d", u.InputTokens, u.OutputTokens, tc.in, tc.out)
			}
			missing, unknown := u.seen.against(tc.fields)
			if len(missing) > 0 || len(unknown) > 0 {
				t.Errorf("missing %v, unknown %v; want none", missing, unknown)
			}
		})
	}
}
