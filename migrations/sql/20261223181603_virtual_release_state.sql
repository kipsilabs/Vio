-- +goose Up
-- Provider-agnostic virtual release state, keyed by canonical release identity
-- instead of a provider listing position or a specific version row. A media
-- file row is a version; a release can be served by many versions across
-- re-lists and across Stremio addons (AltMount, aiostreams, StreamNZB, ...).
-- Completed/streamable releases are retained indefinitely and are never
-- downgraded by a later failed or downloading observation.
CREATE TABLE IF NOT EXISTS public.virtual_releases (
    canonical_name text NOT NULL,
    size_bucket bigint NOT NULL DEFAULT 0,
    identity_version integer NOT NULL DEFAULT 1,
    state text NOT NULL DEFAULT 'unknown',
    source text NOT NULL DEFAULT '',
    provider_release_name text NOT NULL DEFAULT '',
    provider_release_size bigint NOT NULL DEFAULT 0,
    completed_at timestamptz,
    failed_at timestamptz,
    updated_at timestamptz NOT NULL DEFAULT NOW(),
    PRIMARY KEY (canonical_name, size_bucket)
);

CREATE INDEX IF NOT EXISTS idx_virtual_releases_state
    ON public.virtual_releases (state);

-- Provider release keys are first-class aliases of one canonical release, so
-- two addons/indexers spelling the same release differently resolve to the
-- same cached/streamable state.
CREATE TABLE IF NOT EXISTS public.virtual_release_aliases (
    alias_key text NOT NULL,
    size_bucket bigint NOT NULL DEFAULT 0,
    canonical_name text NOT NULL,
    canonical_bucket bigint NOT NULL DEFAULT 0,
    provider_release_name text NOT NULL DEFAULT '',
    observed_size bigint NOT NULL DEFAULT 0,
    updated_at timestamptz NOT NULL DEFAULT NOW(),
    PRIMARY KEY (alias_key, size_bucket)
);

CREATE INDEX IF NOT EXISTS idx_virtual_release_aliases_canonical
    ON public.virtual_release_aliases (canonical_name, canonical_bucket);

-- +goose Down
DROP INDEX IF EXISTS public.idx_virtual_release_aliases_canonical;
DROP TABLE IF EXISTS public.virtual_release_aliases;
DROP INDEX IF EXISTS public.idx_virtual_releases_state;
DROP TABLE IF EXISTS public.virtual_releases;
