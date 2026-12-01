package webapi

// Unit proofs for PATCH /v1/me/preferences without Postgres: the 401
// wall for a handler reached outside the Authenticate chain, and the
// buildPreferencesPatch table — the mock contract's validation semantics
// (language membership, trimmed-name 1–120 runes) plus the schema's
// minProperties-1 floor the generated binder cannot enforce. The
// real-Postgres write/read round-trip lives in
// preferences_integration_test.go.

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
)

// TestPreferences401 pins the fail-closed answer: no user id on the
// context (the Authenticate middleware did not run) is the contract's
// unauthenticated, never a write attempt.
func TestPreferences401(t *testing.T) {
	e := &Endpoints{}
	resp, err := e.UpdateUserPreferences(context.Background(), authapi.UpdateUserPreferencesRequestObject{})
	require.NoError(t, err)
	assert.IsType(t, authapi.UpdateUserPreferences401JSONResponse{}, resp)
}

// TestBuildPreferencesPatch: the contract's per-field rules — enum-bound
// language, trimmed non-empty name capped at 120 runes — and
// minProperties 1 on the whole body. The language check runs first, the
// mock's own blame order for a doubly-invalid body.
func TestBuildPreferencesPatch(t *testing.T) {
	str := func(s string) *string { return &s }
	lang := func(l authapi.UserLanguage) *authapi.UserLanguage { return &l }
	cases := []struct {
		name string
		body *authapi.UpdateUserPreferencesRequest
		ok   bool
		want preferencesPatch
	}{
		{"nil body", nil, false, preferencesPatch{}},
		{"empty patch", &authapi.UpdateUserPreferencesRequest{}, false, preferencesPatch{}},
		{"name", &authapi.UpdateUserPreferencesRequest{Name: str("  Ana Buyer  ")}, true,
			preferencesPatch{fullName: str("Ana Buyer")}},
		{"name trimmed to stored form", &authapi.UpdateUserPreferencesRequest{Name: str("\t B \n")}, true,
			preferencesPatch{fullName: str("B")}},
		{"name blank", &authapi.UpdateUserPreferencesRequest{Name: str("   ")}, false, preferencesPatch{}},
		{"name empty", &authapi.UpdateUserPreferencesRequest{Name: str("")}, false, preferencesPatch{}},
		{"name 120 runes", &authapi.UpdateUserPreferencesRequest{Name: str(strings.Repeat("a", 120))}, true,
			preferencesPatch{fullName: str(strings.Repeat("a", 120))}},
		{"name 121 runes", &authapi.UpdateUserPreferencesRequest{Name: str(strings.Repeat("a", 121))}, false, preferencesPatch{}},
		{"name 120 astral runes over 120 bytes", &authapi.UpdateUserPreferencesRequest{Name: str(strings.Repeat("é", 120))}, true,
			preferencesPatch{fullName: str(strings.Repeat("é", 120))}},
		{"language pt", &authapi.UpdateUserPreferencesRequest{Language: lang(authapi.Pt)}, true,
			preferencesPatch{language: str("pt")}},
		{"language en", &authapi.UpdateUserPreferencesRequest{Language: lang(authapi.En)}, true,
			preferencesPatch{language: str("en")}},
		{"language es", &authapi.UpdateUserPreferencesRequest{Language: lang(authapi.Es)}, true,
			preferencesPatch{language: str("es")}},
		{"language off enum", &authapi.UpdateUserPreferencesRequest{Language: lang(authapi.UserLanguage("fr"))}, false, preferencesPatch{}},
		{"language empty", &authapi.UpdateUserPreferencesRequest{Language: lang(authapi.UserLanguage(""))}, false, preferencesPatch{}},
		{"both fields", &authapi.UpdateUserPreferencesRequest{Name: str("N"), Language: lang(authapi.En)}, true,
			preferencesPatch{fullName: str("N"), language: str("en")}},
		{"bad language beats bad name", &authapi.UpdateUserPreferencesRequest{
			Name: str(""), Language: lang(authapi.UserLanguage("fr"))}, false, preferencesPatch{}},
	}
	for _, c := range cases {
		got, ok := buildPreferencesPatch(c.body)
		assert.Equal(t, c.ok, ok, c.name)
		if c.ok {
			assert.Equal(t, c.want, got, c.name)
		}
	}
}
