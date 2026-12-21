package control

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bespinian/keera-gateway/internal/auth"
	"github.com/bespinian/keera-gateway/internal/authn"
	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/id"
	"github.com/bespinian/keera-gateway/internal/store"
)

// Signing up: a sign-in that matched no organisation, through a provider that
// allows it, ends on a screen where the person creates an organisation or
// joins the one that invited them. See https://docs.keera.ch/operate/sign-on/#organisations-and-domains.

// signupCookie carries the sign-up between the callback and that screen. It
// is Strict, because only the panel's own requests may use it.
const signupCookie = "keera_signup"

// signupTTL is how long the screen waits for a choice.
const signupTTL = 30 * time.Minute

// maxOrgName bounds the name a stranger gives an organisation, which
// operators then read in every list.
const maxOrgName = 100

// startSignup keeps what the identity provider said, and sends the browser to
// the sign-up screen.
func (s *Server) startSignup(w http.ResponseWriter, r *http.Request, provider *authn.OIDC,
	identity authn.Identity, invited, redirectTo string,
) {
	sealed := s.sealRefreshToken(identity.ExternalID(), identity.RefreshToken)
	token := auth.RandomToken()
	if err := s.st.CreateSignup(r.Context(), store.Signup{
		TokenHash:  auth.Hash(token),
		Provider:   provider.Name(),
		ExternalID: identity.ExternalID(),
		Email:      identity.Email,
		Name:       identity.Name,
		Role:       string(provider.Mapping().RoleFor(identity.Email, identity.Groups)),
		// Sealed against the identity it belongs to, so it never opens as
		// anybody else's.
		RefreshToken: sealed,
		InvitedOrg:   invited,
		RedirectTo:   redirectTo,
	}, time.Now().Add(signupTTL)); err != nil {
		s.fail(w, err)
		return
	}
	http.SetCookie(w, s.signupStateCookie(token, int(signupTTL.Seconds())))
	http.Redirect(w, r, "/?sign_up=1", http.StatusFound)
}

// signupStateCookie sets signupCookie, or with maxAge -1 removes it.
func (s *Server) signupStateCookie(token string, maxAge int) *http.Cookie {
	return s.cookie(signupCookie, token, httpx.ControlPrefix+"/auth/signup", maxAge,
		http.SameSiteStrictMode)
}

// signupHash reads the sign-up's cookie, or answers that there is none.
func (s *Server) signupHash(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	c, err := r.Cookie(signupCookie)
	if err != nil || c.Value == "" {
		signupGone(w)
		return nil, false
	}
	return auth.Hash(c.Value), true
}

func signupGone(w http.ResponseWriter) {
	unauthorized(w, "signup_expired", "this sign-up has expired or was finished in "+
		"another tab; sign in again")
}

// signupInfo is what the sign-up screen shows: who signed in, and who
// invited them.
func (s *Server) signupInfo(w http.ResponseWriter, r *http.Request) {
	hash, ok := s.signupHash(w, r)
	if !ok {
		return
	}
	su, err := s.st.SignupByToken(r.Context(), hash)
	if errors.Is(err, store.ErrNotFound) {
		signupGone(w)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	// With payments on, a new organisation may give its billing address.
	out := map[string]any{"email": su.Email, "payments": s.opts.Payments != nil}
	if su.InvitedOrg != "" {
		out["invited_org_name"] = su.InvitedOrgName
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// completeSignup creates the organisation, or joins the one that invited the
// person, and signs them in.
func (s *Server) completeSignup(w http.ResponseWriter, r *http.Request) {
	hash, ok := s.signupHash(w, r)
	if !ok {
		return
	}
	var in struct {
		// Join accepts the invitation instead of creating an organisation.
		Join           bool           `json:"join"`
		Name           string         `json:"name"`
		BillingAddress *store.Address `json:"billing_address"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Join {
		in.BillingAddress = nil
	}
	var (
		su      store.Signup
		user    store.User
		created *store.Org
		err     error
	)
	if in.Join {
		su, user, err = s.st.JoinInvitation(r.Context(), hash)
	} else {
		name := strings.TrimSpace(in.Name)
		if name == "" || utf8.RuneCountInString(name) > maxOrgName {
			badRequest(w, "give your organisation a name of up to 100 characters")
			return
		}
		if !s.newAddress(w, in.BillingAddress) {
			return
		}
		var org store.Org
		su, org, user, err = s.createSignedUpOrg(r, hash, name, in.BillingAddress)
		created = &org
	}
	switch {
	case errors.Is(err, store.ErrNotFound) && in.Join:
		// The sign-up or the invitation is gone. Either way, signing in
		// again shows what is there now.
		conflict(w, "invitation_gone",
			"that invitation is no longer there, or the sign-up expired; sign in again")
		return
	case errors.Is(err, store.ErrNotFound):
		signupGone(w)
		return
	case errors.Is(err, store.ErrEmailTaken):
		conflict(w, "already_signed_up",
			"this sign-in already has an account; sign in again to use it")
		return
	case errors.Is(err, errAddressUnavailable):
		addressUnavailable(w)
		return
	case err != nil:
		s.fail(w, err)
		return
	}
	http.SetCookie(w, s.signupStateCookie("", -1))

	s.rememberDirectory(r, user, su.RefreshToken)
	if in.Join {
		// The row's role stands, unless the configuration makes them an
		// operator.
		if err := s.syncRole(r, &user, authn.Role(su.Role)); err != nil {
			s.fail(w, err)
			return
		}
	}
	how := "joined"
	if created != nil {
		how = "created"
		detail := map[string]any{"name": created.Name, "via": "signup", "limited": created.Limited}
		if in.BillingAddress != nil {
			detail["billing_address"] = addressGiven(in.BillingAddress)
		}
		s.auditf(r, actorOf(user), created.ID, "org.create", "org", created.ID, detail)
		// Its models, copied from the template, are for the gateway to serve.
		s.changed(r, created.ID)
	}
	to, ok := s.signedIn(w, r, user, "", store.LoginFlow{RedirectTo: su.RedirectTo},
		map[string]any{"via": "sso", "provider": su.Provider, "signup": how})
	if ok {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"redirect": to})
	}
}

// errAddressUnavailable says PostFinance did not take a new organisation's
// billing address, so the organisation was not created.
var errAddressUnavailable = errors.New("PostFinance did not take the billing address")

// createSignedUpOrg creates a limited organisation with the person as its
// administrator. With an address, PostFinance has it first.
//
// A name somebody else has is not refused: saying so would tell a stranger
// which customers this deployment has. The address is added to make it
// unique, and an operator can rename it.
func (s *Server) createSignedUpOrg(r *http.Request, hash []byte, name string,
	address *store.Address,
) (store.Signup, store.Org, store.User, error) {
	org := store.Org{ID: id.New("org"), Name: name, Limited: true}
	customer, err := s.newOrgCustomer(r.Context(), org.ID, name, address)
	if err != nil {
		s.log.Error("saving a new organisation's billing address at PostFinance failed",
			"error", err)
		return store.Signup{}, org, store.User{}, errAddressUnavailable
	}
	su, created, user, err := s.st.SignUp(r.Context(), hash, org, s.opts.Template)
	if errors.Is(err, store.ErrOrgNameTaken) {
		org.Name = name + " (" + su.Email + ")"
		su, created, user, err = s.st.SignUp(r.Context(), hash, org, s.opts.Template)
	}
	if err != nil {
		s.dropCustomer(r.Context(), customer)
	}
	return su, created, user, err
}
