package control

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bespinian/keera-gateway/internal/authn"
	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/id"
	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/store"
)

func (s *Server) createOrg(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	if !operatorOnly(w, p, "create an organisation") {
		return
	}
	var in struct {
		Name           string         `json:"name"`
		EmailDomain    string         `json:"email_domain"`
		BillingAddress *store.Address `json:"billing_address"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	name, ok := requiredName(w, in.Name)
	if !ok || !s.newAddress(w, in.BillingAddress) {
		return
	}
	domain, err := policy.CleanEmailDomain(in.EmailDomain)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	org := store.Org{ID: id.New("org"), Name: name, EmailDomain: domain}
	// PostFinance has the address before the organisation exists, so it is
	// not created without it.
	customer, err := s.newOrgCustomer(r.Context(), org.ID, name, in.BillingAddress)
	if err != nil {
		s.log.Error("saving a new organisation's billing address at PostFinance failed",
			"error", err)
		addressUnavailable(w)
		return
	}
	org, err = s.st.CreateOrg(r.Context(), org, s.opts.Template)
	if err != nil {
		s.dropCustomer(r.Context(), customer)
		s.failOrg(w, err)
		return
	}
	s.auditf(r, p, org.ID, "org.create", "org", org.ID, struct {
		store.Org
		BillingAddress string `json:"billing_address,omitempty"`
	}{org, addressGiven(in.BillingAddress)})
	// Its models, copied from the template, are for the gateway to serve now.
	s.changed(r, org.ID)
	httpx.WriteJSON(w, http.StatusCreated, org)
}

func (s *Server) listOrgs(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	// Stats are asked for, because the CLI lists organisations only to find
	// one.
	withStats := httpx.Flag(r.URL.Query(), "stats")
	if withStats && !p.Unrestricted() {
		forbid(w, "only an operator can see the stats of organisations")
		return
	}
	orgs, err := s.st.ListOrgs(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	// A caller bound to one organisation sees only that one. Filtering rather
	// than refusing saves the panel a second code path.
	if !p.Unrestricted() {
		orgs = slices.DeleteFunc(orgs, func(o store.Org) bool { return o.ID != p.OrgID })
	}
	if !withStats {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": orgs})
		return
	}
	stats, err := s.st.OrgStats(r.Context(), time.Now().UTC().AddDate(0, 0, -(statsDays-1)))
	if err != nil {
		s.fail(w, err)
		return
	}
	type orgWithStats struct {
		store.Org
		Stats store.OrgStats `json:"stats"`
	}
	out := make([]orgWithStats, len(orgs))
	for i, o := range orgs {
		out[i] = orgWithStats{o, stats[o.ID]}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": out, "stats_days": statsDays})
}

// statsDays is how many UTC days, today included, an organisation's stats
// count requests over.
const statsDays = 7

func (s *Server) updateOrg(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	if !operatorOnly(w, p, "change an organisation") {
		return
	}
	var in struct {
		Name        *string `json:"name"`
		EmailDomain *string `json:"email_domain"`
		// Limited false lifts the limit of an organisation that signed up.
		Limited *bool `json:"limited"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Name == nil && in.EmailDomain == nil && in.Limited == nil {
		badRequest(w, "send 'name', 'email_domain' or 'limited'; an empty 'email_domain' clears it")
		return
	}
	if !renamed(w, in.Name) {
		return
	}
	if in.EmailDomain != nil {
		domain, err := policy.CleanEmailDomain(*in.EmailDomain)
		if err != nil {
			badRequest(w, err.Error())
			return
		}
		in.EmailDomain = &domain
	}
	orgID := r.PathValue("id")
	org, err := s.st.UpdateOrg(r.Context(), orgID,
		store.OrgChange{Name: in.Name, EmailDomain: in.EmailDomain, Limited: in.Limited})
	if err != nil {
		s.failOrg(w, err)
		return
	}
	s.auditf(r, p, orgID, "org.update", "org", orgID, org)
	if in.Limited != nil {
		// What the organisation's models may reach changed.
		s.changed(r, orgID)
	}
	httpx.WriteJSON(w, http.StatusOK, org)
}

// failOrg answers a name or domain another organisation already holds with a
// message that says so, instead of a generic internal error.
func (s *Server) failOrg(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrOrgNameTaken):
		conflict(w, "org_name_taken",
			"another organisation already has that name")
	case errors.Is(err, store.ErrDomainTaken):
		conflict(w, "domain_taken",
			"that email domain belongs to another organisation; "+
				"one domain places sign-ins in one organisation, so it can only be set on one")
	default:
		s.fail(w, err)
	}
}

func (s *Server) deleteOrg(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	orgID := r.PathValue("id")
	var allow func(store.OrgTies) error
	switch {
	// Deleting your own organisation would delete your own account and
	// session, and maybe the last operator with them. This is a guard, not a
	// permission: another operator, or the operator key, can still do it.
	case p.Unrestricted() && p.OrgID != "" && p.OrgID == orgID:
		forbid(w, "you cannot delete the organisation you are signed in to; "+
			"use another operator's account or the operator key")
		return
	case p.Unrestricted():
		// An operator deletes whatever binds it, too.
	case p.CanAdminOrg(orgID):
		// An administrator may delete their own, so one that signed up can
		// leave without asking. It cannot be undone and takes every member's
		// account, so it needs a fresh sign-in in the panel, and what still
		// binds it to the deployment is left for the operator to settle.
		if !signedInJustNow(w, p, "delete your organisation") {
			return
		}
		giveUp := httpx.Flag(r.URL.Query(), "give_up_credit")
		allow = func(t store.OrgTies) error { return tiesRefusal(t, giveUp) }
	default:
		forbid(w, "only an operator, or an administrator of the organisation, can delete it")
		return
	}
	gone, err := s.st.DeleteOrgIf(r.Context(), orgID, allow)
	var tie *tied
	if errors.As(err, &tie) {
		conflict(w, tie.code, tie.msg)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if gone.CardToken != 0 && s.opts.Payments != nil {
		s.deleteToken(r.Context(), s.opts.Payments, gone.CardToken)
	}
	s.auditf(r, p, orgID, "org.delete", "org", orgID, gone)
	// Every key of the tenant is gone, so the gateways must drop them now.
	s.changed(r, orgID)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"id": gone.ID, "name": gone.Name, "deleted": true,
		"projects": gone.Projects, "users": gone.Users, "keys": gone.Keys,
	})
}

// tied is what keeps an administrator from deleting their organisation.
type tied struct{ code, msg string }

func (t *tied) Error() string { return t.msg }

// tiesRefusal says why ties keep an administrator from deleting their
// organisation, or nil when nothing does. Credit left over is given up only
// when they say so.
func tiesRefusal(t store.OrgTies, giveUpCredit bool) error {
	const ask = "; ask the deployment's operator to delete it"
	switch {
	case t.Operators > 0:
		// Deleting it would delete them, and perhaps the last operator.
		return &tied{"operator_in_org", "an operator's account is in this organisation" + ask}
	case t.Invoiced:
		return &tied{"org_invoiced", "this organisation is billed by invoice" + ask}
	case t.Charges > 0:
		return &tied{"org_has_charges", "this organisation has recurring charges" + ask}
	case t.PendingPayments > 0:
		return &tied{"payment_pending", "a payment of this organisation is still under way; " +
			"wait until it is paid or failed"}
	case t.BalanceMicros < 0:
		return &tied{"credit_owed", "this organisation owes CHF " +
			policy.FormatAmount(-t.BalanceMicros) + ask}
	case t.BalanceMicros > 0 && !giveUpCredit:
		return &tied{"credit_left", "this organisation has CHF " +
			policy.FormatAmount(t.BalanceMicros) + " of credit, which deleting it gives up; " +
			"send give_up_credit=1 to delete it anyway, or ask the deployment's operator " +
			"about a refund"}
	}
	return nil
}

// requiredName trims a name that must be given, and refuses one left empty.
func requiredName(w http.ResponseWriter, name string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		badRequest(w, "'name' cannot be empty")
		return "", false
	}
	return name, true
}

// renamed trims the new name a change sends, and refuses one left empty. Nil
// keeps the name.
func renamed(w http.ResponseWriter, name *string) bool {
	if name == nil {
		return true
	}
	*name = strings.TrimSpace(*name)
	if *name == "" {
		badRequest(w, "'name' cannot be empty")
		return false
	}
	return true
}
