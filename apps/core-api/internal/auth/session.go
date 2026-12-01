package auth

import (
	"context"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
)

// The spec section 4 cookie pair. qp_access carries the JWT to every route —
// Authenticate reads it; qp_refresh rides Path=/ too, because the browser
// matches the path attribute against its own prefixed request URL
// (/api/auth/...) — SameSite=Strict keeps it off cross-site requests
// entirely.
const (
	accessCookieName  = "qp_access"
	refreshCookieName = "qp_refresh"
)

// PostAuthSession implements POST /auth/session (spec section 8): the
// magic-link token is consumed exactly once — by SHA-256 hash, the raw value
// never approaches the store — and the whole exchange is ONE transaction:
// consume, the payload reads, the session row and access signing commit
// together or roll back together, so no failure between them can strand a
// used-but-unserved link (the review finding this fixes: a 500 after the
// consume committed used to kill the link and leave the user sessionless).
// Only the cookie/response assembly stays outside the transaction.
//
// Used, expired and unknown tokens are one failure by construction:
// consume_login_token collapses all three to ok=false inside its row lock,
// and the handler answers with a single response object, so the wire cannot
// distinguish the cases even by accident.
func (e *Endpoints) PostAuthSession(
	ctx context.Context,
	request authapi.PostAuthSessionRequestObject,
) (authapi.PostAuthSessionResponseObject, error) {
	if request.Body == nil || request.Body.Token == "" {
		return sessionBadRequest(), nil
	}
	var grant *sessionGrant
	err := e.inTx(ctx, func(tx *platform.Store, _ pgx.Tx) error {
		var err error
		grant, err = e.runExchange(ctx, tx, platform.HashToken(request.Body.Token))
		return err
	})
	if err != nil {
		return nil, err
	}
	if grant == nil {
		return sessionUnauthenticated(), nil
	}
	return e.sessionResponse(grant), nil
}

// sessionGrant is what the committed exchange hands back across the
// transaction boundary: the switcher body fields plus the two cookie
// values, assembled into sessionOK only after inTx commits. A nil grant
// with a nil error is the !ok consume — the handler's uniform 401.
type sessionGrant struct {
	profile     authapi.UserProfile
	memberships []authapi.Membership
	access      string // the signed JWT — the qp_access value
	refresh     string // the opaque token — the qp_refresh value
}

// runExchange is the transaction body: consume the magic-link hash, load
// the switcher payload, then mint and sign. Any error abandons the whole
// exchange — the consumed marker and the session row die together. The !ok
// consume returns (nil, nil): nothing was written, so the empty commit is
// harmless and the caller maps the nil grant to the uniform 401.
func (e *Endpoints) runExchange(
	ctx context.Context,
	tx *platform.Store,
	tokenHash string,
) (*sessionGrant, error) {
	userID, ok, err := tx.ConsumeLoginToken(ctx, tokenHash)
	if err != nil {
		return nil, fmt.Errorf("auth: consume login token: %w", err)
	}
	if !ok {
		return nil, nil
	}
	profile, memberships, err := e.loadProfile(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	return e.issueSession(ctx, tx, userID, profile, memberships)
}

// issueSession is the write-and-sign tail, still inside the transaction:
// mint refresh generation 0, sign the access JWT and return the grant the
// caller wraps in the cookie-carrying 200 after commit. A signing failure is
// an error like any other on the path — the consume rolls back with it, so
// no inert session row is orphaned and the link survives for a retry.
//
// The per-user advisory lock comes FIRST: it is migration 0007's barrier
// against a session outliving a concurrent credential reset — every issuer
// (this path, the password path and, in SQL, rotate_session) holds it before
// writing, so a reset's revoke either already ran (this issue then lands on
// the post-reset credential state) or waits for our commit and kills the
// session it produces.
func (e *Endpoints) issueSession(
	ctx context.Context,
	tx *platform.Store,
	userID uuid.UUID,
	profile authapi.UserProfile,
	memberships []authapi.Membership,
) (*sessionGrant, error) {
	if err := tx.LockUserSession(ctx, userID); err != nil {
		return nil, fmt.Errorf("auth: lock user session: %w", err)
	}
	refresh, sessionID, err := e.mintSession(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	access, err := e.cfg.SignAccess(userID, sessionID, e.now())
	if err != nil {
		return nil, fmt.Errorf("auth: sign access token: %w", err)
	}
	return &sessionGrant{
		profile:     profile,
		memberships: memberships,
		access:      access,
		refresh:     refresh,
	}, nil
}

// sessionResponse is the only step after the commit: wrap the grant in the
// cookie-carrying 200. Building it outside the transaction is what keeps a
// rolled-back exchange from ever reaching the wire.
func (e *Endpoints) sessionResponse(grant *sessionGrant) authapi.PostAuthSessionResponseObject {
	return sessionOK{
		body: authapi.PostAuthSession200JSONResponse{
			Profile:     grant.profile,
			Memberships: grant.memberships,
		},
		access:  e.accessCookie(grant.access),
		refresh: e.refreshCookie(grant.refresh),
	}
}

// loadProfile reads the caller-identity pair every identity answer needs:
// the user's own profile plus the four-column membership list keyed on that
// profile's email (spec section 3.3 — one lookup carries id, name, slug and
// role). POST /auth/session nests them under `profile`; GET /me flattens
// them onto the top level — the platform read is one, only the API shape
// differs. A credential that names a user implies its row exists — the
// login-token and session rows both carry the users FK — so a missing
// profile is driver contract drift, answered 500 through the error path
// rather than an empty 200.
func (e *Endpoints) loadProfile(
	ctx context.Context,
	tx *platform.Store,
	userID uuid.UUID,
) (authapi.UserProfile, []authapi.Membership, error) {
	id, email, fullName, _, ok, err := tx.GetUserProfile(ctx, userID)
	if err != nil {
		return authapi.UserProfile{}, nil, fmt.Errorf("auth: get user profile: %w", err)
	}
	if !ok {
		return authapi.UserProfile{}, nil, fmt.Errorf("auth: get user profile: no row for user %s", userID)
	}
	rows, err := tx.ListMembershipsForEmail(ctx, email)
	if err != nil {
		return authapi.UserProfile{}, nil, fmt.Errorf("auth: list memberships: %w", err)
	}
	memberships := make([]authapi.Membership, 0, len(rows))
	for _, m := range rows {
		memberships = append(memberships, toAPIMembership(m))
	}
	return authapi.UserProfile{ID: id.String(), Email: email, FullName: fullName}, memberships, nil
}

// toAPIMembership maps one platform membership row to the contract model.
// Role is cast, not validated: migration 0002's enum CHECK means only the
// three contract values can ever leave the store.
func toAPIMembership(m platform.Membership) authapi.Membership {
	return authapi.Membership{
		OrganizationID: m.OrgID.String(),
		Name:           m.Name,
		Slug:           m.Slug,
		Role:           authapi.MembershipRole(m.Role),
	}
}

// mintSession creates refresh generation 0: a fresh opaque token whose hash —
// never the token — roots the new family, expiring at now+RefreshTTL (spec
// section 4: sliding 30 days). It writes through the exchange's tx-bound
// store so the row commits only when the whole exchange does. The returned
// token is the cookie value; the session id becomes the JWT's sid claim.
func (e *Endpoints) mintSession(
	ctx context.Context,
	tx *platform.Store,
	userID uuid.UUID,
) (string, uuid.UUID, error) {
	refresh, err := platform.NewOpaqueToken()
	if err != nil {
		return "", uuid.Nil, fmt.Errorf("auth: mint refresh token: %w", err)
	}
	sessionID, err := tx.CreateSession(
		ctx, userID, platform.HashToken(refresh), e.now().Add(e.cfg.RefreshTTL))
	if err != nil {
		return "", uuid.Nil, fmt.Errorf("auth: create session: %w", err)
	}
	return refresh, sessionID, nil
}

// accessCookie builds the spec section 4 transport for the JWT: Path=/ so
// every route receives it, SameSite=Lax so top-level navigations still carry
// it. Secure rides cfg.CookieSecure — false only for local http.
func (e *Endpoints) accessCookie(value string) *http.Cookie {
	// #nosec G124 -- HttpOnly and SameSite are literal; Secure is
	// intentionally config-driven (CookieSecure=false only for local http),
	// and the exact attribute set is pinned by session_test.go.
	return &http.Cookie{
		Name:     accessCookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   int(e.cfg.AccessTTL.Seconds()),
		HttpOnly: true,
		Secure:   e.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	}
}

// refreshCookie builds the scoped transport: Path=/ because the browser
// applies cookie paths to ITS request URL, and under the same-origin /api
// prefix (Vite proxy in dev, the deployment's own edge in prod) that URL
// is /api/auth/refresh — a Path=/auth cookie would never travel there and
// every session would die at the access TTL. The value is still only
// usable at POST /auth/refresh, and SameSite=Strict pins it to first-party
// requests (spec section 4's tightening over ADR-005).
func (e *Endpoints) refreshCookie(value string) *http.Cookie {
	// #nosec G124 -- same contract as accessCookie: HttpOnly/SameSite are
	// literal, Secure follows CookieSecure, and tests pin the exact flags.
	return &http.Cookie{
		Name:     refreshCookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   int(e.cfg.RefreshTTL.Seconds()),
		HttpOnly: true,
		Secure:   e.cfg.CookieSecure,
		SameSite: http.SameSiteStrictMode,
	}
}

// sessionOK is the 200 with the cookie pair attached: the generated
// PostAuthSession200JSONResponse cannot carry Set-Cookie headers, so this
// wrapper writes both cookies and then delegates status and JSON body to it
// — the authapi/doc.go recipe for cookies on the wire.
type sessionOK struct {
	body    authapi.PostAuthSession200JSONResponse
	access  *http.Cookie
	refresh *http.Cookie
}

// VisitPostAuthSessionResponse emits the two Set-Cookie headers before the
// body — a header written after WriteHeader would be silently dropped, so
// cookies go first, then the generated writer sends 200 plus the JSON.
func (r sessionOK) VisitPostAuthSessionResponse(w http.ResponseWriter) error {
	http.SetCookie(w, r.access)
	http.SetCookie(w, r.refresh)
	return r.body.VisitPostAuthSessionResponse(w)
}

// sessionBadRequest is the typed 400 for a missing token field — the request
// shape failures the binder cannot see; bind failures themselves reach the
// same body through writeBadRequest.
func sessionBadRequest() authapi.PostAuthSessionResponseObject {
	return authapi.PostAuthSession400JSONResponse{
		BadRequestJSONResponse: authapi.BadRequestJSONResponse(authapi.NewError(authapi.ErrorCodeBadRequest)),
	}
}

// sessionUnauthenticated is the single 401 every token rejection shares —
// the store already collapsed used, expired and unknown into one ok=false,
// so this is the only unauthenticated body the endpoint can emit.
func sessionUnauthenticated() authapi.PostAuthSessionResponseObject {
	return authapi.PostAuthSession401JSONResponse{
		UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
	}
}
