package gateway

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"

	"github.com/bespinian/keera-gateway/internal/policy"
)

// A decision model is a classifier, such as Laya behind laya-serve. Given a
// text and a typed question, it returns a probability for each answer and
// writes no text. Clients call it on OpenAI's Decisions API (see
// decision_openai.go); route steps and gates ask it here.
//
// It is called on /systemone, shared by laya-serve, TypeSafe Jev, Ollama and
// vLLM, or on OpenAI's or Google's own API (see decision_openai.go and
// decision_google.go). For a route step or a gate, its answer is turned into
// a chat completion with the probabilities as first-token logprobs, so it
// reads like any other model's decision.

const decisionPath = "/systemone"

// decisionOutbound is a System One request as m's backend takes it.
func decisionOutbound(m policy.Model, systemOne []byte) (outbound, error) {
	switch m.Provider {
	case openAIProvider:
		payload, err := openAIDecisionRequest(systemOne)
		return outbound{path: openAIDecisionPath, payload: payload}, err
	case googleProvider:
		payload, err := googleDecisionRequest(systemOne)
		return outbound{path: googleDecisionPath, payload: payload, auth: googleAuth}, err
	}
	return outbound{path: decisionPath, payload: systemOne}, nil
}

// systemOneAnswer is a successful answer of m's backend as System One's.
func systemOneAnswer(m policy.Model, raw []byte) ([]byte, error) {
	switch m.Provider {
	case openAIProvider:
		return systemOneFromOpenAI(raw)
	case googleProvider:
		return systemOneFromGoogle(raw, m.BackendModel)
	}
	return raw, nil
}

// systemOneRequest is the part of a System One request that OpenAI's and
// Google's APIs take, in their own words.
type systemOneRequest struct {
	Model     string                     `json:"model"`
	State     json.RawMessage            `json:"state"`
	Images    []string                   `json:"images"`
	Questions map[string]json.RawMessage `json:"questions"`
}

func readSystemOne(raw []byte) (systemOneRequest, error) {
	var in systemOneRequest
	if err := json.Unmarshal(raw, &in); err != nil {
		return in, fmt.Errorf("the decision request could not be read: %w", err)
	}
	return in, nil
}

// systemOneText is a System One value as text: a string as it is, and an
// object or array as its JSON, which is how System One reads one.
func systemOneText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return strings.TrimSpace(string(raw))
}

// sniffBase64 is the media type of base64 data, read from its first bytes.
func sniffBase64(data string) string {
	// 684 characters are 513 bytes, and the sniffer reads 512.
	head := data[:min(len(data), 684)]
	raw, err := base64.StdEncoding.DecodeString(head)
	if err != nil {
		raw, err = base64.StdEncoding.DecodeString(head[:len(head)/4*4])
	}
	if err != nil || len(raw) == 0 {
		return ""
	}
	return http.DetectContentType(raw)
}

// decisionChat is a successful answer of m's backend as a chat completion,
// for a route step, a gate or a check.
func decisionChat(m policy.Model, raw []byte, q decisionQuestion) ([]byte, error) {
	answer, err := systemOneAnswer(m, raw)
	if err != nil {
		return nil, err
	}
	return chatFromDecision(answer, q)
}

// decisionID names the one question a request asks.
const decisionID = "decision"

type decisionQuestion struct {
	// Type is set by decisionBody: every question is a choice.
	Type         string            `json:"type"`
	Instructions string            `json:"instructions"`
	Criteria     map[string]string `json:"criteria,omitempty"`
	// refuses is the label that refuses, on a gate's question.
	refuses string
}

// text is all the question's words, to measure what the model is sent.
func (q decisionQuestion) text() string {
	parts := []string{q.Instructions}
	for _, c := range q.Criteria {
		parts = append(parts, c)
	}
	return strings.Join(parts, "\n")
}

// gateDecision turns a gate's instruction into a choice between refusing (A)
// and allowing (B). Laya's yes-or-no type is not used, since its true and
// false labels can outweigh the text (laya issue #156). Lines starting 'yes:'
// and 'no:' say what each answer means; the rest is the question.
func gateDecision(prompt string) decisionQuestion {
	q := decisionQuestion{
		refuses:  "A",
		Criteria: map[string]string{"A": "yes, refuse this request", "B": "no, allow this request"},
	}
	var question []string
	for line := range strings.SplitSeq(prompt, "\n") {
		label, text, ok := strings.Cut(line, ":")
		label = strings.ToLower(strings.TrimSpace(label))
		key := map[string]string{"yes": "A", "no": "B"}[label]
		if ok && key != "" {
			q.Criteria[key] = label + ", " + strings.TrimSpace(text)
			continue
		}
		question = append(question, line)
	}
	q.Instructions = strings.TrimSpace(strings.Join(question, "\n"))
	return q
}

// routeQuestion turns a route step's instruction into a choice between
// lettered destinations, each named by its alias and described by its model's
// description, as a chat model is offered them. An instruction may name a
// model, and the alias is how.
func (s *Server) routeQuestion(orgID, prompt string, offered []string) decisionQuestion {
	q := decisionQuestion{
		Instructions: strings.TrimSpace(prompt),
		Criteria:     make(map[string]string, len(offered)),
	}
	for i, alias := range offered {
		about := alias
		if m, _ := s.src.Model(orgID, alias); m.Description != "" {
			about += " (" + m.Description + ")"
		}
		q.Criteria[string(choiceLetters[i])] = about
	}
	return q
}

func decisionRequest(m policy.Model, q decisionQuestion, input []byte) ([]byte, error) {
	return json.Marshal(decisionBody(m, q, json.RawMessage(input)))
}

// decisionBody is decisionRequest unencoded, for a model check.
func decisionBody(m policy.Model, q decisionQuestion, state any) map[string]any {
	q.Type = "choice"
	body := map[string]any{
		"state":     state,
		"questions": map[string]decisionQuestion{decisionID: q},
	}
	if m.BackendModel != "" {
		body["model"] = m.BackendModel
	}
	// Without max_len, the server would cut a long request short and decide on
	// part of it, which a gate must never do. Half is room for the question.
	if m.MaxContext > 0 {
		body["max_len"] = m.MaxContext
		body["head_max_len"] = m.MaxContext / 2
	}
	return body
}

type decisionReply struct {
	Model   string `json:"model"`
	Answers map[string]struct {
		Type          string             `json:"type"`
		Choice        string             `json:"choice"`
		Probabilities map[string]float64 `json:"probabilities"`
	} `json:"answers"`
	Usage struct {
		InputTokens  int64 `json:"input_tokens"`
		OutputTokens int64 `json:"output_tokens"`
		// InputDetails is what OpenAI read from its prompt cache and wrote to
		// it; a cache write costs more than input. See systemOneFromOpenAI.
		InputDetails struct {
			CachedTokens     int64 `json:"cached_tokens"`
			CacheWriteTokens int64 `json:"cache_write_tokens"`
		} `json:"input_tokens_details"`
	} `json:"usage"`
}

// chatFromDecision turns a /systemone answer into a chat completion: the answer
// as content and the probabilities as first-token logprobs. A gate refuses
// when its refusing label is more likely than not, matching what the logprobs
// decide.
func chatFromDecision(raw []byte, q decisionQuestion) ([]byte, error) {
	var r decisionReply
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("its answer is not a decision: %w", err)
	}
	a, ok := r.Answers[decisionID]
	if !ok {
		return nil, errors.New("its answer has no decision in it")
	}

	if _, ok := q.Criteria[a.Choice]; !ok {
		return nil, fmt.Errorf("it chose %q, which it was not offered", a.Choice)
	}
	dist, content := a.Probabilities, a.Choice
	if q.refuses != "" {
		refuse := a.Probabilities[q.refuses]
		dist = map[string]float64{"ALLOW": 1 - refuse, filterRefusalToken: refuse}
		content = "ALLOW"
		if refuse > 0.5 {
			content = fmt.Sprintf("%s: the decision model judged it to be what this gate "+
				"refuses (%.0f%% sure)", filterRefusalToken, refuse*100)
		}
	}

	type logprob struct {
		Token   string  `json:"token"`
		Logprob float64 `json:"logprob"`
	}
	top := make([]logprob, 0, len(dist))
	for token, p := range dist {
		// A probability rounded to 0 has no logarithm.
		top = append(top, logprob{token, math.Log(max(p, 1e-9))})
	}
	word, _, _ := strings.Cut(content, ":")
	first := map[string]any{
		"token": word, "logprob": math.Log(max(dist[word], 1e-9)),
		"top_logprobs": top,
	}
	return json.Marshal(map[string]any{
		"object": "chat.completion",
		"model":  r.Model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       map[string]string{"role": "assistant", "content": content},
			"finish_reason": "stop",
			"logprobs":      map[string]any{"content": []any{first}},
		}},
		"usage": map[string]any{
			"prompt_tokens":         r.Usage.InputTokens,
			"completion_tokens":     r.Usage.OutputTokens,
			"total_tokens":          r.Usage.InputTokens + r.Usage.OutputTokens,
			"prompt_tokens_details": r.Usage.InputDetails,
		},
	})
}
