package gateway

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bespinian/keera-gateway/internal/policy"
)

// Google serves its decision models, Gemini Decision, on its own Decisions
// API rather than on System One. The questions and answers are the same; the
// rest of the request and the usage record are not. The gateway speaks System
// One everywhere and translates at this edge. See
// https://aistudio.google.com/docs/decisions-api.

// googleProvider is the provider whose decision models take the Decisions API.
const googleProvider = "google"

// googleDecisionPath is the Decisions API, under the provider's v1beta.
const googleDecisionPath = "/decisions"

// decisionOutbound is a System One request as m's backend takes it.
func decisionOutbound(m policy.Model, systemOne []byte) (outbound, error) {
	if m.Provider != googleProvider {
		return outbound{path: decisionPath, payload: systemOne}, nil
	}
	payload, err := googleDecisionRequest(systemOne)
	return outbound{path: googleDecisionPath, payload: payload, auth: googleAuth}, err
}

// systemOneAnswer is a successful answer of m's backend as System One's.
func systemOneAnswer(m policy.Model, raw []byte) ([]byte, error) {
	if m.Provider != googleProvider {
		return raw, nil
	}
	return systemOneFromGoogle(raw, m.BackendModel)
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

// googleAuth sends the key as the Decisions API documents it. Google's
// OpenAI-compatible API takes a bearer token, this one its own header.
func googleAuth(h http.Header, credential string) {
	setCredential(h, "X-Goog-Api-Key", credential)
}

// googleDecisionRequest turns a System One request into a Decisions API one.
// Fields only laya-serve or Ollama read, such as max_len and keep_alive, are
// left out: Google refuses what it does not know.
func googleDecisionRequest(systemOne []byte) ([]byte, error) {
	var in struct {
		Model     string                     `json:"model"`
		State     json.RawMessage            `json:"state"`
		Images    []string                   `json:"images"`
		Questions map[string]json.RawMessage `json:"questions"`
	}
	if err := json.Unmarshal(systemOne, &in); err != nil {
		return nil, fmt.Errorf("the decision request could not be read: %w", err)
	}
	questions := make(map[string]any, len(in.Questions))
	for name, raw := range in.Questions {
		q, err := googleQuestion(raw)
		if err != nil {
			return nil, fmt.Errorf("the question '%s' %w", name, err)
		}
		questions[name] = q
	}
	var input any = systemOneText(in.State)
	if len(in.Images) > 0 {
		parts := []any{map[string]any{"type": "text", "text": input}}
		for i, data := range in.Images {
			part, err := googleMedia(data)
			if err != nil {
				return nil, fmt.Errorf("image %d in 'images' %w", i+1, err)
			}
			parts = append(parts, part)
		}
		input = parts
	}
	return json.Marshal(map[string]any{"model": in.Model, "input": input, "questions": questions})
}

// googleQuestion is one System One question as the Decisions API asks it.
// Its instructions are text only, and a yes-or-no question names what true
// and false mean differently.
func googleQuestion(raw json.RawMessage) (map[string]any, error) {
	var q struct {
		Type         string          `json:"type"`
		Instructions json.RawMessage `json:"instructions"`
		Criteria     json.RawMessage `json:"criteria"`
	}
	if err := json.Unmarshal(raw, &q); err != nil {
		return nil, errors.New("is not an object with a type, instructions and criteria")
	}
	out := map[string]any{"type": q.Type, "instructions": systemOneText(q.Instructions)}
	if len(q.Criteria) == 0 || string(q.Criteria) == "null" {
		return out, nil
	}
	switch q.Type {
	case "noul":
		var c map[string]string
		if err := json.Unmarshal(q.Criteria, &c); err != nil {
			return nil, errors.New("has criteria other than 'true' and 'false' descriptions")
		}
		renamed := map[string]string{}
		for from, to := range map[string]string{"true": "true_description", "false": "false_description"} {
			if v, ok := c[from]; ok {
				renamed[to] = v
			}
		}
		out["criteria"] = renamed
	case "choice":
		// System One takes null for an option known by its key alone; Google
		// wants a description for each.
		var c map[string]*string
		if err := json.Unmarshal(q.Criteria, &c); err != nil {
			return nil, errors.New("has criteria that are not options mapped to descriptions")
		}
		described := make(map[string]string, len(c))
		for key, desc := range c {
			described[key] = key
			if desc != nil {
				described[key] = *desc
			}
		}
		out["criteria"] = described
	default:
		out["criteria"] = q.Criteria
	}
	return out, nil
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

// googleMedia is one of System One's base64 images as a Decisions API block.
// Google wants the real media type, which the bytes tell. Ollama's audio
// models take WAV in the same list.
func googleMedia(data string) (map[string]string, error) {
	mediaType := sniffBase64(data)
	switch {
	case strings.HasPrefix(mediaType, "image/"):
		return map[string]string{"type": "image", "data": data, "mime_type": mediaType}, nil
	case mediaType == "audio/wave":
		return map[string]string{"type": "audio", "data": data, "mime_type": "audio/wav"}, nil
	}
	return nil, errors.New("is neither an image nor WAV audio")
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

// systemOneFromGoogle turns a Decisions API answer into System One's. The
// answers are alike; Google counts tokens under other names and names no
// model.
func systemOneFromGoogle(raw []byte, model string) ([]byte, error) {
	var g struct {
		Answers json.RawMessage `json:"answers"`
		Usage   struct {
			Input  int `json:"total_input_tokens"`
			Output int `json:"total_output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &g); err != nil || len(g.Answers) == 0 {
		return nil, errors.New("its answer is not a decision")
	}
	return json.Marshal(map[string]any{
		"model":   model,
		"answers": g.Answers,
		"usage":   map[string]int{"input_tokens": g.Usage.Input, "output_tokens": g.Usage.Output},
	})
}
