-- 0022: organization identity writers (web settings surface,
-- PATCH /v1/organization/identity + PUT/DELETE .../letterhead-logo) —
-- the first write path into app.organizations since 0002's REVOKE ALL.
-- The codebase's convention is function-mediated writes (comment 9,
-- "grant, functions only"): qp_app never holds a direct UPDATE grant —
-- it executes GUC-scoped SECURITY DEFINER accessors, exactly like the
-- get_current_organization() read it complements.
--
--   * app.update_organization_identity merges a validated partial
--     identity patch: cnpj carries digits onto the varchar(14) column,
--     the rest lands under branding_json keys the render side reads
--     (primary_color is the proven one — legal_name, address,
--     signature.title/details and letterhead_logo_url are the keys the
--     web contract introduced; docs/plans/web-settings-api-decisions-
--     identity.md records the alignment open question). NULL per
--     argument means "keep the stored value" — jsonb_strip_nulls makes
--     the || merge behave that way.
--   * app.set_organization_letterhead_logo sets or clears
--     branding.letterhead_logo_url — the data URL the PDF letterhead
--     and the identity page render. NULL clears the key (the DELETE
--     path); nothing else in branding_json is touched.
--
-- Both scope to NULLIF(current_setting('app.current_organization_id'))
-- like get_current_organization: inside InTenantTx the GUC is pinned,
-- outside it the update matches no row rather than writing anywhere.
-- The caller validates formats (CNPJ digits, logo sniff/size); the
-- functions stay thin — UNIQUE on cnpj and the branding_json object
-- CHECK do the database-side work, 23505 surfaces to the handler as
-- the declared 400.

-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION app.update_organization_identity(
    p_legal_name text,
    p_cnpj text,
    p_address text,
    p_primary_color text,
    p_signature_title text,
    p_signature_details text
) RETURNS void
    LANGUAGE sql
    VOLATILE
    SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
AS $fn$
    UPDATE app.organizations AS o
    SET cnpj = COALESCE(p_cnpj, o.cnpj),
        branding_json =
            COALESCE(o.branding_json, '{}'::jsonb)
            || jsonb_strip_nulls(jsonb_build_object(
                'legal_name', p_legal_name,
                'address', p_address,
                'primary_color', p_primary_color))
            || CASE
                WHEN p_signature_title IS NULL AND p_signature_details IS NULL
                    THEN '{}'::jsonb
                ELSE jsonb_build_object('signature',
                    COALESCE(o.branding_json -> 'signature', '{}'::jsonb)
                    || jsonb_strip_nulls(jsonb_build_object(
                        'title', p_signature_title,
                        'details', p_signature_details)))
               END
    WHERE o.id = NULLIF(current_setting('app.current_organization_id', true), '')::uuid;
$fn$;

REVOKE EXECUTE ON FUNCTION app.update_organization_identity(text, text, text, text, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.update_organization_identity(text, text, text, text, text, text) TO qp_app;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION app.set_organization_letterhead_logo(p_data_url text)
    RETURNS void
    LANGUAGE sql
    VOLATILE
    SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
AS $fn$
    UPDATE app.organizations AS o
    SET branding_json = CASE
            WHEN p_data_url IS NULL
                THEN COALESCE(o.branding_json, '{}'::jsonb) - 'letterhead_logo_url'
            ELSE COALESCE(o.branding_json, '{}'::jsonb)
                || jsonb_build_object('letterhead_logo_url', p_data_url)
        END
    WHERE o.id = NULLIF(current_setting('app.current_organization_id', true), '')::uuid;
$fn$;

REVOKE EXECUTE ON FUNCTION app.set_organization_letterhead_logo(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.set_organization_letterhead_logo(text) TO qp_app;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
REVOKE EXECUTE ON FUNCTION app.set_organization_letterhead_logo(text) FROM qp_app;
DROP FUNCTION app.set_organization_letterhead_logo(text);
REVOKE EXECUTE ON FUNCTION app.update_organization_identity(text, text, text, text, text, text) FROM qp_app;
DROP FUNCTION app.update_organization_identity(text, text, text, text, text, text);
-- +goose StatementEnd
