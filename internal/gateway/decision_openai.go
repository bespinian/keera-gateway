package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/policy"
)

// Clients call a decision model on OpenAI's Decisions API, at /v1/decisions:
// OpenAI's SDKs speak it and vLLM serves it. Decision backends speak System
// One or Google's API, so the request becomes System One here, and the
// answer comes back in OpenAI's shape. See
// https://developers.openai.com/api/reference/resources/decisions/methods/create.

// decisionsSurface is OpenAI's /v1/decisions. Its path is System One's;
// decisionOutbound picks the backend's own.
var decisionsSurface = surface{kind: policy.KindDecision, path: decisionPath, shape: openAIShape{}}

// decisionsRequest is the part of an OpenAI decision request the backends
// read. Prompt-cache options and safety_identifier mean nothing to them.
type decisionsRequest struct {
	Model     string              `json:"model"`
	Input     json.RawMessage     `json:"input"`
	Questions []decisionsQuestion `json:"questions"`
}

type decisionsQuestion struct {
	Type         string          `json:"type"`
	Name         *string         `json:"name"`
	Instructions json.RawMessage `json:"instructions"`
	Choices      []struct {
		Value       json.RawMessage `json:"value"`
		Description *string         `json:"description"`
	} `json:"choices"`
	Levels []struct {
		Label       string  `json:"label"`
		Description *string `json:"description"`
	} `json:"levels"`
}

// decisionsPlan is what System One's questions do not say, kept to put the
// answers back in OpenAI's shape and order.
type decisionsPlan []plannedQuestion

type plannedQuestion struct {
	// key is the question's name in System One.
	key string
	// name is the client's name for it, or null.
	name json.RawMessage
	typ  string
	// options are a choice's keys in System One; values the client's value
	// for each, which may be true or false.
	options []string
	values  []json.RawMessage
	labels  []string
}

// systemOneName is what Ollama's cloud accepts as a question's name.
var systemOneName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)

// decisionsOutbound is a decision request as m's backend takes it, and the
// plan to read its answer.
func decisionsOutbound(m policy.Model, b *body) (outbound, decisionsPlan, error) {
	b.setString("model", m.BackendModel)
	systemOne, plan, err := systemOneFromDecisions(b.encode())
	if err != nil {
		return outbound{}, nil, err
	}
	out, err := decisionOutbound(m, systemOne)
	return out, plan, err
}

// systemOneFromDecisions turns an OpenAI decision request into System One's.
func systemOneFromDecisions(raw []byte) ([]byte, decisionsPlan, error) {
	var in decisionsRequest
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, nil, fmt.Errorf("the request could not be read: %w", err)
	}
	if len(in.Questions) == 0 {
		return nil, nil, errors.New("the 'questions' field needs at least one question")
	}
	state, images, err := systemOneState(in.Input)
	if err != nil {
		return nil, nil, err
	}
	keys := questionKeys(in.Questions)
	plan := make(decisionsPlan, len(in.Questions))
	questions := make([]json.RawMessage, len(in.Questions))
	for i, q := range in.Questions {
		p := plannedQuestion{key: keys[i], name: json.RawMessage("null"), typ: q.Type}
		if q.Name != nil {
			p.name, _ = json.Marshal(*q.Name)
		}
		instructions, err := decisionsText(q.Instructions)
		if err != nil {
			return nil, nil, fmt.Errorf("question %d: %w", i+1, err)
		}
		so := map[string]any{"instructions": instructions}
		switch q.Type {
		case "predicate":
			so["type"] = "noul"
		case "choice":
			so["type"] = "choice"
			criteria := make([]json.RawMessage, len(q.Choices))
			for j, c := range q.Choices {
				key, err := choiceKey(c.Value)
				if err != nil {
					return nil, nil, fmt.Errorf("question %d, choice %d: %w", i+1, j+1, err)
				}
				if slices.Contains(p.options, key) {
					return nil, nil, fmt.Errorf("question %d has the choice %q twice for this "+
						"model, which reads true and \"true\" alike", i+1, key)
				}
				p.options = append(p.options, key)
				p.values = append(p.values, c.Value)
				criteria[j] = json.RawMessage("null")
				if c.Description != nil {
					criteria[j], _ = json.Marshal(*c.Description)
				}
			}
			// In order: ties go to the first option.
			so["criteria"] = orderedObject(p.options, criteria)
		case "score":
			so["type"] = "score"
			criteria := make([]string, len(q.Levels))
			for j, l := range q.Levels {
				p.labels = append(p.labels, l.Label)
				criteria[j] = l.Label
				if l.Description != nil && *l.Description != "" {
					criteria[j] += ": " + *l.Description
				}
			}
			so["criteria"] = criteria
		default:
			return nil, nil, fmt.Errorf("question %d has the type %q; it must be predicate, "+
				"choice or score", i+1, q.Type)
		}
		questions[i], _ = json.Marshal(so)
		plan[i] = p
	}
	out := map[string]any{
		"model": in.Model, "state": state,
		"questions": orderedObject(keys, questions),
	}
	if len(images) > 0 {
		out["images"] = images
	}
	payload, err := json.Marshal(out)
	return payload, plan, err
}

// questionKeys names each question in System One: by the client's name where
// System One takes it, otherwise by its place.
func questionKeys(qs []decisionsQuestion) []string {
	keys := make([]string, len(qs))
	used := map[string]bool{}
	for i, q := range qs {
		if q.Name != nil && systemOneName.MatchString(*q.Name) && !used[*q.Name] {
			keys[i], used[*q.Name] = *q.Name, true
		}
	}
	for i := range keys {
		for n := i + 1; keys[i] == ""; n++ {
			if key := "q" + strconv.Itoa(n); !used[key] {
				keys[i], used[key] = key, true
			}
		}
	}
	return keys
}

// choiceKey is a choice's value as System One's option key. OpenAI's may be
// true or false as well as a string.
func choiceKey(raw json.RawMessage) (string, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err == nil {
		switch v := v.(type) {
		case string:
			return v, nil
		case bool:
			return strconv.FormatBool(v), nil
		}
	}
	return "", errors.New("the 'value' must be a string, true or false")
}

// orderedObject is a JSON object with its keys in the order given.
func orderedObject(keys []string, values []json.RawMessage) json.RawMessage {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		name, _ := json.Marshal(k)
		buf.Write(name)
		buf.WriteByte(':')
		buf.Write(values[i])
	}
	buf.WriteByte('}')
	return buf.Bytes()
}

// systemOneState is OpenAI's input as System One's state and images. One
// user message becomes its text; a conversation stays JSON, which System One
// reads as text. Images move to the images field, which takes them inline.
func systemOneState(raw json.RawMessage) (json.RawMessage, []string, error) {
	raw = bytes.TrimSpace(raw)
	switch {
	case len(raw) == 0 || bytes.Equal(raw, []byte("null")):
		return nil, nil, errors.New("the 'input' field is required")
	case raw[0] == '"':
		return raw, nil, nil
	case raw[0] != '[':
		return nil, nil, errors.New("the 'input' field must be a string or an array")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var items []any
	if err := dec.Decode(&items); err != nil {
		return nil, nil, errors.New("the 'input' field must be a string or an array")
	}
	var images []string
	if len(items) == 1 {
		if msg, ok := items[0].(map[string]any); ok && msg["role"] == "user" &&
			(msg["type"] == nil || msg["type"] == "message") {
			text, err := partsText(msg["content"], &images)
			if err != nil {
				return nil, nil, err
			}
			state, _ := json.Marshal(text)
			return state, images, nil
		}
	}
	for _, item := range items {
		obj, _ := item.(map[string]any)
		for _, field := range []string{"content", "output"} {
			parts, ok := obj[field].([]any)
			if !ok {
				continue
			}
			kept := parts[:0]
			for _, part := range parts {
				p, _ := part.(map[string]any)
				if p["type"] != "input_image" {
					kept = append(kept, part)
					continue
				}
				img, err := inlineImage(p["image_url"])
				if err != nil {
					return nil, nil, err
				}
				images = append(images, img)
			}
			obj[field] = kept
		}
	}
	state, err := json.Marshal(items)
	return state, images, err
}

// partsText is a message's content as text, with its images taken out.
func partsText(content any, images *[]string) (string, error) {
	if s, ok := content.(string); ok {
		return s, nil
	}
	parts, ok := content.([]any)
	if !ok {
		return "", errors.New("a message's 'content' must be a string or an array of parts")
	}
	var texts []string
	for _, part := range parts {
		p, _ := part.(map[string]any)
		switch p["type"] {
		case "input_text":
			s, _ := p["text"].(string)
			texts = append(texts, s)
		case "input_json":
			data, _ := json.Marshal(p["data"])
			texts = append(texts, string(data))
		case "input_image":
			img, err := inlineImage(p["image_url"])
			if err != nil {
				return "", err
			}
			*images = append(*images, img)
		default:
			return "", fmt.Errorf("a content part of type %v cannot be read", p["type"])
		}
	}
	return strings.Join(texts, "\n\n"), nil
}

// inlineImage is a data URL's base64, as System One takes an image. It
// fetches no links.
func inlineImage(v any) (string, error) {
	url, _ := v.(string)
	_, data, found := strings.Cut(url, ";base64,")
	if !strings.HasPrefix(url, "data:") || !found {
		return "", errors.New("this model takes images only as base64 data URLs, not links")
	}
	return data, nil
}

// decisionsText is a question's instructions as text. System One takes no
// image there.
func decisionsText(raw json.RawMessage) (string, error) {
	raw = bytes.TrimSpace(raw)
	var s string
	if len(raw) > 0 && raw[0] == '"' {
		err := json.Unmarshal(raw, &s)
		return s, err
	}
	var parts []any
	if err := json.Unmarshal(raw, &parts); err != nil || len(parts) == 0 {
		return "", errors.New("the 'instructions' must be a string or an array of parts")
	}
	var images []string
	s, err := partsText(parts, &images)
	if err == nil && len(images) > 0 {
		err = errors.New("this model takes no images in a question's instructions; " +
			"put them in 'input'")
	}
	return s, err
}

// decisionsFromSystemOne turns a System One answer into OpenAI's, in the
// order the questions were asked. A question left unanswered is a refusal,
// as OpenAI marks one.
func decisionsFromSystemOne(raw []byte, plan decisionsPlan) ([]byte, error) {
	var in struct {
		Model   string                     `json:"model"`
		Answers map[string]json.RawMessage `json:"answers"`
		Usage   struct {
			Input  int `json:"input_tokens"`
			Output int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || in.Answers == nil {
		return nil, errors.New("its answer is not a decision")
	}
	answers := make([]any, len(plan))
	for i, p := range plan {
		answers[i] = p.answer(in.Answers[p.key])
	}
	var usage decisionsUsageRecord
	usage.InputTokens, usage.OutputTokens = in.Usage.Input, in.Usage.Output
	usage.TotalTokens = in.Usage.Input + in.Usage.Output
	return json.Marshal(struct {
		Model   string               `json:"model"`
		Answers []any                `json:"answers"`
		Usage   decisionsUsageRecord `json:"usage"`
	}{in.Model, answers, usage})
}

// decisionsUsageRecord is OpenAI's usage record of a decision.
type decisionsUsageRecord struct {
	InputTokens  int `json:"input_tokens"`
	InputDetails struct {
		CachedTokens     int `json:"cached_tokens"`
		CacheWriteTokens int `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
	OutputTokens  int `json:"output_tokens"`
	OutputDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
	TotalTokens int `json:"total_tokens"`
}

// answer is one System One answer in OpenAI's shape.
func (p plannedQuestion) answer(raw json.RawMessage) any {
	type option struct {
		Value       json.RawMessage `json:"value"`
		Label       *string         `json:"label,omitempty"`
		Probability float64         `json:"probability"`
	}
	var a struct {
		Choice        string             `json:"choice"`
		Noul          *float64           `json:"noul"`
		Score         *float64           `json:"score"`
		Confidence    float64            `json:"confidence"`
		Probabilities map[string]float64 `json:"probabilities"`
	}
	refusal := map[string]any{"type": "refusal", "name": p.name}
	if raw == nil || json.Unmarshal(raw, &a) != nil {
		return refusal
	}
	switch p.typ {
	case "predicate":
		if a.Noul == nil {
			return refusal
		}
		return map[string]any{"type": "predicate", "name": p.name, "probability": *a.Noul}
	case "choice":
		chosen := slices.Index(p.options, a.Choice)
		if chosen < 0 {
			return refusal
		}
		probs := make([]option, len(p.options))
		for i, key := range p.options {
			probs[i] = option{Value: p.values[i], Probability: a.Probabilities[key]}
		}
		return map[string]any{
			"type": "choice", "name": p.name, "choice": p.values[chosen],
			"confidence": a.Confidence, "probabilities": probs,
		}
	case "score":
		if a.Score == nil {
			return refusal
		}
		probs := make([]option, len(p.labels))
		for i := range p.labels {
			probs[i] = option{
				Value: json.RawMessage(strconv.Itoa(i)), Label: &p.labels[i],
				Probability: a.Probabilities[strconv.Itoa(i)],
			}
		}
		return map[string]any{
			"type": "score", "name": p.name, "score": *a.Score,
			"confidence": a.Confidence, "probabilities": probs,
		}
	}
	return refusal
}

// decisionsUsage reads the usage record of an answer in OpenAI's shape.
func decisionsUsage(raw []byte) *tokenUsage {
	var envelope struct {
		Usage *decisionsUsageRecord `json:"usage"`
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Usage == nil {
		return nil
	}
	u := &tokenUsage{InputTokens: envelope.Usage.InputTokens, OutputTokens: envelope.Usage.OutputTokens}
	u.InputDetails.CachedTokens = envelope.Usage.InputDetails.CachedTokens
	u.InputDetails.CacheWriteTokens = envelope.Usage.InputDetails.CacheWriteTokens
	return u
}

// decisionsAnswer is a successful answer of the model as OpenAI's, or an
// error body when it cannot be read.
func (c *call) decisionsAnswer(raw []byte) ([]byte, int) {
	answer, err := systemOneAnswer(c.model, raw)
	if err == nil {
		answer, err = decisionsFromSystemOne(answer, c.decisions)
	}
	if err != nil {
		return httpx.ErrorBody("server_error", "upstream_error", msgUnreadableAnswer+": "+err.Error()),
			http.StatusBadGateway
	}
	return answer, http.StatusOK
}

// extractDecisions is the text of a decision request: the input, as OpenAI's
// Responses API carries it, and each question's words. A choice's value is
// left out: it is a name the answer repeats, and a rewrite would change it.
func extractDecisions(b *body) (*treeDoc, error) {
	d := newTreeDoc()
	input, err := d.root(b, "input")
	if err != nil {
		return nil, err
	}
	d.addField(d.roots, "input")
	for _, item := range d.objects(input) {
		typ, _ := item["type"].(string)
		switch typ {
		case "", "message":
			addDecisionsParts(d, item, "content")
		case "function_call_output", "custom_tool_call_output":
			addDecisionsParts(d, item, "output")
		// Unlike a chat, a decision reads the calls too.
		case "function_call":
			d.addField(item, "arguments")
		case "custom_tool_call":
			d.addField(item, "input")
		default:
			d.cannotRead("an input item", typ)
		}
	}
	questions, err := d.root(b, "questions")
	if err != nil {
		return nil, err
	}
	for _, q := range d.objects(questions) {
		addDecisionsParts(d, q, "instructions")
		for _, c := range d.objects(q["choices"]) {
			d.addField(c, "description")
		}
		for _, l := range d.objects(q["levels"]) {
			d.addField(l, "label")
			d.addField(l, "description")
		}
	}
	return strict(d, nil)
}

// addDecisionsParts collects a string field, or the parts in it.
func addDecisionsParts(d *treeDoc, obj map[string]any, field string) {
	d.addField(obj, field)
	for _, part := range d.objects(obj[field]) {
		if part["type"] == "input_json" {
			addStrings(d, part["data"], false)
			continue
		}
		addResponsesPart(d, part)
	}
}
