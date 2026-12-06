package quotes

// Unit tests for editOutcome.response: the pure mapping from the tenant
// transaction's decision to the contract's status codes.

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
)

func TestEditOutcomeLegacyEnvelopeIsDistinctValidation422(t *testing.T) {
	legacy, ok := editOutcome{kind: kindEditLegacyEnvelope}.response().(authapi.EditQuote422JSONResponse)
	require.True(t, ok, "v1 refusal stays a 422")
	invalid, ok := editOutcome{kind: kindEditInvalid}.response().(authapi.EditQuote422JSONResponse)
	require.True(t, ok)

	assert.Equal(t, authapi.ErrorCodeValidationFailed, legacy.Error,
		"the contract's error enum is unchanged")
	assert.NotEqual(t, invalid.Message, legacy.Message,
		"the UI can tell 'reprocess this quote' from 'your amount is invalid'")
	assert.Contains(t, legacy.Message, "reprocess")
}

func TestEditOutcomeInvalidKeepsDefaultValidationCopy(t *testing.T) {
	invalid, ok := editOutcome{kind: kindEditInvalid}.response().(authapi.EditQuote422JSONResponse)
	require.True(t, ok)

	assert.Equal(t, authapi.ErrorCodeValidationFailed, invalid.Error)
	assert.Equal(t, authapi.ErrorMessage(authapi.ErrorCodeValidationFailed), invalid.Message)
}
