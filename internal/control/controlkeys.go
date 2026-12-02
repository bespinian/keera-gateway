package control

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/bespinian/keera-gateway/internal/auth"
	"github.com/bespinian/keera-gateway/internal/authn"
	"github.com/bespinian/keera-gateway/internal/httpx"
	"github.com/bespinian/keera-gateway/internal/id"
	"github.com/bespinian/keera-gateway/internal/policy"
	"github.com/bespinian/keera-gateway/internal/store"
)

// Control keys let an organisation's own applications call this API. People
// manage them: a key that could create keys would outlive its own
// revocation.

// keyLifetime is how long a new control key lasts, on create and on rotate.
type keyLifetime struct {
	ExpiresIn *int64     `json:"expires_in_seconds"`
	ExpiresAt *time.Time `json:"expires_at"`
	// NeverExpires turns the default lifetime off.
	NeverExpires bool `json:"never_expires"`
}

// expiry is when the new key lapses, nil for never. said is false when the
// request names no lifetime, so the caller picks the default.
func (l keyLifetime) expiry(w http.ResponseWriter) (at *time.Time, said, ok bool) {
	if l.NeverExpires {
		if l.ExpiresIn != nil || l.ExpiresAt != nil {
			badRequest(w, "send 'never_expires' or a lifetime, not both")
			return nil, true, false
		}
		return nil, true, true
	}
	at, ok = keyExpiry(w, l.ExpiresIn, l.ExpiresAt)
	return at, at != nil, ok
}

// controlKeyRequest is the body of POST /v1/control-keys.
type controlKeyRequest struct {
	OrgID string        `json:"org_id"`
	Name  string        `json:"name"`
	Role  authn.KeyRole `json:"role"`
	keyLifetime
}

func (in *controlKeyRequest) check() error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return errors.New("'name' is required: say what the key is for, such as the " +
			"application that holds it; the audit log names the key by it")
	}
	if !in.Role.Valid() {
		return errors.New("'role' must be admin, member or viewer")
	}
	return nil
}

// personOnly refuses a control key, for the routes that manage them.
func personOnly(w http.ResponseWriter, p *authn.Principal, what string) bool {
	if p.Via == authn.MethodControlKey {
		forbid(w, "a control key cannot "+what+" control keys; an administrator does "+
			"that in the panel or with 'keera control-key'")
		return false
	}
	return true
}

// controlKeyToManage reads the key named in the path, for a caller who may
// manage it: a person administering its organisation.
func (s *Server) controlKeyToManage(w http.ResponseWriter, r *http.Request, p *authn.Principal,
	verb string,
) (store.ControlKey, bool) {
	if !personOnly(w, p, verb) {
		return store.ControlKey{}, false
	}
	k, err := s.st.ControlKeyByID(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return k, false
	}
	return k, s.requireOwnerAdmin(w, p, k.OrgID)
}

func (s *Server) createControlKey(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	if !personOnly(w, p, "create") {
		return
	}
	var in controlKeyRequest
	if !readJSON(w, r, &in) {
		return
	}
	if err := in.check(); err != nil {
		badRequest(w, err.Error())
		return
	}
	orgID, ok := s.orgToAdmin(w, p, in.OrgID)
	if !ok {
		return
	}
	k := store.ControlKey{
		ID: id.New("ckey"), OrgID: orgID, Name: in.Name, Role: string(in.Role),
		CreatedBy: p.Actor(),
	}
	var said bool
	if k.ExpiresAt, said, ok = in.expiry(w); !ok {
		return
	}
	if !said {
		end := time.Now().Add(authn.ControlKeyLife)
		k.ExpiresAt = &end
	}
	secret, hash, prefix := authn.NewControlKey()
	k.Prefix = prefix
	k, err := s.st.CreateControlKey(r.Context(), k, hash)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.auditf(r, p, orgID, "control_key.create", "control_key", k.ID, map[string]any{
		"name": k.Name, "role": k.Role, "prefix": k.Prefix, "expires_at": k.ExpiresAt,
	})
	// The secret is returned exactly once. Nothing stores it.
	httpx.WriteJSON(w, http.StatusCreated, struct {
		store.ControlKey
		Key string `json:"key"`
	}{ControlKey: k, Key: secret})
}

func (s *Server) listControlKeys(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	orgID, ok := s.adminOrg(w, r, p)
	if !ok {
		return
	}
	keys, err := s.st.ControlKeys(r.Context(), orgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": keys})
}

// renameControlKey is for whoever may revoke the key. Later audit entries
// name it by its new name; its id stays the same.
func (s *Server) renameControlKey(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	var in struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		badRequest(w, "send the new 'name'; it cannot be empty")
		return
	}
	k, ok := s.controlKeyToManage(w, r, p, "rename")
	if !ok {
		return
	}
	old, err := s.st.RenameControlKey(r.Context(), writeOrg(p), k.ID, name)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.auditf(r, p, k.OrgID, "control_key.rename", "control_key", k.ID,
		map[string]any{"from": old, "to": name})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"id": k.ID, "name": name})
}

// rotateControlKey replaces a key with a new one of the same role, and revokes
// it at once, as for an API key. To switch with no outage, create a new key
// and revoke the old one once the application uses the new one.
func (s *Server) rotateControlKey(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	var in struct {
		Name string `json:"name"`
		keyLifetime
	}
	if !readJSON(w, r, &in) {
		return
	}
	old, ok := s.controlKeyToManage(w, r, p, "rotate")
	if !ok {
		return
	}
	next := store.ControlKey{
		ID: id.New("ckey"), Name: strings.TrimSpace(in.Name), CreatedBy: p.Actor(),
	}
	var said bool
	if next.ExpiresAt, said, ok = in.expiry(w); !ok {
		return
	}
	secret, hash, prefix := authn.NewControlKey()
	next.Prefix = prefix
	next, err := s.st.RotateControlKey(r.Context(), writeOrg(p), old.ID, next, hash, !said)
	if errors.Is(err, policy.ErrKeyRevoked) {
		conflict(w, "key_revoked",
			"that control key was already revoked, so there is nothing to rotate; create a new one")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.auditf(r, p, next.OrgID, "control_key.rotate", "control_key", next.ID, map[string]any{
		"replaced_key_id": old.ID, "name": next.Name, "role": next.Role,
		"prefix": next.Prefix, "expires_at": next.ExpiresAt,
	})
	// The secret is returned exactly once, as on create.
	httpx.WriteJSON(w, http.StatusCreated, struct {
		store.ControlKey
		Key           string `json:"key"`
		ReplacedKeyID string `json:"replaced_key_id"`
	}{ControlKey: next, Key: secret, ReplacedKeyID: old.ID})
}

func (s *Server) revokeControlKey(w http.ResponseWriter, r *http.Request, p *authn.Principal) {
	k, ok := s.controlKeyToManage(w, r, p, "revoke")
	if !ok {
		return
	}
	revoked, err := s.st.RevokeControlKey(r.Context(), writeOrg(p), k.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !revoked {
		conflict(w, "key_revoked", "that control key was already revoked")
		return
	}
	s.auditf(r, p, k.OrgID, "control_key.revoke", "control_key", k.ID,
		map[string]any{"name": k.Name, "role": k.Role})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"id": k.ID, "revoked": true})
}

// controlKeyPrincipal resolves a control key sent as a bearer credential.
func (s *Server) controlKeyPrincipal(r *http.Request, key string) (*authn.Principal, error) {
	if !authn.WellFormedControlKey(key) {
		return nil, authn.ErrUnauthenticated
	}
	k, err := s.st.LookupControlKey(r.Context(), auth.Hash(key))
	if err != nil {
		return nil, authn.ErrUnauthenticated
	}
	return authn.ControlKeyPrincipal(k.ID, k.Name, k.OrgID, authn.KeyRole(k.Role)), nil
}
