package rfqs_test

// Reprocess cases for the reject→park handshake: POST /quotes/{id}/reject
// stamps the version REJECTED and parks the parent RFQ at
// NEEDS_REVIEW/QUOTE_REJECTED in the same transaction so this endpoint can
// reprice it. Fixtures, the rig and the read-back helpers live in
// reprocess_test.go — same package.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

// TestReprocessRejectedQuoteReprices: the shape POST /quotes/{id}/reject
// leaves — RFQ parked NEEDS_REVIEW/QUOTE_REJECTED with a rendered
// REJECTED version in app.quotes. The walk's DRAFT probe never matches
// the rejected row, the recorded carrier outcome completes its
// checkpoint, and the resume lands at rfq_price: the re-quote path a
// rejection exists to unlock.
func TestReprocessRejectedQuoteReprices(t *testing.T) {
	db := testenv.Open(t)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "reproc-rejected")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RolePricingAnalyst)
	rig := newReprocessRig(t, db, 60*time.Second, func() time.Time { return rigNow })
	rfq := seedRfq(t, db, org, rfqSeed{
		status:       "NEEDS_REVIEW",
		reviewReason: strptr("QUOTE_REJECTED"),
		textBody:     strptr("please quote"),
		payload:      extractionOwed,
		confidence:   strptr("0.8800"),
	})
	seedCarrierCheckpoint(t, db, org, rfq, owedHash())
	rejected := seedRejectedQuote(t, db, org, rfq, user)

	rec := rig.postReprocess(t, user, org, rfq)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	var body authapi.ReprocessRfqResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, authapi.RfqPrice, body.ResumedStage,
		"a REJECTED version is invisible to the DRAFT probe — the checkpoint walk lands at reprice")
	assert.Equal(t, []string{"rfq_price"}, stagedJobs(t, db, rfq))

	r := loadRfq(t, db, org, rfq)
	assert.Equal(t, "PRICING", r.Status)
	assert.Nil(t, r.ReviewReason, "the resume clears the QUOTE_REJECTED park")

	var rejectedStatus string
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT status::text FROM app.quotes WHERE id = $1`, rejected).Scan(&rejectedStatus)
	}))
	assert.Equal(t, "REJECTED", rejectedStatus,
		"the resume only stages rfq_price — the rejected row stays untouched history until the new version commits")
}
