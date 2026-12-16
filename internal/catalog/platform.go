package catalog

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/bespinian/keera-gateway/internal/policy"
)

// PlatformKey is the deployment's own account at a provider. Every
// organisation's models of that provider use it, billed at list price. See
// https://docs.keera.ch/manage/billing/.
type PlatformKey struct {
	APIKey string
	// ProductID completes the endpoint of a provider that needs one, such as
	// Infomaniak.
	ProductID string
}

// Platform is the deployment's provider keys, by provider name.
type Platform map[string]PlatformKey

func (p Platform) Has(provider string) bool {
	_, ok := p[provider]
	return ok
}

// Covers reports whether m is sent with the deployment's key. A subscription
// model is not: each caller's own Claude sign-in pays for it.
func (p Platform) Covers(m policy.Model) bool {
	return p.Has(m.Provider) && !m.Subscription
}

// Lock fixes what a model on the deployment's key may not choose: the
// provider's own endpoint, so the key goes nowhere else, and its list prices.
// It does nothing to a model the key does not cover.
func (p Platform) Lock(m *policy.Model) error {
	if !p.Covers(*m) {
		return nil
	}
	prov, _ := provider(m.Provider)
	known, ok := prov.modelFor(m.Kind, m.BackendModel)
	if !ok {
		return fmt.Errorf("%s is not in the Keera Gateway price table for %s, so it "+
			"cannot be billed on this deployment's key (it knows: %s)",
			m.BackendModel, prov.Name, prov.modelIDs())
	}
	// The table's kind, since the entry may not state one yet.
	endpoint := prov.EndpointFor(known.kindOrChat())
	if prov.NeedsProductID {
		endpoint = strings.ReplaceAll(endpoint, productIDPlaceholder, p[m.Provider].ProductID)
	}
	m.Backends = []string{endpoint}
	m.InputMicrosPerMTok = known.InputMicrosPerMTok
	m.OutputMicrosPerMTok = known.OutputMicrosPerMTok
	m.CachedInputMicrosPerMTok = known.CachedInputMicrosPerMTok
	m.CacheWriteMicrosPerMTok = known.CacheWriteMicrosPerMTok
	m.LongPrompt = known.longPrompt()
	m.AudioMicrosPerMinute = known.AudioMicrosPerMinute
	m.PlatformKey = true
	return nil
}

// AtProvider reports whether every backend of m is on its provider's own
// host, so the usage the backend reports comes from the provider. A model
// without backends, or of no known provider, is not.
func AtProvider(m policy.Model) bool {
	prov, ok := provider(m.Provider)
	if !ok || len(m.Backends) == 0 {
		return false
	}
	hosts := []string{hostOf(prov.Endpoint)}
	for _, e := range prov.Endpoints {
		hosts = append(hosts, hostOf(e))
	}
	for _, b := range m.Backends {
		u, err := url.Parse(strings.TrimSpace(b))
		if err != nil || u.Scheme != "https" || u.User != nil ||
			!slices.Contains(hosts, strings.ToLower(u.Host)) {
			return false
		}
	}
	return true
}

func hostOf(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}
