package policy

import (
	"slices"
	"strings"
)

// Listed is one model a backend lists, as a custom provider's discovery read it.
type Listed struct {
	// ID is the name the backend serves the model under: the model's
	// backend_model.
	ID          string
	DisplayName string
	Description string
	// MaxContext is zero when the entry does not say.
	MaxContext int
	// Kind is empty when the entry does not say which APIs it serves.
	Kind         Kind
	Capabilities []Capability
}

// DiscoveredAlias is the alias discovery gives the model a backend lists as
// id, or false when it cannot make one. An alias allows less than a backend's
// names, such as Qwen/Qwen3.5-35B: it is lowercased, and each run of anything
// else becomes one hyphen.
func DiscoveredAlias(id string) (string, bool) {
	var parts []string
	for part := range strings.SplitSeq(strings.ToLower(id), "/") {
		var b strings.Builder
		for _, r := range part {
			switch {
			case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
				b.WriteRune(r)
			case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
				b.WriteByte('-')
			}
		}
		if p := strings.TrimSuffix(b.String(), "-"); p != "" {
			parts = append(parts, p)
		}
	}
	alias := strings.Join(parts, "/")
	return alias, ValidModelAlias(alias)
}

// endpointKinds maps the end of an API path to the kind of model that serves
// it, in the order a model serving several is given one. /chat/completions
// comes before /completions, which it ends in.
var endpointKinds = []struct {
	suffix string
	kind   Kind
}{
	{"/chat/completions", KindChat},
	{"/messages", KindChat},
	{"/responses", KindChat},
	{"/completions", KindCompletion},
	{"/embeddings", KindEmbedding},
	{"/rerank", KindRerank},
	{"/audio/transcriptions", KindTranscription},
	{"/decisions", KindDecision},
}

// KindOfEndpoints is the kind of a model that serves the API paths listed, as
// OpenRouter's model list gives them in 'endpoints', such as
// /api/v1/embeddings. Only the end of a path counts, so any prefix works. It is
// false when none is a path Keera serves.
func KindOfEndpoints(paths []string) (Kind, bool) {
	for _, e := range endpointKinds {
		if slices.ContainsFunc(paths, func(p string) bool {
			return strings.HasSuffix(strings.TrimRight(strings.TrimSpace(p), "/"), e.suffix)
		}) {
			return e.kind, true
		}
	}
	return "", false
}
