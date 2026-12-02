package authn

import (
	"strings"
	"time"

	"github.com/bespinian/keera-gateway/internal/auth"
)

// A control key lets an organisation's own application call the control API
// without a person's sign-in. It belongs to the organisation, so it keeps
// working when the person who created it leaves.

// ControlKeyPrefix differs from auth.Prefix and CLITokenPrefix, so a leaked
// control key is easy to spot and an API key is never looked up as one.
const ControlKeyPrefix = "keera_ctl_"

// controlKeyShown is how much of a control key is stored in the clear, as
// for an API key.
const controlKeyShown = len(ControlKeyPrefix) + 6

// ControlKeyLife is how long a control key lasts when its creator does not
// say. It matches an API key's default. Whoever creates one can choose no
// expiry instead.
const ControlKeyLife = 90 * 24 * time.Hour

// NewControlKey mints a control key, its hash and the prefix that is shown.
func NewControlKey() (key string, hash []byte, prefix string) {
	key, hash = newSecret(ControlKeyPrefix)
	return key, hash, key[:controlKeyShown]
}

// WellFormedControlKey reports whether key has the shape NewControlKey gives.
// Anything else is refused without a query.
func WellFormedControlKey(key string) bool {
	rest, ok := strings.CutPrefix(key, ControlKeyPrefix)
	return ok && auth.Encoded32(rest)
}

// KeyRole is what a control key may do in its organisation. It is never an
// operator's: a key belongs to one organisation.
type KeyRole string

const (
	// KeyAdmin does what an administrator of the organisation does.
	KeyAdmin KeyRole = "admin"
	// KeyMember does what a member does. It is nobody, so it has no keys of
	// its own and sees no one's requests.
	KeyMember KeyRole = "member"
	// KeyViewer reads what an administrator reads, and changes nothing.
	KeyViewer KeyRole = "viewer"
)

func (r KeyRole) Valid() bool {
	return r == KeyAdmin || r == KeyMember || r == KeyViewer
}

// ControlKeyPrincipal is the caller a control key is.
func ControlKeyPrincipal(keyID, name, orgID string, role KeyRole) *Principal {
	p := &Principal{
		Via: MethodControlKey, OrgID: orgID, KeyID: keyID, KeyName: name,
		KeyRole: role, Role: RoleMember,
	}
	if role != KeyMember {
		p.Role = RoleAdmin
	}
	return p
}
