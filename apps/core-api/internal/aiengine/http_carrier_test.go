package aiengine_test

// Carrier-offer wire tests: the S3a endpoint shape — the normalized
// request, auth header, the raw offer handed back unvalidated (caller
// bounds it, rule 6), and the shared taxonomy classification.

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/aiengine"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/carrier"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
)

// TestHTTPSearchCarrierOffer: correlation_id plus the normalized request
// cross the wire; the fixture offer passes through for the caller's
// sanity bounds.
func TestHTTPSearchCarrierOffer(t *testing.T) {
	srv := newFakeEngine(t, 200, nil)
	wire, err := os.ReadFile("../../../../packages/contracts/fixtures/carrier_offer_response.json")
	require.NoError(t, err)
	srv.rawResp = string(wire)
	res, err := newClient(srv).SearchCarrierOffer(context.Background(), aiengine.CarrierOfferSearchRequest{
		CorrelationID: uuid.New(), OriginLOCODE: "CNSHA", DestLOCODE: "BRSSZ",
		EquipmentOrUnit: "40HC", Quantity: 2, ReadyDate: "2026-03-15",
	})
	require.NoError(t, err)
	assertCarrierSearchRequest(t, srv)
	require.NotNil(t, res.OfferReference)
	assert.Equal(t, "CMA-123", *res.OfferReference)
	assertCarrierSearchOffer(t, res.Offer)
}

func assertCarrierSearchRequest(t *testing.T, srv *fakeEngineServer) {
	t.Helper()
	assert.Equal(t, "/v1/carrier-offers/search", srv.lastPath)
	assert.Equal(t, "test-token", srv.lastServiceKey)
	assert.Equal(t, "CNSHA", srv.lastBody["origin_locode"])
	assert.Equal(t, float64(2), srv.lastBody["quantity"])
	assert.Equal(t, "2026-03-15", srv.lastBody["ready_date"])
	_, hasOrg := srv.lastBody["organization_id"]
	assert.False(t, hasOrg, "organization_id never crosses the wire (rule 2)")
}

// The shared fixture doubles as the sanity-bounds contract: the
// decimal-string amount must survive decoding without precision loss.
func assertCarrierSearchOffer(t *testing.T, raw json.RawMessage) {
	t.Helper()
	payload, err := carrier.ValidateOffer(raw)
	require.NoError(t, err)
	assert.Equal(t, pricing.OfferAmountPerContainer, payload.AmountBasis)
	assert.Equal(t, "CMA_CGM", payload.Carrier)
	require.Len(t, payload.Charges, 1)
	assert.Equal(t, "900.1234567890123456789", payload.Charges[0].Amount.String())
	assert.Equal(t, "USD", payload.Charges[0].Currency)
	assert.False(t, payload.ExpiresAt.IsZero())
	assertCarrierWireAmount(t, raw)
}

// The wire really carries a JSON string amount, not a number.
func assertCarrierWireAmount(t *testing.T, raw json.RawMessage) {
	t.Helper()
	var parsed struct {
		Charges []struct {
			Amount string `json:"amount"`
		} `json:"charges"`
	}
	require.NoError(t, json.Unmarshal(raw, &parsed))
	require.Len(t, parsed.Charges, 1)
	assert.Equal(t, "900.1234567890123456789", parsed.Charges[0].Amount)
}

// TestHTTPSearchCarrierOfferNoOffer: the wire's null offer decodes to
// the NO_OFFER shape; an absent offer_reference decodes nil.
func TestHTTPSearchCarrierOfferNoOffer(t *testing.T) {
	srv := newFakeEngine(t, 200, nil)
	srv.rawResp = `{"offer":null,"offer_reference":null}`
	c := newClient(srv)
	res, err := c.SearchCarrierOffer(context.Background(), aiengine.CarrierOfferSearchRequest{})
	require.NoError(t, err)
	assert.Equal(t, "null", string(res.Offer))
	assert.Nil(t, res.OfferReference)
}

// TestHTTPSearchCarrierOfferErrors: the shared taxonomy applies —
// transient statuses retry, a schema-invalid body is a contract
// violation, and the unconfigured stub fails loudly.
func TestHTTPSearchCarrierOfferErrors(t *testing.T) {
	srv := newFakeEngine(t, 503, map[string]any{"error": "x"})
	c := newClient(srv)
	_, err := c.SearchCarrierOffer(context.Background(), aiengine.CarrierOfferSearchRequest{})
	require.Error(t, err)
	assert.True(t, aiengine.IsTransient(err))

	srv = newFakeEngine(t, 200, nil)
	srv.rawResp = `not json`
	c = newClient(srv)
	_, err = c.SearchCarrierOffer(context.Background(), aiengine.CarrierOfferSearchRequest{})
	require.Error(t, err)
	assert.True(t, aiengine.IsContractViolation(err))

	_, err = aiengine.UnconfiguredClient{}.SearchCarrierOffer(context.Background(), aiengine.CarrierOfferSearchRequest{})
	require.Error(t, err)
	assert.True(t, aiengine.IsContractViolation(err),
		"the unconfigured binding fails loudly, never transient")
}
