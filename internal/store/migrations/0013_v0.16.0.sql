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
