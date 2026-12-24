-- +goose Up
-- Persist probed variant evidence by canonical release + variant so a release
-- keeps its probed video/audio/subtitle inventory across provider result-id
-- rotation, row replacement, and process restart.
CREATE TABLE IF NOT EXISTS public.virtual_release_evidence (
    canonical_name text NOT NULL,
    size_bucket bigint NOT NULL DEFAULT 0,
    variant text NOT NULL DEFAULT '',
    identity_version integer NOT NULL DEFAULT 1,
    payload jsonb NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT NOW(),
    PRIMARY KEY (canonical_name, size_bucket, variant)
);

CREATE INDEX IF NOT EXISTS idx_virtual_release_evidence_updated
    ON public.virtual_release_evidence (updated_at);

-- +goose Down
DROP INDEX IF EXISTS public.idx_virtual_release_evidence_updated;
DROP TABLE IF EXISTS public.virtual_release_evidence;
