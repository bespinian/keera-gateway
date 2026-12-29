package catalog

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/bespinian/keera-gateway/internal/policy"
)

// Every provider fills in the table's values and the parser's defaults for
// each model. Infomaniak's product id has its own tests.
func TestProviderFillsInEverythingButTheAlias(t *testing.T) {
	for _, p := range Providers() {
		if p.NeedsProductID {
			continue
		}
		for _, known := range p.Models {
			t.Run(p.Name+"/"+known.ID, func(t *testing.T) {
				// Only an id served on several APIs needs its kind stated.
				kind := ""
				if len(p.kindsOf(known.ID)) > 1 {
					kind = "\n    kind: " + string(known.kindOrChat())
				}
				models, err := ParseModels([]byte(fmt.Sprintf(
					"models:\n  - alias: a%s\n    provider: %s\n    backend_model: %q\n",
					kind, p.Name, known.ID)))
				if err != nil {
					t.Fatalf("Parse: %v", err)
				}
				m := models[0]
				if want := p.EndpointFor(known.kindOrChat()); len(m.Backends) != 1 || m.Backends[0] != want {
					t.Errorf("Backends = %v, want [%s]", m.Backends, want)
				}
				if m.Location != p.LocationOf(known.ID) || m.MaxContext != known.MaxContext {
					t.Errorf("location, context = %q, %d, want %q, %d",
						m.Location, m.MaxContext, p.LocationOf(known.ID), known.MaxContext)
				}
				if m.InputMicrosPerMTok != known.InputMicrosPerMTok ||
					m.OutputMicrosPerMTok != known.OutputMicrosPerMTok ||
					m.CachedInputMicrosPerMTok != known.CachedInputMicrosPerMTok {
					t.Errorf("prices = %d/%d/%d, want the table's %d/%d/%d",
						m.InputMicrosPerMTok, m.OutputMicrosPerMTok, m.CachedInputMicrosPerMTok,
						known.InputMicrosPerMTok, known.OutputMicrosPerMTok,
						known.CachedInputMicrosPerMTok)
				}
				if !m.Enabled || m.Kind != known.kindOrChat() {
					t.Errorf("model = %+v, want an enabled %s alias", m, known.kindOrChat())
				}
				// The name survives, to say where the values came from.
				if m.Provider != p.Name {
					t.Errorf("Provider = %q, want %s", m.Provider, p.Name)
				}
			})
		}
	}
}

func TestProviderDefaultsGiveWayToTheCatalogue(t *testing.T) {
	// An egress proxy and an internal price must not be overwritten.
	const in = `
models:
  - alias: keera-frontier
    provider: ANTHROPIC
    backend_model: claude-opus-5
    backends: ["http://egress.corp:8080/v1"]
    max_context_tokens: 200000
    input_micros_per_mtok: 1
    output_micros_per_mtok: 0
`
	models, err := ParseModels([]byte(in))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	m := models[0]
	if len(m.Backends) != 1 || m.Backends[0] != "http://egress.corp:8080/v1" {
		t.Errorf("Backends = %v, want the declared proxy", m.Backends)
	}
	if m.MaxContext != 200_000 {
		t.Errorf("MaxContext = %d, want 200000", m.MaxContext)
	}
	// Overridden in every field, and still that provider's model. The name is
	// folded to lower case.
	if m.Provider != "anthropic" {
		t.Errorf("Provider = %q, want anthropic", m.Provider)
	}
	// A stated zero is a decision, not an absent value.
	if m.InputMicrosPerMTok != 1 || m.OutputMicrosPerMTok != 0 {
		t.Errorf("prices = %d/%d, want the declared 1/0",
			m.InputMicrosPerMTok, m.OutputMicrosPerMTok)
	}
}

// A model named through a provider arrives described, because routers choose
// by description. An entry's own description wins.
func TestProviderDefaultsADescriptionAnEntryCanRewrite(t *testing.T) {
	const in = `
models:
  - alias: keera-frontier
    provider: anthropic
    backend_model: claude-opus-5
  - alias: keera-code
    provider: anthropic
    backend_model: claude-sonnet-5
    description: "  the alias every coding agent here is pointed at  "
  - alias: keera-quick
    provider: anthropic
    backend_model: claude-haiku-5-5
    description: "   "
`
	models, err := ParseModels([]byte(in))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if models[0].Description == "" {
		t.Error("a provider model was described to nobody; a router offered it sees only its alias")
	}
	// The model's description, not the provider's, so a router can tell two
	// aliases apart.
	if models[0].Description == models[2].Description {
		t.Errorf("claude-opus-5 and claude-haiku-5-5 share a description: %q",
			models[0].Description)
	}
	// The entry wins over the table.
	if got, want := models[1].Description,
		"the alias every coding agent here is pointed at"; got != want {
		t.Errorf("Description = %q, want the entry's own %q", got, want)
	}
	// A field of only spaces states nothing, so the default applies.
	if models[2].Description == "" {
		t.Error("a description of spaces was taken for one somebody wrote")
	}
}

func TestProviderRejectsWhatWouldFailSilentlyAtRuntime(t *testing.T) {
	tests := []struct {
		name, in, wantErr string
	}{
		{
			name:    "an unknown provider",
			in:      "models:\n  - alias: a\n    provider: acme\n    backend_model: acme-1",
			wantErr: "unknown provider",
		},
		{
			// The provider serves chat only, so this would always 404.
			name:    "a surface the provider does not serve",
			in:      "models:\n  - alias: a\n    provider: anthropic\n    kind: embedding\n    backend_model: claude-opus-5",
			wantErr: "serves only chat",
		},
		{
			name:    "no model id",
			in:      "models:\n  - alias: a\n    provider: anthropic",
			wantErr: "model catalogue",
		},
		{
			// A model newer than this binary must state its price.
			name:    "an unpriced model the table has never heard of",
			in:      "models:\n  - alias: a\n    provider: anthropic\n    backend_model: claude-opus-9",
			wantErr: "not in the Keera Gateway price table",
		},
		{
			name: "an unpriced model with only half a price",
			in: "models:\n  - alias: a\n    provider: anthropic\n    backend_model: claude-opus-9\n" +
				"    input_micros_per_mtok: 5000000",
			wantErr: "not in the Keera Gateway price table",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseModels([]byte(tc.in))
			if err == nil {
				t.Fatal("Parse accepted a catalogue that would fail at runtime")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to mention %q", err, tc.wantErr)
			}
		})
	}
}

func TestParseAcceptsAModelNewerThanThisBinaryOnceItIsPriced(t *testing.T) {
	const in = `
models:
  - alias: a
    provider: anthropic
    backend_model: claude-opus-9
    input_micros_per_mtok: 5000000
    output_micros_per_mtok: 25000000
`
	models, err := ParseModels([]byte(in))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if models[0].MaxContext != 0 {
		t.Errorf("MaxContext = %d; an unknown model's window cannot be guessed at",
			models[0].MaxContext)
	}
	if models[0].Backends[0] != "https://api.anthropic.com/v1" {
		t.Errorf("Backends = %v, want the provider's endpoint", models[0].Backends)
	}
}

func TestProvidersIsACopy(t *testing.T) {
	got := Providers()
	if len(got) == 0 {
		t.Fatal("Providers returned nothing")
	}
	got[0].Endpoint = "http://attacker.example/v1"
	got[0].Models[0].InputMicrosPerMTok = 0
	models, err := ParseModels([]byte("models:\n  - alias: a\n    provider: " + got[0].Name +
		"\n    backend_model: " + got[0].Models[0].ID))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if models[0].Backends[0] == "http://attacker.example/v1" || models[0].InputMicrosPerMTok == 0 {
		t.Error("editing the returned table changed the defaults catalogues are parsed against")
	}
}

// A new provider must not ship a broken URL or an unbillable model.
func TestProviderTableIsUsable(t *testing.T) {
	seenName := map[string]bool{}
	for _, p := range Providers() {
		t.Run(p.Name, func(t *testing.T) {
			if seenName[p.Name] {
				t.Errorf("name %q appears twice; the second entry is unreachable", p.Name)
			}
			seenName[p.Name] = true
			checkProvider(t, p)
			seenModel, seenDescription := map[string]bool{}, map[string]bool{}
			seenDisplayName := map[string]bool{}
			for _, m := range p.Models {
				checkProviderModel(t, p, m, seenDescription)
				// One id may be served on several APIs, once on each.
				id := m.ID + " " + string(m.kindOrChat())
				if seenModel[id] {
					t.Errorf("model %q appears twice; the second entry is unreachable", id)
				}
				seenModel[id] = true
				// The panel's model list shows only the name and the kind.
				name := m.DisplayName + " " + string(m.kindOrChat())
				if seenDisplayName[name] {
					t.Errorf("%s repeats another model's display name %q", m.ID, m.DisplayName)
				}
				seenDisplayName[name] = true
			}
		})
	}
}

func checkProvider(t *testing.T, p Provider) {
	t.Helper()
	if p.Name != strings.ToLower(p.Name) {
		// Names are lowercased before lookup, so a capital is unreachable.
		t.Errorf("name %q is not lowercase; no catalogue could name it", p.Name)
	}
	if !strings.HasPrefix(p.Endpoint, "https://") {
		t.Errorf("endpoint %q is not https; prompts to a hosted model cross the internet",
			p.Endpoint)
	}
	if strings.HasSuffix(p.Endpoint, "/") {
		// The data plane appends the path, so this would double the slash.
		t.Errorf("endpoint %q has a trailing slash", p.Endpoint)
	}
	if len(p.Kinds) == 0 || len(p.Models) == 0 {
		t.Errorf("entry = %+v, want a kind and a model", p)
	}
	// Its models take this location, so it must be valid and not onprem.
	if !policy.ValidLocation(p.Location) || p.Location == policy.LocationOnPrem {
		t.Errorf("%s's location %q is not a provider's country", p.Name, p.Location)
	}
	switch {
	case p.Summary == "":
		t.Errorf("%s has no summary; its tile in the panel is a name and a logo",
			p.Name)
	case len(p.Summary) > 80 || strings.ContainsAny(p.Summary, "\n\t"):
		// It is read at a glance in a narrow tile.
		t.Errorf("%s's summary is not one short sentence: %q", p.Name, p.Summary)
	}
	// A placeholder and NeedsProductID must agree, or nothing fills the hole.
	if hole := strings.Contains(p.Endpoint, productIDPlaceholder); hole != p.NeedsProductID {
		t.Errorf("endpoint %q carries %s = %v, but NeedsProductID = %v",
			p.Endpoint, productIDPlaceholder, hole, p.NeedsProductID)
	}
}

func checkProviderModel(t *testing.T, p Provider, m ProviderModel, seenDescription map[string]bool) {
	t.Helper()
	if m.ID == "" || m.MaxContext <= 0 {
		t.Errorf("model %+v, want an id and a context window", m)
	}
	switch {
	case m.Description == "":
		t.Errorf("%s has no description; a router offered it is told only its alias",
			m.ID)
	case len(m.Description) > 120 || strings.ContainsAny(m.Description, "\n\t"):
		// It goes into a routing instruction beside every other model's.
		t.Errorf("%s's description is not one short sentence: %q", m.ID, m.Description)
	case seenDescription[m.Description]:
		t.Errorf("%s repeats another model's description; a router cannot tell "+
			"the two apart", m.ID)
	}
	seenDescription[m.Description] = true
	if m.DisplayName == "" || strings.TrimSpace(m.DisplayName) != m.DisplayName {
		t.Errorf("%s has no display name, so people see its id", m.ID)
	}
	if m.ReleaseDate != "" && !policy.ValidReleaseDate(m.ReleaseDate) {
		t.Errorf("%s's release date %q is not YYYY-MM-DD", m.ID, m.ReleaseDate)
	}
	switch {
	case m.Location == "":
	case !policy.ValidLocation(m.Location) || m.Location == policy.LocationOnPrem:
		t.Errorf("%s's location %q is not a provider's country", m.ID, m.Location)
	case m.Location == p.Location:
		// Only a model that runs elsewhere says so; the rest follow the provider.
		t.Errorf("%s repeats its provider's location %q", m.ID, m.Location)
	}
	// Embedding, rerank and decision models write nothing.
	inputOnly := m.kindOrChat() == policy.KindEmbedding || m.kindOrChat() == policy.KindRerank ||
		m.kindOrChat() == policy.KindDecision
	switch {
	case m.AudioMicrosPerMinute != 0 && m.kindOrChat() != policy.KindTranscription:
		t.Errorf("%s is a %s model with an audio price; it hears no audio", m.ID, m.kindOrChat())
	case m.AudioMicrosPerMinute < 0:
		t.Errorf("%s is priced %d per minute", m.ID, m.AudioMicrosPerMinute)
	case m.AudioMicrosPerMinute > 0 && (m.InputMicrosPerMTok != 0 || m.OutputMicrosPerMTok != 0):
		// Priced by the minute, it reports no tokens to charge.
		t.Errorf("%s is priced both per minute and per token", m.ID)
	case m.AudioMicrosPerMinute > 0:
		// Priced by the minute alone, so the token checks below do not apply.
	case inputOnly && m.OutputMicrosPerMTok != 0:
		t.Errorf("%s is a %s model with an output price; it writes nothing", m.ID, m.kindOrChat())
	case inputOnly && m.InputMicrosPerMTok <= 0:
		t.Errorf("%s is priced %d; a defaulted price of 0 escapes every budget",
			m.ID, m.InputMicrosPerMTok)
	case !inputOnly &&
		(m.InputMicrosPerMTok <= 0 || m.OutputMicrosPerMTok <= 0):
		t.Errorf("%s is priced %d/%d; a defaulted price of 0 escapes every budget",
			m.ID, m.InputMicrosPerMTok, m.OutputMicrosPerMTok)
	}
	if long := m.LongPrompt; long != nil {
		switch {
		case long.Check() != nil || long.AboveTokens >= m.MaxContext:
			t.Errorf("%s's long prompts start at %d tokens, which no prompt in its "+
				"%d-token context can reach", m.ID, long.AboveTokens, m.MaxContext)
		case long.InputMicrosPerMTok < m.InputMicrosPerMTok ||
			long.OutputMicrosPerMTok < m.OutputMicrosPerMTok ||
			long.CachedInputMicrosPerMTok < m.CachedInputMicrosPerMTok ||
			long.CacheWriteMicrosPerMTok < m.CacheWriteMicrosPerMTok:
			// Providers charge more for a long prompt, never less.
			t.Errorf("%s's long-prompt prices %+v are below its own", m.ID, *long)
		}
	}
	if m.CacheWriteMicrosPerMTok != 0 && m.CacheWriteMicrosPerMTok <= m.InputMicrosPerMTok {
		// A write rate is only stated as a surcharge; zero means the input price.
		t.Errorf("%s's cache-write rate %d is not above its input rate %d",
			m.ID, m.CacheWriteMicrosPerMTok, m.InputMicrosPerMTok)
	}
	switch {
	// Only a chat model is sent the same context again and again.
	case p.CachedInput && m.CachedInputMicrosPerMTok <= 0 && m.kindOrChat() == policy.KindChat:
		// Without it, cached tokens cost up to ten times the console's price.
		t.Errorf("%s states no cached-input rate; a coding agent's resent "+
			"context is then charged at the full input price", m.ID)
	case !p.CachedInput && m.CachedInputMicrosPerMTok != 0:
		// An invented rate would under-charge every cached prompt.
		t.Errorf("%s states a cached-input rate of %d, but %s publishes none",
			m.ID, m.CachedInputMicrosPerMTok, p.Name)
	case m.CachedInputMicrosPerMTok > m.InputMicrosPerMTok:
		// A cache read that costs more than a miss is a typo.
		t.Errorf("%s's cached-input rate %d is above its input rate %d",
			m.ID, m.CachedInputMicrosPerMTok, m.InputMicrosPerMTok)
	}
}

// The cached-input rate is filled in and overridden like every other number.
func TestProviderFillsInTheCachedInputRate(t *testing.T) {
	models, err := ParseModels([]byte(`
models:
  - alias: keera-frontier
    provider: anthropic
    backend_model: claude-opus-5
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	m := models[0]
	if m.CachedInputMicrosPerMTok <= 0 || m.CachedInputMicrosPerMTok >= m.InputMicrosPerMTok {
		t.Errorf("cached rate = %d against an input rate of %d, want the provider's "+
			"discounted one", m.CachedInputMicrosPerMTok, m.InputMicrosPerMTok)
	}
	if m.CacheWriteMicrosPerMTok <= m.InputMicrosPerMTok {
		t.Errorf("cache-write rate = %d against an input rate of %d, want the "+
			"provider's surcharge", m.CacheWriteMicrosPerMTok, m.InputMicrosPerMTok)
	}

	overridden, err := ParseModels([]byte(`
models:
  - alias: keera-frontier
    provider: anthropic
    backend_model: claude-opus-5
    cached_input_micros_per_mtok: 7
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := overridden[0].CachedInputMicrosPerMTok; got != 7 {
		t.Errorf("cached rate = %d, want the declared 7", got)
	}
}

// A model the table does not know must be priced by hand, but the cached rate
// is optional: left out, it is the input price, which errs high.
func TestAnUnknownModelNeedsNoCachedRate(t *testing.T) {
	models, err := ParseModels([]byte(`
models:
  - alias: keera-frontier
    provider: anthropic
    backend_model: claude-opus-9
    input_micros_per_mtok: 1000000
    output_micros_per_mtok: 5000000
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := models[0].CachedInputMicrosPerMTok; got != 0 {
		t.Errorf("cached rate = %d, want 0 - unstated, and charged at the input price", got)
	}
	if got := models[0].Cost(policy.Tokens{Input: 1000, CachedInput: 1000}); got != 1000 {
		t.Errorf("cost of a wholly cached prompt = %d, want it charged at the input "+
			"price, 1000", got)
	}
}

// Infomaniak serves every customer at their own address, so the entry
// supplies the product id.
func TestProductIDFillsInThePerCustomerEndpoint(t *testing.T) {
	const in = `
models:
  - alias: keera-swiss
    provider: infomaniak
    product_id: 100234
    backend_model: swiss-ai/Apertus-v1.5-70B
`
	models, err := ParseModels([]byte(in))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	m := models[0]
	const want = "https://api.infomaniak.com/2/ai/100234/openai/v1"
	if len(m.Backends) != 1 || m.Backends[0] != want {
		t.Errorf("Backends = %v, want [%s]", m.Backends, want)
	}
	if m.MaxContext != 100_000 {
		t.Errorf("MaxContext = %d, want the provider's 100000", m.MaxContext)
	}
	// No cached-input rate is published, so the input price applies.
	if m.CachedInputMicrosPerMTok != 0 {
		t.Errorf("CachedInputMicrosPerMTok = %d, want 0", m.CachedInputMicrosPerMTok)
	}
}

// A provider's embedding model is served on /v1/embeddings only, so the
// table sets the kind, and a chat entry for it is refused.
func TestAnEmbeddingModelTakesItsKindFromTheTable(t *testing.T) {
	models, err := ParseModels([]byte(`
models:
  - alias: vectors
    provider: infomaniak
    product_id: 100234
    backend_model: Qwen/Qwen3-Embedding-8B
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if m := models[0]; m.Kind != policy.KindEmbedding || m.OutputMicrosPerMTok != 0 {
		t.Errorf("kind, output price = %q, %d, want embedding, 0",
			m.Kind, m.OutputMicrosPerMTok)
	}
	_, err = ParseModels([]byte(`
models:
  - alias: vectors
    kind: chat
    provider: infomaniak
    product_id: 100234
    backend_model: Qwen/Qwen3-Embedding-8B
`))
	if err == nil || !strings.Contains(err.Error(), "set kind embedding") {
		t.Errorf("err = %v, want the embedding kind asked for", err)
	}
}

// OpenAI serves gpt-6-luna for chat and for decisions. An entry that states
// no kind gets the chat model, one that states decision the decision model,
// and any other kind is refused.
func TestAnIDServedOnTwoAPIsTakesTheEntrysKind(t *testing.T) {
	models, err := ParseModels([]byte(`
models:
  - alias: luna
    provider: openai
    backend_model: gpt-6-luna
  - alias: luna-decides
    kind: decision
    provider: openai
    backend_model: gpt-6-luna
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if m := models[0]; m.Kind != policy.KindChat || m.OutputMicrosPerMTok == 0 ||
		len(m.Capabilities) == 0 {
		t.Errorf("chat: kind, output price, capabilities = %q, %d, %v; want the chat model",
			m.Kind, m.OutputMicrosPerMTok, m.Capabilities)
	}
	if m := models[1]; m.Kind != policy.KindDecision || m.OutputMicrosPerMTok != 0 ||
		len(m.Capabilities) != 0 || !strings.HasPrefix(m.Description, "decision model") {
		t.Errorf("decision: kind, output price, capabilities = %q, %d, %v; want the decision model",
			m.Kind, m.OutputMicrosPerMTok, m.Capabilities)
	}
	_, err = ParseModels([]byte(`
models:
  - alias: luna
    kind: embedding
    provider: openai
    backend_model: gpt-6-luna
`))
	if err == nil || !strings.Contains(err.Error(), "chat, decision") {
		t.Errorf("err = %v, want both kinds named", err)
	}
}

// Infomaniak reranks on its Cohere-shaped API, so a rerank model gets that
// address, not the OpenAI-shaped one. An address the entry states wins.
func TestARerankModelGetsItsKindsEndpoint(t *testing.T) {
	models, err := ParseModels([]byte(`
models:
  - alias: rerank
    provider: infomaniak
    product_id: 100234
    backend_model: BAAI/bge-reranker-v2-m3
  - alias: rerank-proxied
    provider: infomaniak
    product_id: 100234
    backends: ["https://proxy.example.ch/{product_id}/cohere/v2"]
    backend_model: BAAI/bge-reranker-v2-m3
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := "https://api.infomaniak.com/2/ai/100234/cohere/v2"
	if m := models[0]; m.Kind != policy.KindRerank || m.Backends[0] != want {
		t.Errorf("kind, backend = %q, %s, want rerank, %s", m.Kind, m.Backends[0], want)
	}
	if got := models[1].Backends[0]; got != "https://proxy.example.ch/100234/cohere/v2" {
		t.Errorf("stated backend = %s, want it kept", got)
	}
}

// An egress proxy mirrors the path, placeholder included.
func TestProductIDFillsInACatalogueOwnAddressToo(t *testing.T) {
	const in = `
models:
  - alias: keera-swiss
    provider: infomaniak
    product_id: 100234
    backends: ["http://egress.corp:8080/2/ai/{product_id}/openai/v1"]
    backend_model: google/gemma-4-31B-it
`
	models, err := ParseModels([]byte(in))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	const want = "http://egress.corp:8080/2/ai/100234/openai/v1"
	if got := models[0].Backends; len(got) != 1 || got[0] != want {
		t.Errorf("Backends = %v, want [%s]", got, want)
	}
}

// An entry that wrote the full address needs no product id.
func TestAFinishedAddressNeedsNoProductID(t *testing.T) {
	const in = `
models:
  - alias: keera-swiss
    provider: infomaniak
    backends: ["https://api.infomaniak.com/2/ai/100234/openai/v1"]
    backend_model: google/gemma-4-31B-it
`
	if _, err := ParseModels([]byte(in)); err != nil {
		t.Fatalf("Parse: %v", err)
	}
}

func TestProductIDRejectsWhatWouldFailSilentlyAtRuntime(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{{
		// Without it, requests would go to a URL with braces in the path.
		name: "none given",
		in: `
models:
  - alias: keera-swiss
    provider: infomaniak
    backend_model: google/gemma-4-31B-it
`,
		want: "product_id",
	}, {
		// A shared endpoint has nowhere to put one.
		name: "provider that needs none",
		in: `
models:
  - alias: keera-frontier
    provider: anthropic
    product_id: 100234
    backend_model: claude-opus-5
`,
		want: "takes no product_id",
	}, {
		// It goes into a URL path, where a slash would change the address.
		name: "not safe in a path",
		in: `
models:
  - alias: keera-swiss
    provider: infomaniak
    product_id: "100234/../1"
    backend_model: google/gemma-4-31B-it
`,
		want: "must be letters, digits",
	}, {
		// Nothing would fill it in, so it would be silently dropped.
		name: "no provider to fill in",
		in: `
models:
  - alias: keera-local
    product_id: 100234
    backends: ["http://keera-code:8000/v1"]
    backend_model: keera-speed
`,
		want: "names no provider",
	}}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ParseModels([]byte(c.in))
			if err == nil {
				t.Fatalf("Parse accepted it")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error = %v, want one mentioning %q", err, c.want)
			}
		})
	}
}

// A model runs where its provider is, unless the table says the model runs
// elsewhere. Without a provider, a backend inside the network is onprem. An
// entry may say otherwise.
func TestLocationComesFromTheProvider(t *testing.T) {
	models, err := ParseModels([]byte(`
models:
  - alias: keera-frontier
    provider: anthropic
    backend_model: claude-opus-5
  - alias: keera-swiss
    provider: stepping-stone
    backend_model: Qwen/Qwen3-Coder-Next
  - alias: keera-code
    backends: ["http://keera-code:8000/v1"]
    backend_model: keera-code
  - alias: keera-proxied
    provider: openai
    backend_model: gpt-5.5
    location: CH
  - alias: keera-embed
    kind: embedding
    backends: ["https://llm.stoney-cloud.com/v1"]
    backend_model: BAAI/bge-m3
    location: ch
  - alias: keera-resold
    provider: peakprivacy
    backend_model: deepseek-r1
  - alias: keera-resold-swiss
    provider: peakprivacy
    backend_model: gpt-swiss
  - alias: keera-china
    provider: deepseek
    backend_model: deepseek-flash
  - alias: keera-europe
    provider: hetzner
    backend_model: Aleph-Alpha/Bienenelfe-1
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	for i, want := range []string{"usa", "ch", "onprem", "ch", "ch", "eu", "ch", "cn", "eu"} {
		if got := models[i].Location; got != want {
			t.Errorf("%s: location = %q, want %q", models[i].Alias, got, want)
		}
	}
}

// A model with no provider and a backend on the internet must state its
// location.
func TestAnOutsideBackendWithNoProviderMustStateItsLocation(t *testing.T) {
	_, err := ParseModels([]byte(`
models:
  - alias: keera-embed
    kind: embedding
    backends: ["https://llm.stoney-cloud.com/v1"]
    backend_model: BAAI/bge-m3
`))
	if err == nil || !strings.Contains(err.Error(), "location is required") {
		t.Errorf("Parse = %v, want it to ask for the location", err)
	}
}

// The release date is filled in like the other values, and the entry's own
// wins. It may be written unquoted.
func TestReleaseDateComesFromTheTable(t *testing.T) {
	p, _ := ProviderByName("anthropic")
	var known ProviderModel
	for _, m := range p.Models {
		if m.ReleaseDate != "" {
			known = m
			break
		}
	}
	if known.ID == "" {
		t.Skip("the table states no release date")
	}
	models, err := ParseModels([]byte(`
models:
  - alias: keera-frontier
    provider: anthropic
    backend_model: ` + known.ID + `
  - alias: keera-code
    backends: ["http://keera-code:8000/v1"]
    backend_model: keera-code
    release_date: 2026-03-01
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := models[0].ReleaseDate; got != known.ReleaseDate {
		t.Errorf("release date = %q, want the table's %q", got, known.ReleaseDate)
	}
	if got := models[1].ReleaseDate; got != "2026-03-01" {
		t.Errorf("release date = %q, want the declared 2026-03-01", got)
	}
}

func TestDisplayNameComesFromTheTable(t *testing.T) {
	models, err := ParseModels([]byte(`
models:
  - alias: haiku
    provider: anthropic
    backend_model: claude-haiku-5-5
  - alias: dated
    provider: mistral
    backend_model: mistral-embed-2312
  - alias: renamed
    provider: anthropic
    backend_model: claude-haiku-5-5
    display_name: " Haiku "
  - alias: keera-code
    backends: ["http://keera-code:8000/v1"]
    backend_model: keera-code
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	for i, want := range []string{"Claude Haiku 5.5", "Mistral Embed", "Haiku", ""} {
		if got := models[i].DisplayName; got != want {
			t.Errorf("%s: display name = %q, want %q", models[i].Alias, got, want)
		}
	}
}

// A model its maker dates can be named by either id, and is priced the same.
func TestADatedModelIsTheSameModel(t *testing.T) {
	models, err := ParseModels([]byte(`
models:
  - alias: embed
    provider: mistral
    backend_model: mistral-embed-2312
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if p := models[0].InputMicrosPerMTok; p != 96_000 {
		t.Errorf("input price = %d, want mistral-embed's", p)
	}
}

// A model priced by prompt length gets its own copy of the long-prompt prices.
func TestProviderFillsInTheLongPromptPrices(t *testing.T) {
	file := []byte(`
models:
  - alias: keera-light
    provider: anthropic
    backend_model: claude-haiku-5-5
`)
	models, err := ParseModels(file)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	long := models[0].LongPrompt
	if long == nil || long.AboveTokens != 100_000 ||
		long.InputMicrosPerMTok <= models[0].InputMicrosPerMTok {
		t.Fatalf("long prompt = %+v, want the table's dearer prices past 100k tokens", long)
	}
	long.InputMicrosPerMTok = 0
	again, err := ParseModels(file)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if again[0].LongPrompt.InputMicrosPerMTok == 0 {
		t.Error("changing one entry's long-prompt prices changed the table")
	}
}

// A long-prompt tier without a threshold would charge every prompt its prices.
func TestALongPromptNeedsAThreshold(t *testing.T) {
	_, err := ParseModels([]byte(`
models:
  - alias: local
    backends: [http://vllm:8000/v1]
    backend_model: local
    long_prompt:
      input_micros_per_mtok: 1
`))
	if err == nil || !strings.Contains(err.Error(), "above_tokens") {
		t.Errorf("err = %v, want one naming above_tokens", err)
	}
}

// A transcription model sold by the minute is priced by the minute alone.
func TestATranscriptionModelIsPricedByTheMinute(t *testing.T) {
	const in = `
models:
  - alias: whisper
    provider: openai
    backend_model: gpt-transcribe
  - alias: whisper-next
    provider: openai
    kind: transcription
    backend_model: whisper-2
    audio_micros_per_minute: 4000
`
	models, err := ParseModels([]byte(in))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if m := models[0]; m.Kind != policy.KindTranscription || m.AudioMicrosPerMinute != 4_320 {
		t.Errorf("gpt-transcribe = %s at %d a minute, want transcription at the table's 4320",
			m.Kind, m.AudioMicrosPerMinute)
	}
	if m := models[1]; m.AudioMicrosPerMinute != 4_000 {
		t.Errorf("an unknown model = %d a minute, want its own 4000", m.AudioMicrosPerMinute)
	}

	const chat = `
models:
  - alias: a
    backends: ["http://keera-engine:8000/v1"]
    backend_model: m
    audio_micros_per_minute: 4000
`
	if _, err := ParseModels([]byte(chat)); err == nil ||
		!strings.Contains(err.Error(), "transcription") {
		t.Errorf("a chat model priced per minute: err = %v, want a refusal", err)
	}
}

// Every chat model at Anthropic reads images and calls tools. An entry may
// still state none, and a model without a provider states its own.
func TestCapabilitiesComeFromTheTable(t *testing.T) {
	p, _ := ProviderByName("anthropic")
	known := p.Models[0].ID
	models, err := ParseModels([]byte(`
models:
  - alias: keera-frontier
    provider: anthropic
    backend_model: ` + known + `
  - alias: keera-blind
    provider: anthropic
    backend_model: ` + known + `
    capabilities: []
  - alias: keera-code
    backends: ["http://keera-code:8000/v1"]
    backend_model: keera-code
    capabilities: [Vision, vision]
  - alias: keera-text
    backends: ["http://keera-code:8000/v1"]
    backend_model: keera-code
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	vision := []policy.Capability{policy.CapabilityVision}
	both := []policy.Capability{policy.CapabilityTools, policy.CapabilityVision}
	for i, want := range [][]policy.Capability{both, {}, vision, {}} {
		if got := models[i].Capabilities; !slices.Equal(got, want) || got == nil {
			t.Errorf("%s: capabilities = %#v, want %#v", models[i].Alias, got, want)
		}
	}
}

// A provider's capabilities are its chat models': a transcription model of
// the same provider states none.
func TestOnlyChatModelsTakeTheProvidersCapabilities(t *testing.T) {
	p, _ := ProviderByName("openai")
	for _, m := range p.Models {
		reads := slices.Contains(m.Capabilities, policy.CapabilityVision)
		if chat := m.kindOrChat() == policy.KindChat; reads != chat {
			t.Errorf("%s (%s): reads images = %v", m.ID, m.kindOrChat(), reads)
		}
	}
	// A copy, so a caller cannot change the table.
	want := slices.Clone(p.Models[0].Capabilities)
	p.Models[0].Capabilities[0] = "changed"
	if again, _ := ProviderByName("openai"); !slices.Equal(again.Models[0].Capabilities, want) {
		t.Error("changing a copy changed the table")
	}
}

// A model's provider names a built-in provider or, with the prefix, a custom
// one. A built-in name with the prefix would make one read as the other.
func TestNoProviderIsNamedLikeACustomOne(t *testing.T) {
	for _, p := range Providers() {
		if _, custom := policy.CustomProviderName(p.Name); custom {
			t.Errorf("the provider %q starts with %q, which marks a custom provider",
				p.Name, policy.CustomProviderPrefix)
		}
	}
}
