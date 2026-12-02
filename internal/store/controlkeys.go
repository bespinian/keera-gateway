package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/bespinian/keera-gateway/internal/policy"
)

// ControlKey is an organisation's key to the control API. The schema says
// why it is not an API key.
type ControlKey struct {
	ID        string    `json:"id"`
	OrgID     string    `json:"org_id"`
	Name      string    `json:"name"`
	Role      string    `json:"role"`
	Prefix    string    `json:"prefix"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	// ExpiresAt is nil for a key that does not expire.
	ExpiresAt  *time.Time `json:"expires_at"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

// State is the word a screen shows for a key at now, as for an API key.
func (k ControlKey) State(now time.Time) string {
	return KeyInfo{RevokedAt: k.RevokedAt, ExpiresAt: k.ExpiresAt}.State(now)
}

// controlKeyUseStep is how stale last_used_at may get before a use writes it
// again.
const controlKeyUseStep = time.Minute

const controlKeyColumns = `id, org_id, name, role, prefix, created_by, created_at,
	expires_at, revoked_at, last_used_at`

func controlKeyTargets(k *ControlKey) []any {
	return []any{
		&k.ID, &k.OrgID, &k.Name, &k.Role, &k.Prefix, &k.CreatedBy,
		&k.CreatedAt, &k.ExpiresAt, &k.RevokedAt, &k.LastUsedAt,
	}
}

// CreateControlKey stores a key under its hash.
func (s *Store) CreateControlKey(ctx context.Context, k ControlKey, hash []byte) (ControlKey, error) {
	return insertControlKey(ctx, s.pool, k, hash)
}

func insertControlKey(ctx context.Context, db querier, k ControlKey, hash []byte) (ControlKey, error) {
	err := db.QueryRow(ctx, `INSERT INTO control_keys
		(id, org_id, name, role, key_hash, prefix, created_by, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+controlKeyColumns,
		k.ID, k.OrgID, k.Name, k.Role, hash, k.Prefix, k.CreatedBy, k.ExpiresAt,
	).Scan(controlKeyTargets(&k)...)
	return k, err
}

// ControlKeys lists an organisation's keys, the newest first, revoked ones
// included.
func (s *Store) ControlKeys(ctx context.Context, orgID string) ([]ControlKey, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+controlKeyColumns+`
		FROM control_keys WHERE org_id = $1 ORDER BY created_at DESC, id DESC`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []ControlKey{}
	for rows.Next() {
		var k ControlKey
		if err := rows.Scan(controlKeyTargets(&k)...); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// ControlKeyByID reads one key, revoked or not.
func (s *Store) ControlKeyByID(ctx context.Context, id string) (ControlKey, error) {
	var k ControlKey
	err := s.pool.QueryRow(ctx, `SELECT `+controlKeyColumns+` FROM control_keys WHERE id = $1`,
		id).Scan(controlKeyTargets(&k)...)
	return k, notFound(err)
}

// RenameControlKey changes what a key is called and returns the name it had.
// A revoked key can be renamed too: the audit log names it.
func (s *Store) RenameControlKey(ctx context.Context, orgID, id, name string) (old string, err error) {
	err = s.pool.QueryRow(ctx, `UPDATE control_keys k SET name = $2
		FROM control_keys was WHERE k.id = $1 AND was.id = k.id AND `+inOrg("k.org_id", "$3")+`
		RETURNING was.name`, id, name, orgID).Scan(&old)
	return old, notFound(err)
}

// RotateControlKey replaces the key oldID with next in one transaction: next
// gets the old key's organisation and role, and the old key is revoked. An
// empty next.Name keeps the old name. With keepLifetime, next lasts as long
// as the old key was given, counted from now, or never expires if the old one
// did not; otherwise next.ExpiresAt stands, nil for no expiry.
//
// Doing it in steps could leave both keys live.
func (s *Store) RotateControlKey(ctx context.Context, orgID, oldID string, next ControlKey,
	hash []byte, keepLifetime bool,
) (ControlKey, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var old ControlKey
		err := tx.QueryRow(ctx, `SELECT `+controlKeyColumns+` FROM control_keys
			WHERE id = $1 AND `+inOrg("org_id", "$2")+` FOR UPDATE`, oldID, orgID).
			Scan(controlKeyTargets(&old)...)
		if err != nil {
			return notFound(err)
		}
		if old.RevokedAt != nil {
			return policy.ErrKeyRevoked
		}
		next.OrgID, next.Role = old.OrgID, old.Role
		if next.Name == "" {
			next.Name = old.Name
		}
		// The lifetime, not the date: a key rotated a week before it lapses
		// should not get a replacement that lapses in a week.
		if keepLifetime {
			next.ExpiresAt = nil
			if old.ExpiresAt != nil {
				t := sameLifetime(old.CreatedAt, *old.ExpiresAt, time.Now())
				next.ExpiresAt = &t
			}
		}
		if next, err = insertControlKey(ctx, tx, next, hash); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE control_keys SET revoked_at = now() WHERE id = $1", oldID)
		return err
	})
	if err != nil {
		return ControlKey{}, err
	}
	return next, nil
}

// RevokeControlKey stops a key working. It is kept, so the audit log's
// entries keep a key to point at. It reports whether this call revoked it.
func (s *Store) RevokeControlKey(ctx context.Context, orgID, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE control_keys SET revoked_at = now()
		WHERE id = $1 AND revoked_at IS NULL AND `+inOrg("org_id", "$2"), id, orgID)
	return tag.RowsAffected() == 1, err
}

// LookupControlKey resolves a presented key. A revoked or expired one is
// reported as missing. A use is noted at most once a minute.
func (s *Store) LookupControlKey(ctx context.Context, hash []byte) (ControlKey, error) {
	var k ControlKey
	err := s.pool.QueryRow(ctx, `SELECT `+controlKeyColumns+` FROM control_keys
		WHERE key_hash = $1 AND revoked_at IS NULL
		AND (expires_at IS NULL OR expires_at > now())`, hash).Scan(controlKeyTargets(&k)...)
	if err != nil {
		return k, notFound(err)
	}
	// The last use is only shown, so failing to note it does not refuse the
	// request. The age is checked in the query, so of the requests that find
	// it stale at once only the first writes, and the gateway's clock does
	// not matter.
	if k.LastUsedAt == nil || time.Since(*k.LastUsedAt) > controlKeyUseStep {
		_, _ = s.pool.Exec(ctx, `UPDATE control_keys SET last_used_at = now() WHERE id = $1
			AND COALESCE(last_used_at, 'epoch'::timestamptz) < now() - $2::interval`,
			k.ID, controlKeyUseStep)
	}
	return k, nil
}
