package control

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/bespinian/keera-gateway/internal/authn"
	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/store"
)

// guardrailScope reads the scope a guardrail route names, finds the
// organisation and project above it, and checks that the caller may read it,
// or with admin change it. Another tenant's scope answers 404, not 403, so ids
// cannot be probed.
func (s *Server) guardrailScope(w http.ResponseWriter, r *http.Request, p *authn.Principal,
	admin bool,
) (scope policy.ScopeType, scopeID, orgID, projectID string, ok bool) {
	scope, scopeID = policy.ScopeType(r.PathValue("scope")), r.PathValue("id")
	switch scope {
	case policy.ScopeOrg, policy.ScopeProject, policy.ScopeKey:
	default:
		badRequest(w, "the scope in the path must be org, project or key")
		return
	}
	orgID, projectID, err := s.scopeChain(r.Context(), scope, scopeID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if admin {
		ok = s.requireOwnerAdmin(w, p, orgID)
	} else {
		ok = s.requireOwnerRead(w, p, orgID)
	}
	return
}

// storedLimits reads one scope's guardrail, or the empty one if it has none.
func (s *Server) storedLimits(ctx context.Context, scope policy.ScopeType, id string) (policy.Limits, error) {
	lim, err := s.st.GetGuardrail(ctx, scope, id)
	if errors.Is(err, store.ErrNotFound) {
		return policy.Limits{}, nil
	}
	return lim, err
}

// chainLimits reads the organisation's and the project's guardrails. project
// is nil without a project.
func (s *Server) chainLimits(ctx context.Context, orgID, projectID string) (
	org policy.Limits, project *policy.Limits, err error,
) {
	if org, err = s.storedLimits(ctx, policy.ScopeOrg, orgID); err != nil || projectID == "" {
		return org, nil, err
	}
	lim, err := s.storedLimits(ctx, policy.ScopeProject, projectID)
	return org, &lim, err
}

// maxSystemPromptBytes bounds a scope's standing instruction. It is added to
// and charged on every chat request, so a pasted handbook would quietly cost
// money.
const maxSystemPromptBytes = 16 << 10

// checkSystemPrompt trims a scope's standing instruction in place and reports
// whether it fits, with its size for the refusal.
//
// An emptied field becomes nil, not "", so a scope that says nothing never
// looks like one that says something.
func checkSystemPrompt(lim *policy.Limits) (size int, ok bool) {
	if lim.SystemPrompt == nil {
		return 0, true
	}
	trimmed := strings.TrimSpace(*lim.SystemPrompt)
	switch {
	case len(trimmed) > maxSystemPromptBytes:
		return len(trimmed), false
	case trimmed == "":
		lim.SystemPrompt = nil
	default:
		lim.SystemPrompt = &trimmed
	}
	return len(trimmed), true
}

func (s *Server) getGuardrails(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	scope, scopeID, _, _, ok := s.guardrailScope(w, r, p, false)
	if !ok {
		return
	}
	lim, err := s.storedLimits(r.Context(), scope, scopeID)
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, lim)
}

// EffectiveLevel is one level of the chain above a scope, with what it sets
// on its own.
type EffectiveLevel struct {
	Type   policy.ScopeType `json:"type"`
	ID     string           `json:"id"`
	Name   string           `json:"name,omitempty"`
	Limits policy.Limits    `json:"limits"`
}

// Effective is what a request against a scope actually meets: every level's
// guardrails, and what they combine to. It answers "why is this key refused".
//
// Rate limits and budgets stay per level, because each level is enforced on its
// own.
type Effective struct {
	Type   policy.ScopeType `json:"type"`
	ID     string           `json:"id"`
	Levels []EffectiveLevel `json:"levels"`
	// AllowedModels nil means every enabled model. An empty list means none.
	AllowedModels []string `json:"allowed_models"`
	// AllowedLocations nil means models may run anywhere.
	AllowedLocations []string `json:"allowed_locations"`
	SystemPrompt     string   `json:"system_prompt,omitempty"`
	Filters          []string `json:"filters,omitempty"`
	// AllowedTools nil means every tool of every MCP server.
	AllowedTools []string       `json:"allowed_tools"`
	Scopes       []policy.Scope `json:"scopes"`
}

// effectiveGuardrails answers with the chain above a scope, combined as the
// gateway combines it.
func (s *Server) effectiveGuardrails(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	scope, scopeID, orgID, projectID, ok := s.guardrailScope(w, r, p, false)
	if !ok {
		return
	}
	out, err := s.effective(r.Context(), scope, scopeID, orgID, projectID)
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// scopeChain finds the organisation and project above a scope. It does not
// check access: the caller checks the organisation it returns, so another
// tenant's guardrails cannot be reached by guessing an id.
func (s *Server) scopeChain(ctx context.Context, scope policy.ScopeType, scopeID string) (
	orgID, projectID string, err error,
) {
	switch scope {
	case policy.ScopeOrg:
		_, err := s.st.OrgByID(ctx, scopeID)
		return scopeID, "", err
	case policy.ScopeProject:
		orgID, err := s.st.ProjectOrg(ctx, scopeID)
		return orgID, scopeID, err
	default: // policy.ScopeKey; guardrailScope refuses any other.
		o, err := s.st.KeyOwnerOf(ctx, scopeID)
		return o.OrgID, o.ProjectID, err
	}
}

// effective reads every level above a scope and combines them. orgID and
// projectID come from scopeChain.
func (s *Server) effective(ctx context.Context, scope policy.ScopeType,
	scopeID, orgID, projectID string,
) (Effective, error) {
	org, project, err := s.chainLimits(ctx, orgID, projectID)
	if err != nil {
		return Effective{}, err
	}
	// The key level exists only when a key was asked about.
	var own *policy.Limits
	key := policy.Key{OrgID: orgID, ProjectID: projectID}
	if scope == policy.ScopeKey {
		lim, err := s.storedLimits(ctx, policy.ScopeKey, scopeID)
		if err != nil {
			return Effective{}, err
		}
		own = &lim
		key.ID = scopeID
	}

	res := policy.Resolve(key, &org, project, own)
	// Resolve always ends with a key level, because a real request has a key.
	// For an org or project there is none, so that level is dropped.
	if scope != policy.ScopeKey {
		res.Scopes = slices.DeleteFunc(res.Scopes, func(sc policy.Scope) bool {
			return sc.Type == policy.ScopeKey
		})
	}

	out := Effective{
		Type: scope, ID: scopeID,
		Levels:           []EffectiveLevel{s.effectiveLevel(ctx, policy.ScopeOrg, orgID, org)},
		AllowedModels:    res.AllowedModels,
		AllowedLocations: res.AllowedLocations,
		SystemPrompt:     res.SystemPrompt,
		Filters:          res.Filters,
		AllowedTools:     res.AllowedTools,
		Scopes:           res.Scopes,
	}
	if project != nil {
		out.Levels = append(out.Levels, s.effectiveLevel(ctx, policy.ScopeProject, projectID, *project))
	}
	if own != nil {
		out.Levels = append(out.Levels, s.effectiveLevel(ctx, policy.ScopeKey, scopeID, *own))
	}
	return out, nil
}

// effectiveLevel names one level. A name that cannot be read is left out.
func (s *Server) effectiveLevel(ctx context.Context, t policy.ScopeType, id string,
	lim policy.Limits,
) EffectiveLevel {
	name, _ := s.st.ScopeName(ctx, t, id)
	return EffectiveLevel{Type: t, ID: id, Name: name, Limits: lim}
}

// locationProblem says what is wrong with a guardrail's locations, or "". It
// writes them as models name theirs, once each.
func locationProblem(lim *policy.Limits) string {
	if lim.AllowedLocations == nil {
		return ""
	}
	out := []string{}
	for _, loc := range lim.AllowedLocations {
		loc = strings.ToLower(strings.TrimSpace(loc))
		if !policy.ValidLocation(loc) {
			return "'" + loc + "' is not a location; name one as models do, such as ch, eu, " +
				"usa or onprem"
		}
		if !slices.Contains(out, loc) {
			out = append(out, loc)
		}
	}
	lim.AllowedLocations = out
	return ""
}

// checkFilterLocations refuses a guardrail whose locations leave out the model
// or endpoint of a filter the scope runs. A filter reads requests before anything is
// redacted, so the gateway would refuse every request rather than send it
// there. Saying so now beats finding out from the refusals.
func (s *Server) checkFilterLocations(w http.ResponseWriter, r *http.Request,
	scope policy.ScopeType, scopeID, orgID, projectID string, lim policy.Limits,
) bool {
	if lim.AllowedLocations == nil {
		return true
	}
	org, project, err := s.chainLimits(r.Context(), orgID, projectID)
	if err != nil {
		s.fail(w, err)
		return false
	}
	var own *policy.Limits
	switch scope {
	case policy.ScopeOrg:
		org, project = lim, nil
	case policy.ScopeProject:
		project = &lim
	default:
		own = &lim
	}
	key := policy.Key{ID: scopeID, OrgID: orgID, ProjectID: projectID}
	res := policy.Resolve(key, &org, project, own)
	var outside []string
	for _, alias := range res.Filters {
		f, err := s.st.Filter(r.Context(), orgID, alias)
		if errors.Is(err, store.ErrNotFound) || (err == nil && !f.SendsOut()) {
			continue
		}
		if err != nil {
			s.fail(w, err)
			return false
		}
		if f.Mode == policy.FilterModeEndpoint {
			if loc := f.EndpointLocation(); !res.AllowsLocation(loc) {
				outside = append(outside, "'"+alias+"' (an endpoint in "+cmp.Or(loc, "no known location")+")")
			}
			continue
		}
		m, err := s.st.Model(r.Context(), orgID, f.Model)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.fail(w, err)
			return false
		}
		if err != nil || !res.AllowsLocation(m.Location) {
			outside = append(outside, "'"+alias+"' (on "+f.Model+", in "+cmp.Or(m.Location, "no known location")+")")
		}
	}
	if len(outside) == 0 {
		return true
	}
	conflict(w, "filter_location_not_allowed", "these locations leave out the filter "+
		strings.Join(outside, ", ")+", which this scope runs. A filter reads a request before "+
		"anything is redacted from it, so every request would be refused rather than sent "+
		"there. Point the filter at a model or endpoint inside the locations, or allow its "+
		"location")
	return false
}

// countProblem says what is wrong with a guardrail's rate limits and budgets,
// or "". It fills in missing periods, so a stored limit always says what it
// counts over.
//
// Each period takes one of each: of two over the same window, only the
// smaller would ever count.
func countProblem(lim *policy.Limits) string {
	rates := map[policy.Period]bool{}
	for i := range lim.RateLimits {
		rl := &lim.RateLimits[i]
		if why := rl.Problem(); why != "" {
			return "a rate limit " + why
		}
		if rl.Period = rl.Per(); rates[rl.Period] {
			return "two rate limits count per " + string(rl.Period) + "; keep one"
		}
		rates[rl.Period] = true
	}
	budgets := map[policy.Period]bool{}
	for i := range lim.Budgets {
		b := &lim.Budgets[i]
		if why := b.Problem(); why != "" {
			return "a budget " + why
		}
		if b.Period = b.Per(); budgets[b.Period] {
			return "two budgets reset per " + string(b.Period) + "; keep one"
		}
		budgets[b.Period] = true
	}
	return ""
}

func (s *Server) putGuardrails(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	scope, scopeID, owner, projectID, ok := s.guardrailScope(w, r, p, true)
	if !ok {
		return
	}
	// A key that ended never applies its guardrail again, so a change would
	// look like it does something when it does not.
	if scope == policy.ScopeKey {
		switch err := s.st.KeyEnded(r.Context(), scopeID); {
		case errors.Is(err, policy.ErrKeyRevoked):
			conflict(w, "key_revoked", "that key was revoked, so its guardrails no longer apply "+
				"and cannot be changed")
			return
		case errors.Is(err, policy.ErrKeyExpired):
			conflict(w, "key_expired", "that key expired, so its guardrails no longer apply "+
				"and cannot be changed")
			return
		case err != nil:
			s.fail(w, err)
			return
		}
	}

	var lim policy.Limits
	if !readJSON(w, r, &lim) {
		return
	}
	if msg := countProblem(&lim); msg != "" {
		badRequest(w, msg)
		return
	}
	if msg := locationProblem(&lim); msg != "" {
		badRequest(w, msg)
		return
	}
	if size, ok := checkSystemPrompt(&lim); !ok {
		badRequest(w, fmt.Sprintf("'system_prompt' is %d bytes; the limit is %d, because this text is "+
			"sent and charged on every request this scope makes", size, maxSystemPromptBytes))
		return
	}
	// Held until the guardrail is stored, so nothing the checks find is
	// deleted in between.
	unlock, err := s.st.LockReferences(r.Context(), owner)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer unlock()
	if !s.checkGuardrailFilters(w, r, owner, &lim) || !s.checkAllowList(w, r, scope, owner, &lim) ||
		!s.checkAllowedTools(w, r, owner, &lim) ||
		!s.checkFilterLocations(w, r, scope, scopeID, owner, projectID, lim) {
		return
	}
	if err := s.st.PutGuardrail(r.Context(), scope, scopeID, lim); err != nil {
		s.fail(w, err)
		return
	}
	s.auditf(r, p, owner, "guardrail.put", string(scope), scopeID, lim)
	s.changed(r, owner)
	httpx.WriteJSON(w, http.StatusOK, lim)
}
