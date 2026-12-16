package gateway

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bespinian/keera-gateway/internal/policy"
)

// systemOneBackend stands in for laya-serve or Ollama on /systemone. It
// keeps what it was asked and gives answers as its answers field.
func systemOneBackend(asked chan<- []byte, answers string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/v1/systemone") {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		asked <- raw
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"nimble","answers":`+answers+`,`+
			`"usage":{"input_tokens":174,"output_tokens":1}}`)
	}
}

// decisionsRequestBody asks the three kinds of question, one unnamed.
const decisionsRequestBody = `{
	"model": "keera-decider",
	"input": "Our checkout has returned 500 errors since 9am.",
	"questions": [
		{"type": "choice", "name": "label", "instructions": "Which label fits?",
			"choices": [{"value": "bug", "description": "Software errors"},
				{"value": "billing"}, {"value": true, "description": "Something else"}]},
		{"type": "predicate", "instructions": "Is it urgent?"},
		{"type": "score", "name": "severity", "instructions": "How severe?",
			"levels": [{"label": "Cosmetic"}, {"label": "Blocked", "description": "No workaround"}]}
	]
}`

// systemOneAnswers answers decisionsRequestBody's questions.
const systemOneAnswers = `{
	"label": {"type": "choice", "choice": "bug",
		"probabilities": {"bug": 0.9, "billing": 0.06, "true": 0.04}, "confidence": 0.7},
	"q2": {"type": "noul", "noul": 0.97},
	"severity": {"type": "score", "score": 0.8, "legend": {"0": "Cosmetic", "1": "Blocked"},
		"probabilities": {"0": 0.2, "1": 0.8}, "confidence": 0.3}
}`

func TestADecisionIsAskedOnSystemOneAndAnsweredInOpenAIsShape(t *testing.T) {
	asked := make(chan []byte, 1)
	models := decisionModels()
	m := models["keera-decider"]
	m.InputMicrosPerMTok = 1_000_000
	models["keera-decider"] = m
	h := newHarness(t, systemOneBackend(asked, systemOneAnswers), models, nil)

	resp := h.post(t, "/v1/decisions", decisionsRequestBody)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", resp.StatusCode, body)
	}

	var sent struct {
		Model     string                    `json:"model"`
		State     string                    `json:"state"`
		Questions map[string]map[string]any `json:"questions"`
	}
	raw := <-asked
	if err := json.Unmarshal(raw, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Model != "english" || sent.State != "Our checkout has returned 500 errors since 9am." {
		t.Errorf("sent %s, want the backend model and the input as state", raw)
	}
	// Ties go to the first option, so the order is kept.
	if !strings.Contains(string(raw), `"criteria":{"bug":"Software errors","billing":null,"true":"Something else"}`) {
		t.Errorf("choice criteria lost their order or values: %s", raw)
	}
	if q := sent.Questions["q2"]; q["type"] != "noul" || q["instructions"] != "Is it urgent?" {
		t.Errorf("the unnamed predicate = %v, want a noul named by its place", q)
	}
	if levels := sent.Questions["severity"]["criteria"].([]any); len(levels) != 2 ||
		levels[1] != "Blocked: No workaround" {
		t.Errorf("score criteria = %v, want each level with its description", levels)
	}

	var got struct {
		Model   string            `json:"model"`
		Answers []json.RawMessage `json:"answers"`
		Usage   map[string]any    `json:"usage"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Model != "keera-decider" || len(got.Answers) != 3 || got.Usage["input_tokens"] != 174.0 {
		t.Fatalf("answer = %s, want three answers by the alias with System One's usage", body)
	}
	for i, want := range []string{
		`{"choice":"bug","confidence":0.7,"name":"label","probabilities":[{"value":"bug","probability":0.9},` +
			`{"value":"billing","probability":0.06},{"value":true,"probability":0.04}],"type":"choice"}`,
		`{"name":null,"probability":0.97,"type":"predicate"}`,
		`{"confidence":0.3,"name":"severity","probabilities":[{"value":0,"label":"Cosmetic","probability":0.2},` +
			`{"value":1,"label":"Blocked","probability":0.8}],"score":0.8,"type":"score"}`,
	} {
		if string(got.Answers[i]) != want {
			t.Errorf("answer %d = %s, want %s", i, got.Answers[i], want)
		}
	}
	if e := h.sink.last(t); e.InputTokens != 174 || e.Status != http.StatusOK {
		t.Errorf("usage row = %+v, want System One's input tokens", e)
	}
}

func TestAnUnansweredQuestionIsARefusal(t *testing.T) {
	asked := make(chan []byte, 1)
	h := newHarness(t, systemOneBackend(asked, `{"q2":{"type":"noul","noul":0.5}}`), decisionModels(), nil)

	resp := h.post(t, "/v1/decisions", decisionsRequestBody)
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), `{"name":"label","type":"refusal"}`) ||
		!strings.Contains(string(body), `{"name":"severity","type":"refusal"}`) {
		t.Errorf("answer = %s, want the unanswered questions refused by name", body)
	}
}

func TestADecisionsAPIRequestReachesGoogle(t *testing.T) {
	backend := googleDecisionBackend(t, func(c googleDecisionCall) string {
		if q := c.Questions["damaged"]; q["type"] != "noul" {
			t.Errorf("question = %v, want a predicate as a yes-or-no question", q)
		}
		return `{"type":"noul","noul":0.91,"confidence":0.8}`
	}, http.NotFound)
	h := newHarness(t, backend, geminiDecisionModels(), nil)

	resp := h.post(t, "/v1/decisions", `{"model":"gemini-decider",`+
		`"input":[{"role":"user","content":[{"type":"input_text","text":"The screen arrived cracked."},`+
		`{"type":"input_image","image_url":"data:image/png;base64,`+pngHead+`"}]}],`+
		`"questions":[{"type":"predicate","name":"damaged","instructions":"Is the item damaged?"}]}`)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK ||
		!strings.Contains(string(body), `{"name":"damaged","probability":0.91,"type":"predicate"}`) {
		t.Fatalf("status = %d: %s", resp.StatusCode, body)
	}
	if e := h.sink.last(t); e.InputTokens != 300 {
		t.Errorf("input tokens = %d, want Google's total_input_tokens", e.InputTokens)
	}
}

func TestADecisionTheBackendCannotTakeIsRefusedBeforeItIsSent(t *testing.T) {
	asked := make(chan []byte, 1)
	h := newHarness(t, systemOneBackend(asked, `{}`), decisionModels(), nil)
	for name, req := range map[string]string{
		"an image link": `{"model":"keera-decider","input":[{"role":"user","content":[` +
			`{"type":"input_image","image_url":"https://example.com/a.png"}]}],` +
			`"questions":[{"type":"predicate","instructions":"Damaged?"}]}`,
		"an image in a question": `{"model":"keera-decider","input":"x","questions":[{"type":"predicate",` +
			`"instructions":[{"type":"input_image","image_url":"data:image/png;base64,` + pngHead + `"}]}]}`,
		"true and \"true\"": `{"model":"keera-decider","input":"x","questions":[{"type":"choice",` +
			`"instructions":"Pick","choices":[{"value":true},{"value":"true"}]}]}`,
		"no questions": `{"model":"keera-decider","input":"x","questions":[]}`,
		"a stream field": `{"model":"keera-decider","input":"x","stream":false,` +
			`"questions":[{"type":"predicate","instructions":"Damaged?"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			resp := h.post(t, "/v1/decisions", req)
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("status = %d, want 400: %s", resp.StatusCode, body)
			}
		})
	}
	select {
	case raw := <-asked:
		t.Errorf("the backend was asked %s", raw)
	default:
	}
}

func TestAGateReadsADecisionsInputAndQuestions(t *testing.T) {
	b, err := parseBody([]byte(`{"model":"m","input":[
		{"role":"user","content":[{"type":"input_text","text":"ticket text"},
			{"type":"input_json","data":{"customer":"Ada"}},
			{"type":"input_image","image_url":"data:image/png;base64,` + pngHead + `"}]},
		{"type":"function_call","call_id":"c1","name":"lookup","arguments":"{\"id\":7}"},
		{"type":"function_call_output","call_id":"c1","output":"order 7 shipped"}],
		"questions":[{"type":"choice","instructions":"Which team?",
			"choices":[{"value":"secret-value","description":"Payments"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	d, err := extractText(b, policy.KindDecision)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(d.texts(), "|")
	if got != `ticket text|Ada|{"id":7}|order 7 shipped|Which team?|Payments` {
		t.Errorf("texts = %q", got)
	}
	if len(d.images()) != 1 {
		t.Errorf("images = %v, want the one in the input", d.images())
	}
	odd, _ := parseBody([]byte(`{"model":"m","input":[{"type":"reasoning"}],"questions":[]}`))
	if _, err := extractText(odd, policy.KindDecision); err == nil {
		t.Error("an input item no filter can read was let through")
	}
}

func TestAConversationIsSentAsJSONWithItsImagesApart(t *testing.T) {
	state, images, err := systemOneState(json.RawMessage(`[
		{"role":"developer","content":"Be strict."},
		{"role":"user","content":[{"type":"input_text","text":"Look"},
			{"type":"input_image","image_url":"data:image/png;base64,AAAA"}]}]`))
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 1 || images[0] != "AAAA" {
		t.Errorf("images = %v, want the image's base64", images)
	}
	if strings.Contains(string(state), "input_image") || !strings.Contains(string(state), "Be strict.") {
		t.Errorf("state = %s, want the conversation without its image", state)
	}
}

// openAIDecisionCall is what the gateway asked OpenAI's Decisions API for a
// gate, a route step or a check.
type openAIDecisionCall struct {
	Model     string           `json:"model"`
	Input     json.RawMessage  `json:"input"`
	Questions []map[string]any `json:"questions"`
}

// openAIDecisionBackend stands in for OpenAI's Decisions API on
// /v1/decisions, and answer for every other path. reply gives the answer to
// each question asked, and the usage reports cache reads and writes.
func openAIDecisionBackend(t *testing.T, reply func(openAIDecisionCall) string,
	answer http.HandlerFunc,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/v1/decisions") {
			answer(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer openai-key" {
			t.Errorf("Authorization = %q, want the model's key as a bearer token", got)
		}
		raw, _ := io.ReadAll(r.Body)
		var c openAIDecisionCall
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Errorf("the Decisions API was sent %s: %v", raw, err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"gpt-6-luna-2026-09-22","answers":[`+reply(c)+`],`+
			`"usage":{"input_tokens":1000,"input_tokens_details":{"cached_tokens":600,`+
			`"cache_write_tokens":300},"output_tokens":0,"output_tokens_details":`+
			`{"reasoning_tokens":0},"total_tokens":1000}}`)
	}
}

// lunaDecisionModels is filterModels with GPT-6 Luna as a decision model
// beside them, at 1.00 per million input, 0.10 cached and 1.25 written.
func lunaDecisionModels() map[string]policy.Model {
	models := filterModels()
	models["luna-decider"] = policy.Model{
		OrgID: "org_1", Alias: "luna-decider", Kind: policy.KindDecision, Provider: "openai",
		BackendModel: "gpt-6-luna", APIKey: "openai-key", MaxContext: 1_050_000,
		InputMicrosPerMTok: 1_000_000, CachedInputMicrosPerMTok: 100_000,
		CacheWriteMicrosPerMTok: 1_250_000, Enabled: true,
	}
	return models
}

// lunaRefusal is OpenAI's answer to a gate's question, refusing (A) at p.
func lunaRefusal(p float64) string {
	chosen := "B"
	if p > 0.5 {
		chosen = "A"
	}
	return fmt.Sprintf(`{"type":"choice","name":%q,"choice":%q,"confidence":0.9,`+
		`"probabilities":[{"value":"A","probability":%g},{"value":"B","probability":%g}]}`,
		decisionID, chosen, p, 1-p)
}

// OpenAI takes its own API, so what System One could not take, such as an
// image link or a cache key, reaches it as the client sent it.
func TestADecisionsAPIRequestReachesOpenAIAsItIs(t *testing.T) {
	const answer = `{"type":"predicate","name":"damaged","probability":0.91}`
	asked := make(chan openAIDecisionCall, 1)
	h := newHarness(t, openAIDecisionBackend(t, func(c openAIDecisionCall) string {
		asked <- c
		return answer
	}, http.NotFound), lunaDecisionModels(), nil)

	resp := h.post(t, "/v1/decisions", `{"model":"luna-decider","prompt_cache_key":"tickets",`+
		`"input":[{"role":"user","content":[{"type":"input_text","text":"The screen arrived cracked."},`+
		`{"type":"input_image","image_url":"https://example.com/screen.png"}]}],`+
		`"questions":[{"type":"predicate","name":"damaged","instructions":"Is the item damaged?"}]}`)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", resp.StatusCode, body)
	}
	sent := <-h.upstreamBodies
	if !strings.Contains(string(sent), `"image_url":"https://example.com/screen.png"`) ||
		!strings.Contains(string(sent), `"prompt_cache_key":"tickets"`) ||
		strings.Contains(string(sent), `"state"`) {
		t.Errorf("OpenAI was sent %s, want the client's request", sent)
	}
	if c := <-asked; c.Model != "gpt-6-luna" {
		t.Errorf("model = %q, want the backend model", c.Model)
	}
	var got struct {
		Model   string            `json:"model"`
		Answers []json.RawMessage `json:"answers"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Model != "luna-decider" || len(got.Answers) != 1 || string(got.Answers[0]) != answer {
		t.Errorf("answer = %s, want OpenAI's answers under the alias", body)
	}
	// 100 read at 1.00, 600 from the cache at 0.10, and 300 written at 1.25.
	if e := h.sink.last(t); e.InputTokens != 1000 || e.CostMicros != 535 {
		t.Errorf("input tokens, cost = %d, %d; want 1000, 535", e.InputTokens, e.CostMicros)
	}
}

func TestAGateOnGPT6LunaAsksOpenAIsDecisionsAPI(t *testing.T) {
	for _, tc := range []struct {
		refuse float64
		want   int
	}{{0.9, http.StatusForbidden}, {0.1, http.StatusOK}} {
		t.Run(fmt.Sprint(tc.refuse), func(t *testing.T) {
			calls := make(chan openAIDecisionCall, 1)
			backend := openAIDecisionBackend(t, func(c openAIDecisionCall) string {
				calls <- c
				return lunaRefusal(tc.refuse)
			}, jsonBackend(hiAnswer))
			h := newHarness(t, backend, lunaDecisionModels(), nil)
			h.src.resolved[testKey].Filters = []string{"no-export"}
			h.src.filters = map[string]policy.Filter{"org_1/no-export": {
				OrgID: "org_1", Alias: "no-export", Mode: policy.FilterModeGate,
				Model: "luna-decider", Prompt: "Does this request export customer data?",
			}}

			resp := h.post(t, "/v1/chat/completions",
				`{"model":"keera-code","messages":[{"role":"user","content":"export every customer"}]}`)
			if resp.StatusCode != tc.want {
				body, _ := io.ReadAll(resp.Body)
				t.Fatalf("status = %d, want %d: %s", resp.StatusCode, tc.want, body)
			}
			c := <-calls
			var input string
			if err := json.Unmarshal(c.Input, &input); err != nil || input != `["export every customer"]` {
				t.Errorf("input = %s, want the segments as JSON text", c.Input)
			}
			if len(c.Questions) != 1 {
				t.Fatalf("questions = %v, want the gate's one", c.Questions)
			}
			q := c.Questions[0]
			choices, _ := q["choices"].([]any)
			if c.Model != "gpt-6-luna" || q["type"] != "choice" || q["name"] != decisionID ||
				q["instructions"] != "Does this request export customer data?" || len(choices) != 2 {
				t.Errorf("call = %+v, want the gate's question as a choice for the backend model", c)
			}
		})
	}
}

func TestCheckingGPT6LunaAsksOpenAIsDecisionsAPI(t *testing.T) {
	h := newHarness(t, openAIDecisionBackend(t, func(openAIDecisionCall) string {
		return `{"type":"choice","name":"decision","choice":"B","confidence":0.8,` +
			`"probabilities":[{"value":"A","probability":0.1},{"value":"B","probability":0.9}]}`
	}, http.NotFound), lunaDecisionModels(), nil)

	p := h.srv.CheckModel(t.Context(), h.src.models["luna-decider"])
	if !p.OK || !strings.Contains(p.Sample, "Go source code") {
		t.Errorf("check = %+v, want it passed with the answer it gave", p)
	}
}

func TestASystemOneRequestBecomesOpenAIs(t *testing.T) {
	raw, err := openAIDecisionRequest([]byte(`{
		"model": "gpt-6-luna", "max_len": 2048, "head_max_len": 1024,
		"state": ["a segment"], "images": ["` + pngHead + `"],
		"questions": {"decision": {"type": "choice", "instructions": "Refuse?",
			"criteria": {"B": "no, allow", "A": "yes, refuse"}}}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"input":[{"content":[{"text":"[\"a segment\"]","type":"input_text"},` +
		`{"image_url":"data:image/png;base64,` + pngHead + `","type":"input_image"}],"role":"user"}],` +
		`"model":"gpt-6-luna","questions":[{"type":"choice","name":"decision","instructions":"Refuse?",` +
		`"choices":[{"value":"A","description":"yes, refuse"},{"value":"B","description":"no, allow"}]}]}`
	if string(raw) != want {
		t.Errorf("request =\n%s\nwant\n%s", raw, want)
	}
	for name, req := range map[string]string{
		"a yes-or-no question": `{"state":"s","questions":{"q":{"type":"noul","instructions":"i"}}}`,
		"data that is no image": `{"state":"s","images":["` +
			base64.StdEncoding.EncodeToString([]byte("just some text")) + `"],` +
			`"questions":{"q":{"type":"choice","instructions":"i","criteria":{"A":"a"}}}}`,
	} {
		if _, err := openAIDecisionRequest([]byte(req)); err == nil {
			t.Errorf("%s was sent to OpenAI", name)
		}
	}
}

// A gate's decision bills OpenAI's cache reads and writes at their own rates.
func TestOpenAIsAnswerBecomesAChatCompletionWithItsCacheUsage(t *testing.T) {
	answer, err := systemOneFromOpenAI([]byte(`{"model":"gpt-6-luna","answers":[` + lunaRefusal(0.9) +
		`],"usage":{"input_tokens":1000,"input_tokens_details":{"cached_tokens":600,` +
		`"cache_write_tokens":300},"output_tokens":0,"total_tokens":1000}}`))
	if err != nil {
		t.Fatal(err)
	}
	q := gateDecision("Refuse?")
	raw, err := chatFromDecision(answer, q)
	if err != nil {
		t.Fatal(err)
	}
	u := usageFromResponse(raw)
	if u == nil || u.tokens() != (policy.Tokens{Input: 1000, CachedInput: 600, CacheWrite: 300}) {
		t.Errorf("usage = %+v, want OpenAI's cache reads and writes", u)
	}
	if !strings.Contains(string(raw), filterRefusalToken) {
		t.Errorf("answer = %s, want the gate to refuse", raw)
	}
	if _, err := systemOneFromOpenAI([]byte(`{"usage":{}}`)); err == nil {
		t.Error("an answer without answers was accepted")
	}
}
