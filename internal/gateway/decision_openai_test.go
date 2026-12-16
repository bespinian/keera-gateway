package gateway

import (
	"encoding/json"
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
	models := geminiDecisionModels()
	h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		// googleDecisionBackend answers under "decision"; this question has
		// its own name.
		rec := &answerRenamer{ResponseWriter: w, from: `"decision"`, to: `"damaged"`}
		backend(rec, r)
	}, models, nil)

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

// answerRenamer rewrites a name in what a handler writes.
type answerRenamer struct {
	http.ResponseWriter
	from, to string
}

func (a *answerRenamer) Write(p []byte) (int, error) {
	_, err := a.ResponseWriter.Write([]byte(strings.Replace(string(p), a.from, a.to, 1)))
	return len(p), err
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
