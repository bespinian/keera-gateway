-- What v0.19.0 changes in the schema.

-- A custom provider is a backend an organisation's administrators add, such as
-- their own vLLM server, beside the providers Keera Gateway knows. Its models
-- are ordinary rows of models, whose provider is 'custom-' and its name. With
-- discover on, it reads what the backend serves on its /models and keeps a
-- model for each entry, so a server whose models change needs no edit here.
CREATE TABLE custom_providers (
    org_id       text NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    name         text NOT NULL,
    display_name text NOT NULL DEFAULT '',
    -- The backend URL, as a model's backends hold it.
    backend      text NOT NULL,
    -- The kind of a discovered model whose entry does not say which APIs it
    -- serves.
    kind         text NOT NULL DEFAULT 'chat'
        CHECK (kind IN ('chat', 'completion', 'embedding', 'rerank', 'transcription',
            'decision')),
    -- Where the models run. Empty is read off the backend URL, as for a model.
    location     text NOT NULL DEFAULT '',
    -- As on models: a sealed credential set from the control plane and never
    -- returned by it. Each of its models gets a copy.
    api_key_ct   bytea,
    discover     boolean NOT NULL DEFAULT false,
    -- What discovery's last read found: when it ended, why it failed, and the
    -- entries it could not add with the reason for each. A failed read changes
    -- no model.
    read_at      timestamptz,
    error        text NOT NULL DEFAULT '',
    skipped      text[] NOT NULL DEFAULT '{}',
    updated_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, name)
);

-- When discovery found the model gone from its backend's list and turned it
-- off. It turns the model on again when the backend lists it again, unless an
-- administrator has changed the model since, which clears this.
ALTER TABLE models ADD COLUMN unlisted_at timestamptz;
CREATE INDEX models_custom_provider_idx ON models (org_id, provider)
    WHERE provider LIKE 'custom-%';
