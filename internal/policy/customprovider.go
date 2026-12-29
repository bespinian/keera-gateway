package policy

import (
	"strings"
	"time"
)

// CustomProviderPrefix starts the provider name of every model of a custom
// provider. No built-in provider's name starts with it, so the two can never
// be taken for each other.
const CustomProviderPrefix = "custom-"

// CustomProvider is a backend an organisation's administrators add, such as
// their own vLLM server, beside the providers Keera Gateway knows. Its models
// are ordinary ones whose provider is its ProviderName. With Discover on, it
// reads the backend's /models and keeps a model for each entry: it adds them,
// and turns them off and on as the backend stops and starts listing them. See
// https://docs.keera.ch/manage/models/#custom-providers.
type CustomProvider struct {
	OrgID string `json:"org_id"`
	// Name is a slug, such as homelab. DisplayName is shown to people.
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
	// Backend is the URL its models are sent to, as in a model's backends.
	// Discovery reads the list from Backend + "/models". Empty for anyone but
	// an administrator.
	Backend string `json:"backend"`
	// Kind is the kind of a discovered model whose entry does not say which
	// APIs it serves.
	Kind Kind `json:"kind"`
	// Location is where the models run. Empty is read off the backend URL.
	Location string `json:"location,omitempty"`
	// The credential fields work as a Model's do. Each of its models gets a
	// copy.
	APIKeyCiphertext []byte `json:"-"`
	APIKey           string `json:"-"`
	HasAPIKey        bool   `json:"has_api_key,omitempty"`
	// Limited works as a Model's does: the list is read from a public address
	// only.
	Limited  bool `json:"-"`
	Discover bool `json:"discover"`
	// ReadAt is when discovery last read the list, and Error why it failed. A
	// failed read changes no model.
	ReadAt *time.Time `json:"read_at,omitempty"`
	Error  string     `json:"error,omitempty"`
	// Skipped are the entries the last read could not add, each with why.
	Skipped []string `json:"skipped"`
}

// ProviderName is what its models hold as their provider.
func (c CustomProvider) ProviderName() string { return CustomProviderPrefix + c.Name }

// CustomProviderName is the name of the custom provider a model's provider
// names, or false when it names a built-in one or none.
func CustomProviderName(provider string) (string, bool) {
	name, ok := strings.CutPrefix(provider, CustomProviderPrefix)
	return name, ok && name != ""
}
