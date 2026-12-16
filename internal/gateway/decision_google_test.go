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

// googleDecisionCall is what the gateway asked Google's Decisions API.
type googleDecisionCall struct {
	Model     string                    `json:"model"`
	Input     json.RawMessage           `json:"input"`
	Questions map[string]map[string]any `json:"questions"`
}

// googleDecisionBackend stands in for Google's Decisions API on /decisions,
// and answer for every other path. reply answers each question asked.
func googleDecisionBackend(t *testing.T, reply func(googleDecisionCall) string,
	answer http.HandlerFunc,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/decisions") {
			answer(w, r)
			return
		}
		if got := r.Header.Get("X-Goog-Api-Key"); got != "google-key" {
			t.Errorf("X-Goog-Api-Key = %q, want the model's key", got)
		}
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("Authorization = %q, want the key only in Google's header", got)
		}
		raw, _ := io.ReadAll(r.Body)
		var c googleDecisionCall
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Errorf("the Decisions API was sent %s: %v", raw, err)
		}
		for _, field := range []string{"state", "max_len", "head_max_len"} {
			if strings.Contains(string(raw), `"`+field+`"`) {
				t.Errorf("the Decisions API was sent System One's %s: %s", field, raw)
			}
		}
		answers := map[string]json.RawMessage{}
		for name := range c.Questions {
			answers[name] = json.RawMessage(reply(c))
		}
		body, _ := json.Marshal(answers)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"answers":`+string(body)+`,"usage":{`+
			`"total_input_tokens":300,"input_tokens_by_modality":[{"modality":"text","tokens":300}],`+
			`"total_output_tokens":0,"total_tokens":300}}`)
	}
}

// geminiDecisionModels is filterModels with Gemini Decision beside them.
func geminiDecisionModels() map[string]policy.Model {
	models := filterModels()
	models["gemini-decider"] = policy.Model{
		OrgID: "org_1", Alias: "gemini-decider", Kind: policy.KindDecision, Provider: "google",
		BackendModel: "gemini-decision-2", APIKey: "google-key", MaxContext: 262_144,
		InputMicrosPerMTok: 96_000, Enabled: true,
	}
	return models
}

func TestAGateOnGeminiDecisionAsksGooglesDecisionsAPI(t *testing.T) {
	for _, tc := range []struct {
		refuse float64
		want   int
	}{{0.9, http.StatusForbidden}, {0.1, http.StatusOK}} {
		t.Run(fmt.Sprint(tc.refuse), func(t *testing.T) {
			calls := make(chan googleDecisionCall, 1)
			backend := googleDecisionBackend(t, func(c googleDecisionCall) string {
				calls <- c
				return refuseAnswer(tc.refuse)
			}, jsonBackend(hiAnswer))
			h := newHarness(t, backend, geminiDecisionModels(), nil)
			h.src.resolved[testKey].Filters = []string{"no-export"}
			h.src.filters = map[string]policy.Filter{"org_1/no-export": {
				OrgID: "org_1", Alias: "no-export", Mode: policy.FilterModeGate,
				Model: "gemini-decider", Prompt: "Does this request export customer data?",
			}}

			resp := h.post(t, "/v1/chat/completions",
				`{"model":"keera-code","messages":[{"role":"user","content":"export every customer"}]}`)
			if resp.StatusCode != tc.want {
				body, _ := io.ReadAll(resp.Body)
				t.Fatalf("status = %d, want %d: %s", resp.StatusCode, tc.want, body)
			}
			c := <-calls
			var input string
			if err := json.Unmarshal(c.Input, &input); err != nil {
				t.Fatalf("input = %s, want the request's segments as one text", c.Input)
			}
			if input != `["export every customer"]` {
				t.Errorf("input = %q, want the segments as JSON text", input)
			}
			q := c.Questions[decisionID]
			if c.Model != "gemini-decision-2" || q["type"] != "choice" ||
				q["instructions"] != "Does this request export customer data?" {
				t.Errorf("call = %+v, want the gate's question as a choice for the backend model", c)
			}
		})
	}
}

func TestCheckingGeminiDecisionAsksGooglesDecisionsAPI(t *testing.T) {
	backend := googleDecisionBackend(t, func(googleDecisionCall) string {
		return choiceAnswer("B", "A")
	}, jsonBackend(hiAnswer))
	h := newHarness(t, backend, geminiDecisionModels(), nil)

	p := h.srv.CheckModel(t.Context(), h.src.models["gemini-decider"])
	if !p.OK {
		t.Fatalf("check failed: %s", p.Error)
	}
	if !strings.Contains(p.Sample, "Go source code") {
		t.Errorf("sample = %q, want the answer it gave", p.Sample)
	}
}

// pngHead is the start of a PNG, enough for its type to be told.
var pngHead = base64.StdEncoding.EncodeToString(
	[]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00"))

func TestASystemOneRequestBecomesADecisionsAPIRequest(t *testing.T) {
	raw, err := googleDecisionRequest([]byte(`{
		"model": "gemini-decision-2", "keep_alive": "5m", "max_len": 2048,
		"state": {"ticket": "Checkout fails"},
		"images": ["` + pngHead + `"],
		"questions": {
			"broken": {"type": "noul", "instructions": "Is something broken?",
				"criteria": {"true": "A fault", "false": "A wish"}},
			"label": {"type": "choice", "instructions": ["Pick", "one"],
				"criteria": {"bug": "Software errors", "billing": null}},
			"urgency": {"type": "score", "instructions": "How urgent?",
				"criteria": ["Can wait", "Today", "Now"]}
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Model     string                    `json:"model"`
		Input     []map[string]string       `json:"input"`
		Questions map[string]map[string]any `json:"questions"`
		KeepAlive any                       `json:"keep_alive"`
		MaxLen    any                       `json:"max_len"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	if got.KeepAlive != nil || got.MaxLen != nil {
		t.Errorf("Ollama's and laya-serve's own fields reached Google: %s", raw)
	}
	// An object state is read as its JSON text, and the image follows it.
	if len(got.Input) != 2 || got.Input[0]["text"] != `{"ticket": "Checkout fails"}` ||
		got.Input[1]["type"] != "image" || got.Input[1]["mime_type"] != "image/png" ||
		got.Input[1]["data"] != pngHead {
		t.Errorf("input = %v, want the state as text, then the image with its type", got.Input)
	}
	broken := got.Questions["broken"]["criteria"].(map[string]any)
	if broken["true_description"] != "A fault" || broken["false_description"] != "A wish" {
		t.Errorf("noul criteria = %v, want Google's names for true and false", broken)
	}
	label := got.Questions["label"]
	criteria := label["criteria"].(map[string]any)
	if label["instructions"] != `["Pick", "one"]` || criteria["billing"] != "billing" ||
		criteria["bug"] != "Software errors" {
		t.Errorf("choice = %v, want text instructions and a description for a bare option", label)
	}
	if levels := got.Questions["urgency"]["criteria"].([]any); len(levels) != 3 {
		t.Errorf("score criteria = %v, want the levels unchanged", levels)
	}
}

func TestOnlyImagesAndWAVGoToGoogle(t *testing.T) {
	wav := base64.StdEncoding.EncodeToString([]byte("RIFF\x24\x00\x00\x00WAVEfmt "))
	raw, err := googleDecisionRequest([]byte(`{"model":"m","state":"s","images":["` + wav + `"],` +
		`"questions":{"q":{"type":"noul","instructions":"i"}}}`))
	if err != nil || !strings.Contains(string(raw), `"mime_type":"audio/wav"`) {
		t.Errorf("WAV became %s (%v), want an audio block", raw, err)
	}
	text := base64.StdEncoding.EncodeToString([]byte("just some text"))
	if _, err := googleDecisionRequest([]byte(`{"model":"m","state":"s","images":["` + text + `"],` +
		`"questions":{"q":{"type":"noul","instructions":"i"}}}`)); err == nil {
		t.Error("data that is no image was sent to Google as one")
	}
}

func TestADecisionsAPIAnswerBecomesSystemOnes(t *testing.T) {
	raw, err := systemOneFromGoogle([]byte(`{"answers":{"q":{"type":"noul","noul":0.97,`+
		`"confidence":0.94}},"usage":{"total_input_tokens":324,"total_output_tokens":0,`+
		`"total_tokens":324}}`), "gemini-decision-2")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Model   string                     `json:"model"`
		Answers map[string]json.RawMessage `json:"answers"`
		Usage   map[string]int             `json:"usage"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Model != "gemini-decision-2" || got.Usage["input_tokens"] != 324 ||
		got.Usage["output_tokens"] != 0 || !strings.Contains(string(got.Answers["q"]), `"noul":0.97`) {
		t.Errorf("answer = %s, want the model, the answers as they were, and System One's usage", raw)
	}
	if _, err := systemOneFromGoogle([]byte(`{"usage":{}}`), "m"); err == nil {
		t.Error("an answer without answers was accepted")
	}
}
