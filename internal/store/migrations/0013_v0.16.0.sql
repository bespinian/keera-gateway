-- What v0.16.0 changes in the schema.

-- An 'endpoint' filter asks a service, such as Presidio's analyzer, where the
-- names, addresses and numbers in a request are, and the gateway replaces or
-- refuses them. It runs no model, so like a pattern filter it has no model and
-- no prompt. Its settings are JSONB, as a pattern filter's rules are: read and
-- written as a unit and never queried.
ALTER TABLE filters DROP CONSTRAINT filters_mode_check;
ALTER TABLE filters ADD CONSTRAINT filters_mode_check
    CHECK (mode IN ('rewrite', 'gate', 'pattern', 'endpoint'));
ALTER TABLE filters ADD COLUMN endpoint jsonb;
-- The endpoint's credential, sealed with KEERA_SECRET_KEY as a model's is.
ALTER TABLE filters ADD COLUMN api_key_ct bytea;

ALTER TABLE filters DROP CONSTRAINT filters_mode_fields;
ALTER TABLE filters
    ADD CONSTRAINT filters_mode_fields CHECK (
        (mode = 'pattern'
            AND model = '' AND prompt = '' AND endpoint IS NULL AND api_key_ct IS NULL
            AND jsonb_typeof(rules) = 'array' AND jsonb_array_length(rules) > 0)
        OR (mode = 'endpoint'
            AND model = '' AND prompt = '' AND rules = '[]'::jsonb
            AND jsonb_typeof(endpoint) = 'object')
        OR (mode IN ('rewrite', 'gate')
            AND model <> '' AND prompt <> '' AND endpoint IS NULL AND api_key_ct IS NULL
            AND rules = '[]'::jsonb)
    );

-- A control key lets an organisation's own application call the control API
-- without a person's sign-in. It belongs to the organisation, not to whoever
-- created it, so it outlives them. It never reaches the inference API.
CREATE TABLE control_keys (
    id           text PRIMARY KEY,
    org_id       text NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    -- Not unique, as for an API key. The audit log names a key by its name
    -- and id.
    name         text NOT NULL,
    -- A viewer reads what an administrator reads and changes nothing.
    role         text NOT NULL CHECK (role IN ('admin', 'member', 'viewer')),
    -- SHA-256 of the key. The key itself is never stored.
    key_hash     bytea NOT NULL UNIQUE,
    prefix       text NOT NULL,
    -- Who created it, as the audit log names them. Only for display: the
    -- key does not depend on them.
    created_by   text NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    -- NULL when whoever created it chose no expiry.
    expires_at   timestamptz,
    revoked_at   timestamptz,
    -- Written at most once a minute, so a busy key costs few writes.
    last_used_at timestamptz
);
CREATE INDEX control_keys_org_id_idx ON control_keys (org_id);
