// Package catalog reads the model template file, and knows the hosted providers a
// model can name. Every new organisation starts with a copy of each declared
// model, which it may then change or remove.
package catalog

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/bespinian/keera-gateway/internal/policy"
)

// file is the on-disk shape.
type file struct {
	Models []Model `yaml:"models"`
}

// Model is one declared model.
//
// Fields a provider can fill in are pointers, so a stated zero differs from no
// value: an input or output price of 0 means unbilled. A cached or cache-write
// price of 0 means the input price.
type Model struct {
	Alias string `yaml:"alias"`
	Kind  string `yaml:"kind"`
	// DisplayName is the model's name for people, such as Claude Haiku 5.5.
	DisplayName string `yaml:"display_name"`
	// Provider names a known hosted endpoint (see `keera model catalogue`). It
	// fills in the backend, context window, prices, capabilities, display
	// name, description, release date and location, which the entry may
	// override.
	Provider string   `yaml:"provider"`
	Backends []string `yaml:"backends"`
	// ProductID completes a per-customer endpoint, such as an Infomaniak AI
	// Service. An entry with its own backends needs none.
	ProductID    string `yaml:"product_id"`
	BackendModel string `yaml:"backend_model"`
	// Description says what the model is for. Clients see it on /v1/models,
	// and routers choose by it. A provider fills in its own if unset.
	Description         string `yaml:"description"`
	InputMicrosPerMTok  *int64 `yaml:"input_micros_per_mtok"`
	OutputMicrosPerMTok *int64 `yaml:"output_micros_per_mtok"`
	// CachedInputMicrosPerMTok prices an input token served from the prompt
	// cache. Without it or a provider rate, it costs the input price.
	CachedInputMicrosPerMTok *int64 `yaml:"cached_input_micros_per_mtok"`
	// CacheWriteMicrosPerMTok prices an input token written to the prompt
	// cache. Without it or a provider rate, it costs the input price.
	CacheWriteMicrosPerMTok *int64 `yaml:"cache_write_micros_per_mtok"`
	// LongPrompt is the price when the prompt is longer than above_tokens. A
	// provider fills it in for a model priced by prompt length.
	LongPrompt *policy.PriceTier `yaml:"long_prompt"`
	// AudioMicrosPerMinute prices a minute of audio, for a transcription
	// model sold by the minute.
	AudioMicrosPerMinute *int64 `yaml:"audio_micros_per_minute"`
	// Capabilities are what the model can do beyond text, such as vision.
	// Unset, a provider fills in its own; an empty list states none.
	Capabilities []policy.Capability `yaml:"capabilities"`
	MaxContext   *int                `yaml:"max_context_tokens"`
	// MaxInFlight caps the requests the model works on at once, per gateway
	// replica. Zero or unset is no cap.
	MaxInFlight int `yaml:"max_in_flight"`
	// ReleaseDate is the day the model came out, as YYYY-MM-DD.
	ReleaseDate string `yaml:"release_date"`
	// Location is where the model runs: a country, such as ch or usa, or
	// onprem. Without one, a backend inside the network is onprem, and one
	// outside must state it.
	Location string `yaml:"location"`
	// Subscription says each caller's own Claude subscription pays, and the
	// gateway forwards their sign-in. See https://docs.keera.ch/operate/claude-plans/.
	Subscription bool `yaml:"subscription"`
	Disabled     bool `yaml:"disabled"`
}

// LoadModels reads and validates a model template file. Errors name the file.
func LoadModels(path string) ([]policy.Model, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	models, err := ParseModels(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return models, nil
}

// ParseModels validates the contents of a model template file.
func ParseModels(raw []byte) ([]policy.Model, error) {
	var f file
	if err := decodeStrict(raw, &f); err != nil {
		return nil, fmt.Errorf("parse catalogue: %w", err)
	}
	if len(f.Models) == 0 {
		return nil, errors.New("catalogue declares no models")
	}
	return parseModels(f.Models)
}

// decodeStrict reads a template file and refuses unknown fields, so a misspelt
// field is not silently dropped.
func decodeStrict(raw []byte, out any) error {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(out); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// parseModels parses each model of a template file and refuses an alias used
// twice. Errors name the model by index, and by alias when it has one.
func parseModels(models []Model) ([]policy.Model, error) {
	seen := make(map[string]bool, len(models))
	out := make([]policy.Model, 0, len(models))
	for i, m := range models {
		var parsed policy.Model
		var err error
		if m.Alias != "" && seen[m.Alias] {
			err = fmt.Errorf("alias %q is declared twice", m.Alias)
		} else {
			parsed, err = ParseModel(m)
		}
		switch {
		case err != nil && m.Alias == "":
			return nil, fmt.Errorf("models[%d]: %w", i, err)
		case err != nil:
			return nil, fmt.Errorf("models[%d] (%s): %w", i, m.Alias, err)
		}
		seen[m.Alias] = true
		out = append(out, parsed)
	}
	return out, nil
}

// ParseModel validates and expands a single declared model, applying its
// provider's defaults first. `keera model add` and `keera model set` use it
// too, so the command line and a file agree.
func ParseModel(m Model) (policy.Model, error) {
	switch {
	case m.Alias == "":
		return policy.Model{}, errors.New("alias is required")
	case !policy.ValidModelAlias(m.Alias):
		return policy.Model{}, fmt.Errorf("alias %q must be lowercase letters, digits, "+
			"interior hyphens and slashes: it is rendered into the client configurations `keera connect` "+
			"prints, which quote none of it", m.Alias)
	}
	// Trimmed first, so a blank one gets the provider's default.
	m.Description = strings.TrimSpace(m.Description)
	m.DisplayName = strings.TrimSpace(m.DisplayName)
	m.ProductID = strings.TrimSpace(m.ProductID)
	m.ReleaseDate = strings.TrimSpace(m.ReleaseDate)
	m.Location = strings.ToLower(strings.TrimSpace(m.Location))
	if m.Provider = strings.ToLower(strings.TrimSpace(m.Provider)); m.Provider != "" {
		var err error
		if m, err = applyProvider(m); err != nil {
			return policy.Model{}, err
		}
	}
	if err := checkBackend(m); err != nil {
		return policy.Model{}, err
	}
	parsed := policy.Model{
		Alias:        m.Alias,
		Kind:         policy.Kind(m.Kind),
		Backends:     m.Backends,
		BackendModel: m.BackendModel,
		// Kept so an editor can tell which values came from the provider.
		Provider:                 m.Provider,
		DisplayName:              m.DisplayName,
		Description:              m.Description,
		InputMicrosPerMTok:       deref(m.InputMicrosPerMTok),
		OutputMicrosPerMTok:      deref(m.OutputMicrosPerMTok),
		CachedInputMicrosPerMTok: deref(m.CachedInputMicrosPerMTok),
		CacheWriteMicrosPerMTok:  deref(m.CacheWriteMicrosPerMTok),
		LongPrompt:               m.LongPrompt,
		AudioMicrosPerMinute:     deref(m.AudioMicrosPerMinute),
		Capabilities:             m.Capabilities,
		MaxContext:               deref(m.MaxContext),
		MaxInFlight:              m.MaxInFlight,
		ReleaseDate:              m.ReleaseDate,
		Location:                 m.Location,
		Subscription:             m.Subscription,
		Enabled:                  !m.Disabled,
	}
	priced := (m.InputMicrosPerMTok != nil && m.OutputMicrosPerMTok != nil) ||
		m.AudioMicrosPerMinute != nil
	if err := CheckModel(&parsed, priced); err != nil {
		return policy.Model{}, err
	}
	return parsed, nil
}

// CheckModel fills in what a model may leave out and says what is wrong with
// it. Files, the command line and the control API all run it, so they agree.
// priced says both token prices, or the audio price, were stated. Other
// provider defaults are not applied: the control API is sent every value.
func CheckModel(m *policy.Model, priced bool) error {
	if err := m.CheckBackend(); err != nil {
		return err
	}
	if m.Kind == "" {
		m.Kind = policy.KindChat
	}
	if !m.Kind.Valid() {
		return fmt.Errorf("kind %q must be chat, completion, embedding, rerank, "+
			"transcription or decision", m.Kind)
	}
	switch {
	case m.AudioMicrosPerMinute < 0:
		return errors.New("audio_micros_per_minute cannot be negative")
	case m.AudioMicrosPerMinute > 0 && m.Kind != policy.KindTranscription:
		// Only a transcription hears audio, so the price would never apply.
		return fmt.Errorf("audio_micros_per_minute prices a transcription model, "+
			"not a %s model", m.Kind)
	}
	// The gateway picks how to talk to the backend by provider, so it must
	// be a known one. A custom provider's models are self-hosted ones, and the
	// control plane checks the custom provider exists.
	prov, known := provider(m.Provider)
	_, custom := policy.CustomProviderName(m.Provider)
	switch {
	case m.Provider != "" && !known && !custom:
		return fmt.Errorf("unknown provider %q; Keera Gateway knows: %s",
			m.Provider, ProviderNames())
	case known:
		if err := prov.Check(m.Kind, m.BackendModel, priced); err != nil {
			return err
		}
	}
	caps, err := policy.CheckCapabilities(m.Capabilities)
	if err != nil {
		return err
	}
	m.Capabilities = caps
	if len(caps) > 0 && m.Kind != policy.KindChat {
		// Only a chat request carries images, and only a gate reads them.
		return fmt.Errorf("only a chat model states capabilities, and this one is %s", m.Kind)
	}
	// Every model runs somewhere: unstated, it is the provider's location, or
	// read off the backend.
	m.Location = strings.ToLower(strings.TrimSpace(m.Location))
	switch {
	case m.Location == "" && known:
		m.Location = prov.LocationOf(m.BackendModel)
	case m.Location == "":
		loc, err := m.LocationFromBackends()
		if err != nil {
			return err
		}
		m.Location = loc
	}
	m.ReleaseDate = strings.TrimSpace(m.ReleaseDate)
	m.DisplayName = strings.TrimSpace(m.DisplayName)
	switch {
	case m.MaxInFlight < 0 || m.MaxInFlight > policy.MaxInFlight:
		return fmt.Errorf("max_in_flight must be between 0, for no cap, and %d",
			policy.MaxInFlight)
	case !policy.ValidLocation(m.Location):
		return fmt.Errorf("location %q must be a short lowercase name, "+
			"such as ch, usa or onprem", m.Location)
	case m.ReleaseDate != "" && !policy.ValidReleaseDate(m.ReleaseDate):
		return fmt.Errorf("release_date %q must be a day written as "+
			"YYYY-MM-DD", m.ReleaseDate)
	}
	if m.LongPrompt != nil {
		if err := m.LongPrompt.Check(); err != nil {
			return err
		}
	}
	return checkSubscription(*m)
}

// checkSubscription says what is wrong with a subscription model, or nil when
// nothing is, or when m is not one.
//
// Each caller's Claude sign-in is sent to the backend, so it must be
// Anthropic's own API: any other address would collect those sign-ins.
func checkSubscription(m policy.Model) error {
	if !m.Subscription {
		return nil
	}
	p, _ := provider("anthropic")
	switch {
	case m.Provider != p.Name:
		return fmt.Errorf("a subscription model must name the provider %s: "+
			"only a Claude plan can pay for it", p.Name)
	case m.Kind != policy.KindChat:
		return errors.New("a subscription model must be a chat model")
	case len(m.Backends) != 1 || strings.TrimRight(m.Backends[0], "/") != p.Endpoint:
		return fmt.Errorf("a subscription model is sent each caller's Claude sign-in, "+
			"so its only backend must be Anthropic's own API, %s; to go through "+
			"an egress proxy, set HTTPS_PROXY on the gateway", p.Endpoint)
	}
	return nil
}

// checkBackend makes the checks only a file or the command line can fail,
// before CheckModel makes the rest.
func checkBackend(m Model) error {
	switch {
	case m.ProductID != "" && m.Provider == "":
		return errors.New("product_id fills in a hosted provider's endpoint, " +
			"and this entry names no provider; put the id in the backend URL instead")
	case len(m.Backends) > 0 && m.BackendModel == "" && m.Provider != "":
		return fmt.Errorf("backend_model is required - for the %s provider it is "+
			"the model id, which `keera model catalogue` lists", m.Provider)
	}
	return nil
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
