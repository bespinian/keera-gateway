-- What v0.18.0 changes in the schema.

-- How many requests a model works on at once, per gateway replica. Zero is no
-- cap.
ALTER TABLE models ADD COLUMN max_in_flight integer NOT NULL DEFAULT 0
    CHECK (max_in_flight >= 0);
