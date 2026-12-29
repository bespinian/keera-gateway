package control

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bespinian/keera-gateway/internal/authn"
	"github.com/bespinian/keera-gateway/internal/catalog"
	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/registry"
	"github.com/bespinian/keera-gateway/internal/store"
)

// A custom provider is a backend an organisation's administrators add beside
// the providers Keera Gateway knows. Its models name it as their provider and
// get its backend URL and credential. With discovery on, it reads what the
// backend serves on its /models and keeps a model for each entry, so a server
// whose models change needs no edit here. See
// https://docs.keera.ch/manage/models/#custom-providers.

// DiscoverEvery is how often each custom provider with discovery on reads its
// backend's list. A model deployed on the backend is callable through the
// gateway within it.
const DiscoverEvery = time.Minute

// maxDiscovered bounds the models one read adds, so a backend that lists a
// whole catalogue does not fill the organisation's models.
const maxDiscovered = 200

// listCustomProviders is for anyone in the organisation, as their models are.
// Only its administrators see where they run.
func (s *Server) listCustomProviders(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	orgID, ok := s.queryOrg(w, r, p)
	if !ok {
		return
	}
	providers, err := s.st.ListCustomProviders(r.Context(), orgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	admin := p.CanAdminOrg(orgID)
	for i := range providers {
		if !admin {
			providers[i].Backend = ""
			providers[i].HasAPIKey = false
			providers[i].Error = ""
			providers[i].Skipped = []string{}
		}
		providers[i].APIKeyCiphertext = nil
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": providers})
}

func (s *Server) putCustomProvider(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	orgID, ok := s.adminOrg(w, r, p)
	if !ok {
		return
	}
	var body struct {
		DisplayName string `json:"display_name"`
		Backend     string `json:"backend"`
		Kind        string `json:"kind"`
		Location    string `json:"location"`
		// Discover is a pointer, so leaving it out keeps the stored state, and a
		// new provider starts without discovery.
		Discover *bool `json:"discover"`
		// APIKey is write-only. Nil leaves the stored one alone, and "" clears it.
		APIKey *string `json:"api_key"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	c := policy.CustomProvider{
		OrgID: orgID, Name: r.PathValue("name"), DisplayName: strings.TrimSpace(body.DisplayName),
		Backend: body.Backend, Kind: policy.Kind(body.Kind), Location: body.Location,
	}
	if msg := normalizeCustomProvider(&c); msg != "" {
		badRequest(w, msg)
		return
	}
	credential := trimmedCredential(body.APIKey)
	existing, err := s.st.CustomProvider(r.Context(), orgID, c.Name)
	found, ok := s.replacing(w, err)
	if !ok {
		return
	}
	// The models that follow it are those still on its backend. One an
	// administrator pointed elsewhere keeps its own backend and key.
	var following []policy.Model
	if found && (c.Backend != existing.Backend || body.APIKey != nil) {
		if following, err = s.followingModels(r.Context(), existing); err != nil {
			s.fail(w, err)
			return
		}
	}
	// A stored key, its own or one of its models', only goes to the host it
	// was stored for.
	keyed := existing.HasAPIKey ||
		slices.ContainsFunc(following, func(m policy.Model) bool { return m.HasAPIKey })
	if found && keyed && body.APIKey == nil &&
		!sameOrigins([]string{existing.Backend}, []string{c.Backend}) {
		badRequest(w, keyNotMoved("backend"))
		return
	}
	c.Discover = found && existing.Discover
	if body.Discover != nil {
		c.Discover = *body.Discover
	}
	var cred store.Credential
	if body.APIKey != nil {
		cred = s.sealCredential(store.CustomProviderSecretName(orgID, c.Name), credential)
	}
	if err := s.st.UpsertCustomProvider(r.Context(), c, cred); err != nil {
		s.fail(w, err)
		return
	}
	s.auditf(r, p, orgID, "custom_provider.put", "custom_provider", c.Name, c)
	if body.APIKey != nil {
		s.auditCredential(r, p, orgID, "custom_provider", c.Name, credential)
	}
	// Its models go where it now points, with the credential it now holds.
	if len(following) > 0 {
		if err := s.moveProviderModels(r.Context(), c, following, body.APIKey != nil, credential); err != nil {
			s.fail(w, err)
			return
		}
		s.changed(r, orgID)
	}
	s.readAndReply(w, r, orgID, c.Name)
}

// normalizeCustomProvider tidies a custom provider's fields and says what is
// wrong with it, or "" when nothing is.
func normalizeCustomProvider(c *policy.CustomProvider) string {
	if !policy.ValidAlias(c.Name) {
		return badAlias(c.Name)
	}
	u, ok := cleanURL(c.Backend)
	if !ok {
		return "'backend' must be the http or https URL the models are sent to, such as " +
			"http://vllm.internal:8000/v1; discovery reads the list from it with /models added"
	}
	c.Backend = strings.TrimRight(u, "/")
	c.Kind = policy.Kind(strings.ToLower(strings.TrimSpace(string(c.Kind))))
	if c.Kind == "" {
		c.Kind = policy.KindChat
	}
	if !c.Kind.Valid() {
		return "'kind' must be chat, completion, embedding, rerank, transcription or decision"
	}
	c.Location = strings.ToLower(strings.TrimSpace(c.Location))
	return ""
}

// followingModels are the models of c that are on its backend alone, so a
// change of its backend or key goes to them.
func (s *Server) followingModels(ctx context.Context, c policy.CustomProvider) ([]policy.Model, error) {
	models, err := s.st.ProviderModels(ctx, c.OrgID, c.ProviderName())
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(models, func(m policy.Model) bool {
		return !slices.Equal(m.Backends, []string{c.Backend})
	}), nil
}

// moveProviderModels points models at the custom provider's backend, and,
// when its credential was given, gives each model a copy.
func (s *Server) moveProviderModels(ctx context.Context, c policy.CustomProvider, models []policy.Model,
	setKey bool, credential string,
) error {
	for _, m := range models {
		var cred store.Credential
		if setKey {
			cred = s.sealCredential(store.ModelSecretName(c.OrgID, m.Alias), credential)
		}
		if err := s.st.MoveProviderModel(ctx, c.OrgID, m.Alias, c.ProviderName(), c.Backend, cred); err != nil {
			return err
		}
	}
	return nil
}

// readCustomProviderNow reads the backend's list now, rather than within
// DiscoverEvery.
func (s *Server) readCustomProviderNow(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	orgID, ok := s.adminOrg(w, r, p)
	if !ok {
		return
	}
	s.readAndReply(w, r, orgID, r.PathValue("name"))
}

// readAndReply reads one custom provider's list, if its discovery is on, and
// answers with the provider as the read left it.
func (s *Server) readAndReply(w http.ResponseWriter, r *http.Request, orgID, name string) {
	c, err := s.st.CustomProvider(r.Context(), orgID, name)
	if err != nil {
		s.fail(w, err)
		return
	}
	if c.Discover {
		s.discover(r.Context(), c)
		if c, err = s.st.CustomProvider(r.Context(), orgID, name); err != nil {
			s.fail(w, err)
			return
		}
	}
	c.APIKeyCiphertext = nil
	httpx.WriteJSON(w, http.StatusOK, c)
}

func (s *Server) deleteCustomProvider(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	orgID, ok := s.adminOrg(w, r, p)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if err := s.st.DeleteCustomProvider(r.Context(), orgID, name); err != nil {
		s.fail(w, err)
		return
	}
	s.changed(r, orgID)
	s.deleted(w, r, p, orgID, "custom_provider", name)
}

// customProviderOf reads the custom provider m names, or false when it names
// none. A model may only name one that exists.
func (s *Server) customProviderOf(w http.ResponseWriter, r *http.Request, m policy.Model) (
	c policy.CustomProvider, custom, ok bool,
) {
	name, custom := policy.CustomProviderName(m.Provider)
	if !custom {
		return c, false, true
	}
	c, err := s.st.CustomProvider(r.Context(), m.OrgID, name)
	switch {
	case errors.Is(err, store.ErrNotFound):
		badRequest(w, "this organisation has no custom provider '"+name+"'; add it first")
		return c, true, false
	case err != nil:
		s.fail(w, err)
		return c, true, false
	}
	return c, true, true
}

// providerKey is the custom provider's credential, for a model of it given
// none of its own. It goes only to the provider's host, as a stored key
// does.
func (s *Server) providerKey(c policy.CustomProvider, m policy.Model) (string, bool) {
	if !c.HasAPIKey || !sameOrigins([]string{c.Backend}, m.Backends) {
		return "", false
	}
	key, err := s.opts.Secrets.Open(store.CustomProviderSecretName(c.OrgID, c.Name), c.APIKeyCiphertext)
	return key, err == nil
}

// checkNotDiscovered refuses to delete a model discovery would add back at its
// next read, because the backend still lists it. Turning it off keeps it off.
func (s *Server) checkNotDiscovered(w http.ResponseWriter, r *http.Request, orgID, alias string) bool {
	m, err := s.st.Model(r.Context(), orgID, alias)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return true
	case err != nil:
		s.fail(w, err)
		return false
	}
	name, custom := policy.CustomProviderName(m.Provider)
	if !custom || m.UnlistedAt != nil {
		return true
	}
	c, err := s.st.CustomProvider(r.Context(), orgID, name)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return true
	case err != nil:
		s.fail(w, err)
		return false
	case !c.Discover:
		return true
	}
	conflict(w, "model_discovered", "the custom provider '"+name+"' would add '"+alias+
		"' back, since its backend still lists it; disable the model instead, or turn the "+
		"provider's discovery off first")
	return false
}

// DiscoverModels reads the list of every custom provider whose discovery is
// on.
func (s *Server) DiscoverModels(ctx context.Context) {
	all, err := s.st.LoadDiscoveringProviders(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("loading the custom providers failed", "error", err)
		}
		return
	}
	for _, c := range all {
		if ctx.Err() != nil {
			return
		}
		s.discover(ctx, c)
	}
}

// discover reads one backend's list and brings the custom provider's models
// in line with it: it adds a model for each new entry, turns off those no
// longer listed and on again those listed again. A failed read changes no
// model, so a backend that restarts keeps its models.
func (s *Server) discover(ctx context.Context, c policy.CustomProvider) {
	if len(c.APIKeyCiphertext) > 0 {
		key, err := s.opts.Secrets.Open(store.CustomProviderSecretName(c.OrgID, c.Name), c.APIKeyCiphertext)
		if err != nil {
			s.saveRead(ctx, c, errors.New("its stored API key cannot be read with this "+
				"deployment's KEERA_SECRET_KEY; give the key again"), nil)
			return
		}
		c.APIKey = key
	}
	listed, err := s.opts.Gateway.DiscoverModels(ctx, c)
	if err != nil {
		s.saveRead(ctx, c, err, nil)
		return
	}
	unlock, err := s.st.LockReferences(ctx, c.OrgID)
	if err != nil {
		s.saveRead(ctx, c, err, nil)
		return
	}
	skipped, changed, err := s.applyListed(ctx, c, listed)
	unlock()
	if changed {
		s.announce(ctx, registry.OrgChange(c.OrgID))
	}
	s.saveRead(ctx, c, err, skipped)
}

// applyListed adds, turns off and turns on the provider's models as listed
// says. It returns the entries it could not add, each with why, and whether
// it changed a model. The caller holds LockReferences.
func (s *Server) applyListed(ctx context.Context, c policy.CustomProvider, listed []policy.Listed) (
	skipped []string, changed bool, err error,
) {
	provider := c.ProviderName()
	models, err := s.st.ProviderModels(ctx, c.OrgID, provider)
	if err != nil {
		return nil, false, err
	}
	// Several aliases may name one backend model.
	known := map[string][]policy.Model{}
	for _, m := range models {
		known[m.BackendModel] = append(known[m.BackendModel], m)
	}
	seen := map[string]bool{}
	// madeFrom names the entry each alias of this read was made from, so two
	// entries that make one alias are told apart.
	madeFrom := map[string]string{}
	added := 0
	for _, l := range listed {
		if l.ID == "" || seen[l.ID] {
			continue
		}
		seen[l.ID] = true
		if same, ok := known[l.ID]; ok {
			for _, m := range same {
				on, err := s.st.SetUnlisted(ctx, c.OrgID, m.Alias, provider, false)
				if err != nil {
					return skipped, changed, err
				}
				if on {
					changed = true
					s.auditDiscovery(ctx, c, "model.relisted", m.Alias, l.ID)
				}
			}
			continue
		}
		if added == maxDiscovered {
			skipped = append(skipped, l.ID+": the list has more models than one read adds")
			continue
		}
		m, why := discoveredModel(c, l, s.opts.GatewayFee)
		if why == "" {
			if other, ok := madeFrom[m.Alias]; ok {
				why = "its alias '" + m.Alias + "' is also made from " + other
			}
		}
		if why == "" {
			why, err = s.aliasFree(ctx, c.OrgID, m.Alias)
			if err != nil {
				return skipped, changed, err
			}
		}
		if why != "" {
			skipped = append(skipped, l.ID+": "+why)
			continue
		}
		madeFrom[m.Alias] = l.ID
		var cred store.Credential
		if c.APIKey != "" {
			cred = s.sealCredential(store.ModelSecretName(c.OrgID, m.Alias), c.APIKey)
		}
		ok, err := s.st.AddDiscoveredModel(ctx, m, cred)
		switch {
		case err != nil:
			return skipped, changed, err
		case !ok:
			skipped = append(skipped, l.ID+": '"+m.Alias+"' is already a model")
			continue
		}
		added++
		changed = true
		s.auditDiscovery(ctx, c, "model.discovered", m.Alias, l.ID)
	}
	for _, m := range models {
		if seen[m.BackendModel] {
			continue
		}
		off, err := s.st.SetUnlisted(ctx, c.OrgID, m.Alias, provider, true)
		if err != nil {
			return skipped, changed, err
		}
		if off {
			changed = true
			s.auditDiscovery(ctx, c, "model.unlisted", m.Alias, m.BackendModel)
		}
	}
	return skipped, changed, nil
}

// discoveredModel is the model discovery adds for one entry, or why it cannot
// add one.
func discoveredModel(c policy.CustomProvider, l policy.Listed, fee int64) (policy.Model, string) {
	alias, ok := policy.DiscoveredAlias(l.ID)
	if !ok {
		return policy.Model{}, "no alias can be made of it; add it by hand under an alias of your own"
	}
	m := policy.Model{
		Alias: alias, OrgID: c.OrgID, Kind: cmp.Or(l.Kind, c.Kind),
		Backends: []string{c.Backend}, BackendModel: l.ID, Provider: c.ProviderName(),
		DisplayName: l.DisplayName, Description: l.Description, MaxContext: l.MaxContext,
		Location: c.Location, Enabled: true,
	}
	// Only a chat model states capabilities.
	if m.Kind == policy.KindChat {
		m.Capabilities = slices.Clone(l.Capabilities)
	}
	if err := catalog.CheckModel(&m, m.PriceAtFee(fee)); err != nil {
		return policy.Model{}, err.Error()
	}
	return m, ""
}

// aliasFree says why a discovered model cannot take alias, or "" when it can.
// A model of the same alias is found when it is added.
func (s *Server) aliasFree(ctx context.Context, orgID, alias string) (string, error) {
	_, err := s.st.Router(ctx, orgID, alias)
	switch {
	case err == nil:
		return "'" + alias + "' is already a router", nil
	case !errors.Is(err, store.ErrNotFound):
		return "", err
	}
	return "", nil
}

// saveRead records what a read found. A failure is logged when it is new, so a
// backend that stays down is logged once.
func (s *Server) saveRead(ctx context.Context, c policy.CustomProvider, failure error, skipped []string) {
	msg := ""
	if failure != nil {
		msg = failure.Error()
		if msg != c.Error && ctx.Err() == nil {
			s.log.Warn("a custom provider's discovery could not read its backend's models",
				"org", c.OrgID, "custom_provider", c.Name, "error", msg)
		}
	}
	if err := s.st.SaveDiscoveryRead(context.WithoutCancel(ctx), c.OrgID, c.Name, time.Now(), msg,
		skipped); err != nil {
		s.log.Warn("recording a discovery read failed", "custom_provider", c.Name, "error", err)
	}
}

// auditDiscovery records a change discovery made to a model. The actor names
// the custom provider, since no person made it.
func (s *Server) auditDiscovery(ctx context.Context, c policy.CustomProvider, action, alias, listedAs string) {
	if err := s.st.Audit(ctx, "custom provider "+c.Name, c.OrgID, action, "model", alias,
		map[string]any{"custom_provider": c.Name, "backend_model": listedAs}); err != nil {
		s.log.Warn("writing audit entry failed", "error", err, "action", action)
	}
}
