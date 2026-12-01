package webapi_test

// Real-Postgres proofs of PATCH /v1/me/preferences (migration 0023): the
// partial-write semantics end to end through the mounted chain — cookie →
// JWT → the Layer A writer function — the validation 400s the contract
// declares, and the read-back guarantee that a stored language is what
// every later session answer serves. No mocked database (ADR-008): the
// write path is the point, and only Postgres can prove it.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

// seedPrefsRig is the shared fixture: one org, one member user seeded
// with the given full name, riding the file's frozen clock.
func seedPrefsRig(t *testing.T, fullName string) (*rig, uuid.UUID) {
	t.Helper()
	r := newRig(t, now)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "prefs")
	uid, _ := seedWebUser(t, "prefs", fullName)
	seedWebMembership(t, org, uid, platform.RoleAdmin, now.Add(-24*time.Hour))
	return r, uid
}

// patchSession fires the PATCH and decodes the 200 Session — the body is
// the proof object every positive case asserts on.
func patchSession(t *testing.T, r *rig, uid uuid.UUID, body string) authapi.Session {
	t.Helper()
	rec := r.patch(t, uid, "/v1/me/preferences", body, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var s authapi.Session
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&s))
	return s
}

// TestUpdatePreferencesNameOnly: a name patch moves the display name and
// keeps the language default — the partial-write contract.
func TestUpdatePreferencesNameOnly(t *testing.T) {
	r, uid := seedPrefsRig(t, "Old Name")

	s := patchSession(t, r, uid, `{"name":"New Name"}`)
	assert.Equal(t, "New Name", s.User.Name)
	assert.Equal(t, authapi.Pt, s.User.Language, "an absent language keeps the stored value")
}

// TestUpdatePreferencesLanguageOnly: a language patch moves the language
// and keeps the seeded name.
func TestUpdatePreferencesLanguageOnly(t *testing.T) {
	r, uid := seedPrefsRig(t, "Lang User")

	s := patchSession(t, r, uid, `{"language":"en"}`)
	assert.Equal(t, authapi.En, s.User.Language)
	assert.Equal(t, "Lang User", s.User.Name, "an absent name keeps the stored value")
}

// TestUpdatePreferencesBothAndPersists: a full patch moves both fields,
// the trimmed name is what is stored, and the very next GET /v1/session
// serves the same values — the write reaches the real row, not just the
// response assembly.
func TestUpdatePreferencesBothAndPersists(t *testing.T) {
	r, uid := seedPrefsRig(t, "Both User")

	s := patchSession(t, r, uid, `{"name":"  Trimmed Name  ","language":"es"}`)
	assert.Equal(t, "Trimmed Name", s.User.Name, "the stored name is the trimmed one")
	assert.Equal(t, authapi.Es, s.User.Language)

	rec := r.get(t, uid, "/v1/session", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var reloaded authapi.Session
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&reloaded))
	assert.Equal(t, "Trimmed Name", reloaded.User.Name)
	assert.Equal(t, authapi.Es, reloaded.User.Language,
		"the language persists and rides every later session answer")
}

// TestUpdatePreferencesValidation: the contract's 400 floor — a name
// empty after trimming, a name past the 120-rune cap, a language outside
// the enum, and the empty patch minProperties 1 forbids all answer the
// uniform bad_request and write nothing.
func TestUpdatePreferencesValidation(t *testing.T) {
	r, uid := seedPrefsRig(t, "Valid User")

	for _, tc := range []struct {
		name string
		body string
	}{
		{"empty object violates minProperties", `{}`},
		{"blank name", `{"name":"   "}`},
		{"empty name", `{"name":""}`},
		{"name too long", `{"name":"` + strings.Repeat("a", 121) + `"}`},
		{"unknown language", `{"language":"fr"}`},
		{"empty body", ``},
	} {
		rec := r.patch(t, uid, "/v1/me/preferences", tc.body, "")
		assert.Equal(t, http.StatusBadRequest, rec.Code, tc.name)
		assert.JSONEq(t,
			`{"error":"bad_request","message":"the request is malformed or invalid"}`,
			rec.Body.String(), tc.name)
	}

	// Nothing stuck: the row still answers exactly the seeded shape.
	rec := r.get(t, uid, "/v1/session", "")
	require.Equal(t, http.StatusOK, rec.Code)
	var s authapi.Session
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&s))
	assert.Equal(t, "Valid User", s.User.Name, "a rejected patch must not write")
	assert.Equal(t, authapi.Pt, s.User.Language)
}

// TestUpdatePreferencesRunes: the 120 cap counts runes, not bytes — a
// 120-rune astral-heavy name passes where 120 bytes would have cut it.
func TestUpdatePreferencesRunes(t *testing.T) {
	r, uid := seedPrefsRig(t, "Rune User")

	heavy := ""
	for len([]rune(heavy)) < 120 {
		heavy += "é"
	}
	s := patchSession(t, r, uid, `{"name":"`+heavy+`"}`)
	assert.Equal(t, heavy, s.User.Name, "120 runes over 120 bytes is inside the cap")
}

// TestUpdatePreferencesSessionShape: the 200 is the full Session — the
// org block resolves through the same hints GET /v1/session uses, and
// qp_org is restamped for it.
func TestUpdatePreferencesSessionShape(t *testing.T) {
	r := newRig(t, now)
	orgA, orgB := uuid.New(), uuid.New()
	testenv.SeedOrganization(t, orgA, "prefs-a")
	testenv.SeedOrganization(t, orgB, "prefs-b")
	uid, _ := seedWebUser(t, "prefs-shape", "Shape User")
	seedWebMembership(t, orgA, uid, platform.RoleAdmin, now.Add(-48*time.Hour))
	seedWebMembership(t, orgB, uid, platform.RolePricingAnalyst, now.Add(-24*time.Hour))

	// The qp_org cookie picks the active org in the PATCH response exactly
	// as it does on the read.
	rec := r.patch(t, uid, "/v1/me/preferences", `{"language":"en"}`, "",
		&http.Cookie{Name: "qp_org", Value: orgB.String()})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var s authapi.Session
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&s))
	assert.Equal(t, uuid.UUID(s.Organization.ID), orgB)
	require.Len(t, s.Organizations, 2)

	var orgCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "qp_org" {
			orgCookie = c
		}
	}
	require.NotNil(t, orgCookie, "the PATCH restamps qp_org like the session bootstrap")
	assert.Equal(t, orgB.String(), orgCookie.Value)

	// A malformed header is the explicit-transport failure — the same
	// missing_organization 400 GET /v1/session answers. The patch itself
	// is idempotent, so the client fixes the hint and retries.
	rec = r.patch(t, uid, "/v1/me/preferences", `{"language":"en"}`, "not-a-uuid")
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.JSONEq(t,
		`{"error":"missing_organization","message":"an organization hint is required — pass the X-Organization-Id header or the qp_org cookie"}`,
		rec.Body.String())
}

// TestUpdatePreferencesNoOrgs404: a user with zero memberships patches
// fine as a write, but the Session it must answer is unbuildable —
// minItems 1 leaves no honest 200, the same 404 GET /v1/session emits.
func TestUpdatePreferencesNoOrgs404(t *testing.T) {
	r := newRig(t, now)
	uid, _ := seedWebUser(t, "prefs-lonely", "Lonely User")

	rec := r.patch(t, uid, "/v1/me/preferences", `{"language":"en"}`, "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.JSONEq(t,
		`{"error":"not_found","message":"the requested resource does not exist"}`,
		rec.Body.String())
}
