package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/bespinian/keera-gateway/internal/policy"
)

const customProviderColumns = `SELECT c.org_id, c.name, c.display_name, c.backend, c.kind,
	c.location, c.api_key_ct, c.discover, c.read_at, c.error, c.skipped, o.limited`

func scanCustomProvider(r row) (policy.CustomProvider, error) {
	var c policy.CustomProvider
	if err := r.Scan(&c.OrgID, &c.Name, &c.DisplayName, &c.Backend, &c.Kind, &c.Location,
		&c.APIKeyCiphertext, &c.Discover, &c.ReadAt, &c.Error, &c.Skipped, &c.Limited); err != nil {
		return policy.CustomProvider{}, notFound(err)
	}
	c.HasAPIKey = len(c.APIKeyCiphertext) > 0
	return c, nil
}

// The organisation is joined for its limit, which says where the list may be
// read from.
const customProviderFrom = " FROM custom_providers c JOIN orgs o ON o.id = c.org_id"

// LoadDiscoveringProviders reads every organisation's custom providers whose
// discovery is on, for the background read.
func (s *Store) LoadDiscoveringProviders(ctx context.Context) ([]policy.CustomProvider, error) {
	return queryAll(ctx, s.pool, scanCustomProvider,
		customProviderColumns+customProviderFrom+" WHERE c.discover ORDER BY c.org_id, c.name")
}

func (s *Store) ListCustomProviders(ctx context.Context, orgID string) ([]policy.CustomProvider, error) {
	return queryAll(ctx, s.pool, scanCustomProvider,
		customProviderColumns+customProviderFrom+" WHERE c.org_id = $1 ORDER BY c.name", orgID)
}

func (s *Store) CustomProvider(ctx context.Context, orgID, name string) (policy.CustomProvider, error) {
	return scanCustomProvider(s.pool.QueryRow(ctx,
		customProviderColumns+customProviderFrom+" WHERE c.org_id = $1 AND c.name = $2", orgID, name))
}

// UpsertCustomProvider creates or replaces one of an organisation's custom
// providers, and does with its stored credential what cred says. What
// discovery last found is kept.
func (s *Store) UpsertCustomProvider(ctx context.Context, c policy.CustomProvider, cred Credential) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO custom_providers (org_id, name, display_name,
		backend, kind, location, discover, api_key_ct, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$9, now())
		ON CONFLICT (org_id, name) DO UPDATE SET display_name = EXCLUDED.display_name,
			backend = EXCLUDED.backend, kind = EXCLUDED.kind, location = EXCLUDED.location,
			discover = EXCLUDED.discover,
			api_key_ct = CASE WHEN $8 THEN EXCLUDED.api_key_ct ELSE custom_providers.api_key_ct END,
			updated_at = now()`,
		c.OrgID, c.Name, c.DisplayName, c.Backend, string(c.Kind), c.Location, c.Discover,
		cred.set, cred.sealed)
	return err
}

// DeleteCustomProvider removes one of an organisation's custom providers. Its
// models stay, as self-hosted models added by hand.
func (s *Store) DeleteCustomProvider(ctx context.Context, orgID, name string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE models SET provider = '', unlisted_at = NULL
			WHERE org_id = $1 AND provider = $2`,
			orgID, policy.CustomProviderPrefix+name); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, "DELETE FROM custom_providers WHERE org_id = $1 AND name = $2",
			orgID, name)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// SaveDiscoveryRead records what a custom provider's discovery found. An
// empty failure is a read that worked.
func (s *Store) SaveDiscoveryRead(ctx context.Context, orgID, name string, at time.Time,
	failure string, skipped []string,
) error {
	_, err := s.pool.Exec(ctx, `UPDATE custom_providers SET read_at = $3, error = $4, skipped = $5
		WHERE org_id = $1 AND name = $2`, orgID, name, at, failure, append([]string{}, skipped...))
	return err
}

// ProviderModels reads the models of one provider, such as a custom
// provider's ProviderName.
func (s *Store) ProviderModels(ctx context.Context, orgID, provider string) ([]policy.Model, error) {
	return queryAll(ctx, s.pool, scanModel,
		modelColumns+" FROM models WHERE org_id = $1 AND provider = $2 ORDER BY alias", orgID, provider)
}

// AddDiscoveredModel adds a model discovery found, with cred as its
// credential. It never replaces one: it reports false when the alias is taken.
// The caller holds LockReferences, as a model's PUT does, so no model takes the
// alias between the look and the write.
func (s *Store) AddDiscoveredModel(ctx context.Context, m policy.Model, cred Credential) (bool, error) {
	added := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var taken bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM models WHERE org_id = $1 AND alias = $2)",
			m.OrgID, m.Alias).Scan(&taken); err != nil || taken {
			return err
		}
		err := upsertModel(ctx, tx, m, cred)
		added = err == nil
		return err
	})
	return added, err
}

// SetUnlisted turns a model of provider off when its backend no longer lists
// it, or on again when it does. It changes only what discovery did: a model
// already off is not marked, and one an administrator changed since it was
// marked is not turned on. It reports whether it changed the model.
func (s *Store) SetUnlisted(ctx context.Context, orgID, alias, provider string, unlisted bool) (bool, error) {
	sql := `UPDATE models SET enabled = false, unlisted_at = now()
		WHERE org_id = $1 AND alias = $2 AND provider = $3 AND enabled AND unlisted_at IS NULL`
	if !unlisted {
		sql = `UPDATE models SET enabled = true, unlisted_at = NULL
			WHERE org_id = $1 AND alias = $2 AND provider = $3 AND unlisted_at IS NOT NULL`
	}
	tag, err := s.pool.Exec(ctx, sql, orgID, alias, provider)
	return tag.RowsAffected() == 1, err
}

// MoveProviderModel points a model of a custom provider at the provider's
// backend and credential, after an administrator changed them on the
// provider.
func (s *Store) MoveProviderModel(ctx context.Context, orgID, alias, provider, backend string,
	cred Credential,
) error {
	_, err := s.pool.Exec(ctx, `UPDATE models SET backends = ARRAY[$4::text],
		api_key_ct = CASE WHEN $5 THEN $6::bytea ELSE api_key_ct END, updated_at = now()
		WHERE org_id = $1 AND alias = $2 AND provider = $3`,
		orgID, alias, provider, backend, cred.set, cred.sealed)
	return err
}
