-- 0023: user preferences (PATCH /v1/me/preferences — the last mocked
-- surface of the web settings dialog). Two pieces:
--
--   * app.users.language — the language core-api uses for every text it
--     sends this user (web-api.yaml's UserLanguage, the same enum
--     SessionUser already carries on the wire). NOT NULL DEFAULT 'pt'
--     is the honest backfill: the session handler has served a
--     hardcoded pt since the surface folded in (the pilot's forwarders
--     are Brazilian), so every existing row keeps exactly the value its
--     owner already sees. Postgres 11+ stores the default in the
--     catalog instead of rewriting the table, so the ADD COLUMN is
--     metadata-only. The CHECK pins the contract enum at the column —
--     the handler validates first, the constraint is the second fence.
--   * app.update_user_preferences — the first write path into
--     app.users preferences columns. app.users is Layer A (0002's
--     REVOKE ALL), so the write is one more SECURITY DEFINER accessor
--     in the auth family, never a table grant. Unlike the 0022 org
--     writers it takes the user id as an argument instead of reading
--     the tenant GUC: users are pre-tenant state, the caller is
--     authenticated before the handler runs, and no organization
--     context exists on the route. NULL per argument means "keep the
--     stored value" — the contract's partial-patch semantics.
--
-- get_user_profile gains the language column: SessionUser requires it
-- on every session answer, and the profile read is the one lookup the
-- session builder already makes — a sibling read function would be a
-- second round trip for the same row. DROP + recreate because CREATE
-- OR REPLACE cannot change a return type; the grant is re-issued with
-- the recreate, the search_path stays the post-0012 pin, and the
-- schema lint's pinned return shape moves with it.

-- +goose Up
-- +goose StatementBegin
ALTER TABLE app.users ADD COLUMN language text NOT NULL DEFAULT 'pt';

ALTER TABLE app.users
    ADD CONSTRAINT users_language_check CHECK (language IN ('pt', 'en', 'es'));

COMMENT ON COLUMN app.users.language IS
    'Language core-api uses for the texts it sends this user (web contract UserLanguage: pt, en, es). NOT NULL DEFAULT pt — the value the session handler hardcoded before this column existed. Written only through app.update_user_preferences; read through app.get_user_profile.';
-- +goose StatementEnd

-- +goose StatementBegin
DROP FUNCTION app.get_user_profile(uuid);

-- p_user_id, not user_id: in a LANGUAGE sql function a column name wins
-- over a parameter name, so a "user_id" parameter would bind to u.id's
-- siblings and the predicate would collapse — the same trap 0003's
-- list_memberships_for_email comment records on p_email.
CREATE FUNCTION app.get_user_profile(p_user_id uuid)
    RETURNS TABLE (id uuid, email text, full_name text, language text)
    LANGUAGE sql
    STABLE
    SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
AS $fn$
    SELECT u.id, u.email, u.full_name, u.language
    FROM app.users AS u
    WHERE u.id = p_user_id;
$fn$;

REVOKE EXECUTE ON FUNCTION app.get_user_profile(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.get_user_profile(uuid) TO qp_app;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION app.update_user_preferences(p_user_id uuid, p_full_name text, p_language text)
    RETURNS void
    LANGUAGE sql
    VOLATILE
    SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
AS $fn$
    UPDATE app.users AS u
    SET full_name = coalesce(p_full_name, u.full_name),
        language = coalesce(p_language, u.language)
    WHERE u.id = p_user_id;
$fn$;

REVOKE EXECUTE ON FUNCTION app.update_user_preferences(uuid, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.update_user_preferences(uuid, text, text) TO qp_app;
-- +goose StatementEnd

-- =========================================================================
-- +goose Down
-- =========================================================================
-- The profile function rides the language column, so the rollback order
-- is fixed: drop the writer, restore the three-column reader, and only
-- then drop the column — SQL function bodies parse at call time, so the
-- DROP COLUMN itself would not protest a dangling reference.
-- +goose StatementBegin
REVOKE EXECUTE ON FUNCTION app.update_user_preferences(uuid, text, text) FROM qp_app;
DROP FUNCTION app.update_user_preferences(uuid, text, text);
-- +goose StatementEnd

-- +goose StatementBegin
DROP FUNCTION app.get_user_profile(uuid);

CREATE FUNCTION app.get_user_profile(p_user_id uuid)
    RETURNS TABLE (id uuid, email text, full_name text)
    LANGUAGE sql
    STABLE
    SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
AS $fn$
    SELECT u.id, u.email, u.full_name
    FROM app.users AS u
    WHERE u.id = p_user_id;
$fn$;

REVOKE EXECUTE ON FUNCTION app.get_user_profile(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.get_user_profile(uuid) TO qp_app;
-- +goose StatementEnd

-- +goose StatementBegin
ALTER TABLE app.users DROP COLUMN language;
-- +goose StatementEnd
