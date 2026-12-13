-- Audiobookshelf lists and ends a caller's sign-ins (GET/DELETE
-- /api/me/sessions). A sign-in is a device session: the access and refresh
-- token minted together at one sign-in, and every rotation of that pair,
-- share one id. abs_sessions stores tokens, so the group is a column the
-- issuance path writes and rotation carries over.
--
-- Rows that predate this migration each gets its own id: nothing recorded
-- which tokens were minted together. They keep working and expire normally;
-- the next refresh rotation puts the pair under the id it carries.

-- +goose Up
-- +goose StatementBegin
CREATE SEQUENCE IF NOT EXISTS public.abs_sign_in_seq;

ALTER TABLE public.abs_sessions
    ADD COLUMN IF NOT EXISTS sign_in_id bigint;

UPDATE public.abs_sessions
SET sign_in_id = nextval('public.abs_sign_in_seq')
WHERE sign_in_id IS NULL;

ALTER TABLE public.abs_sessions
    ALTER COLUMN sign_in_id SET NOT NULL;

CREATE INDEX IF NOT EXISTS idx_abs_sessions_sign_in
    ON public.abs_sessions (sign_in_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS public.idx_abs_sessions_sign_in;
ALTER TABLE public.abs_sessions DROP COLUMN IF EXISTS sign_in_id;
DROP SEQUENCE IF EXISTS public.abs_sign_in_seq;
-- +goose StatementEnd
