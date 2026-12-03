package gateway

import (
	"encoding/json"
	"strings"

	"github.com/bespinian/keera-gateway/internal/policy"
)

// fitProvider fixes the few fields a hosted provider refuses in an otherwise
// valid request. OpenAI's reasoning models (all but gpt-4 and older) want
// max_completion_tokens instead of max_tokens, and refuse a non-default
// temperature or top_p. Anthropic's models since Opus 4.7 refuse temperature,
// top_p and top_k. Mistral reads a temperature of 0 as greedy sampling and
// then wants top_p at 1, which is not its default. The gateway's own filters,
// routers and checks send a temperature of 0, so these are fixed here;
// changing a setting the model would reject changes nothing.
func fitProvider(m policy.Model, path string, payload []byte) []byte {
	switch {
	case m.Provider == "openai" && (path == "/chat/completions" || path == "/responses"):
		return editBody(payload, func(b *body) bool { return fitOpenAI(m, path, b) })
	case m.Provider == "anthropic" && (path == "/messages" || path == "/chat/completions") &&
		!anthropicSamples(m.BackendModel):
		return editBody(payload, func(b *body) bool { return b.remove("temperature", "top_p", "top_k") })
	case m.Provider == "mistral" && path == "/chat/completions":
		return editBody(payload, fitMistral)
	}
	return payload
}

// fitMistral sets top_p to 1 under greedy sampling. Greedy sampling ignores
// top_p, so a client's own top_p changes nothing there either.
func fitMistral(b *body) bool {
	raw, ok := b.value("temperature")
	var t float64
	if !ok || json.Unmarshal(raw, &t) != nil || t != 0 {
		return false
	}
	b.set("top_p", json.RawMessage("1"))
	return true
}

func fitOpenAI(m policy.Model, path string, b *body) bool {
	changed := false
	// Every current OpenAI chat model takes max_completion_tokens, so the
	// rename is safe for older ones too. A null max_completion_tokens counts
	// as absent, or max_tokens would be lost.
	if raw, ok := b.fields["max_tokens"]; ok && path == "/chat/completions" {
		if _, has := b.value("max_completion_tokens"); !has {
			b.set("max_completion_tokens", raw)
		}
		b.remove("max_tokens")
		changed = true
	}
	if openAIReasons(m.BackendModel) {
		changed = b.remove("temperature", "top_p") || changed
	}
	return changed
}

// editBody applies edit to a JSON body. It returns the payload as it came
// unless edit changed something, so an unchanged body keeps its exact bytes.
func editBody(payload []byte, edit func(*body) bool) []byte {
	b, err := parseBody(payload)
	if err != nil || !edit(b) {
		return payload
	}
	return b.encode()
}

// openAIReasons reports whether an OpenAI model is a reasoning model. It
// lists the older families that are not, so new models count as reasoning.
func openAIReasons(model string) bool {
	for _, older := range []string{"gpt-4", "gpt-3", "chatgpt-"} {
		if strings.HasPrefix(model, older) {
			return false
		}
	}
	return true
}

// anthropicSamples reports whether an Anthropic model still takes sampling
// settings. It lists the older models that do, so new models count as not.
func anthropicSamples(model string) bool {
	for _, older := range []string{
		"claude-3", "claude-opus-4-0", "claude-opus-4-1", "claude-opus-4-2",
		"claude-opus-4-5", "claude-opus-4-6", "claude-sonnet-4-0", "claude-sonnet-4-2",
		"claude-sonnet-4-5", "claude-sonnet-4-6", "claude-haiku-4-5",
	} {
		if strings.HasPrefix(model, older) {
			return true
		}
	}
	return false
}
