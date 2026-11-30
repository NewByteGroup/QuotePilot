package webapi_test

// Real-Postgres proofs of the `approval` block on GET /v1/quotes/{quoteId}
// (issue #120): the version handle, the readiness decision in the approve
// endpoint's own refusal order, the send state off authoritative signals
// and the recipient derivation — all through the mounted chain, so RLS
// and the tenant read tx are the live behavior.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/jobs"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/tenantdb"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

// approvalRig seeds the member/org pair every approval proof shares and
// returns the detail decoded — each test varies only the seeded quote.
func approvalRig(t *testing.T, slug string) (*rig, uuid.UUID, uuid.UUID) {
	t.Helper()
	r := newRig(t, now)
	org := uuid.New()
	testenv.SeedOrganization(t, org, slug)
	uid, _ := seedWebUser(t, slug, "Approver")
	seedWebMembership(t, org, uid, platform.RoleAdmin, now.Add(-72*time.Hour))
	return r, org, uid
}

// detail fetches and decodes GET /v1/quotes/{rfqID} for uid in org.
func detail(t *testing.T, r *rig, uid, org, rfqID uuid.UUID) authapi.QuoteDetail {
	t.Helper()
	rec := r.get(t, uid, "/v1/quotes/"+rfqID.String(), org.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var d authapi.QuoteDetail
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&d))
	return d
}

// readyFixture is a rendered-quote pricing blob: sell above cost so the
// margin gate passes.
func readyFixture(t *testing.T) []byte {
	t.Helper()
	return marginFixture(t, "100", "115")
}

// marginFixture marshals a minimal pricing.Output whose cost/sell pair
// steers NegativeMargin() — the same lever approve_test's pricingJSON is.
func marginFixture(t *testing.T, costBRL, sellBRL string) []byte {
	t.Helper()
	raw, err := json.Marshal(pricing.Output{
		Status:        pricing.StatusComplete,
		TotalCostBRL:  decimal.RequireFromString(costBRL),
		FinalPriceBRL: decimal.RequireFromString(sellBRL),
	})
	require.NoError(t, err)
	return raw
}

// pdfKey is a well-formed render key the unrendered/rendered pair toggles.
func pdfKey(org, quote uuid.UUID) *string {
	k := "tenants/" + org.String() + "/quotes/" + quote.String() + "_v1.pdf"
	return &k
}

// stageSendJob inserts a live quote_send job inside the tenant tx — the
// row approve.go's stamp enqueues, staged here without running approval.
func stageSendJob(t *testing.T, db *tenantdb.DB, org, quote uuid.UUID) {
	t.Helper()
	inserter, err := river.NewClient(riverpgxv5.New(db.Pool()), &river.Config{Schema: "river"})
	require.NoError(t, err)
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := inserter.InsertTx(ctx, tx, jobs.SendArgs{
			OrganizationID: org,
			CorrelationID:  uuid.New(),
			QuoteID:        quote,
		}, nil)
		return err
	}))
}

// auditSendRefused writes the refusal row the send worker leaves behind —
// the durable failure signal send_state reads after river reaps the job.
func auditSendRefused(t *testing.T, db *tenantdb.DB, org, quote uuid.UUID) {
	t.Helper()
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := platform.NewStore(tx).InsertAuditLog(ctx, platform.AuditEntry{
			OrganizationID: org,
			Action:         "quote.send_refused",
			EntityType:     "quote",
			EntityID:       quote,
			Metadata:       map[string]any{"reason": "missing_render"},
		})
		return err
	}))
}

// TestQuoteDetailApprovalUnrenderedDraft: a priced DRAFT whose render has
// not landed reports not-ready with quote_not_rendered, an empty send
// state and pdfReady false — the approve button's disabled state.
func TestQuoteDetailApprovalUnrenderedDraft(t *testing.T) {
	r, org, uid := approvalRig(t, "ap-unren")
	rfq := seedRfq(t, r.db, org, rfqSeed{
		number: 51, customerEmail: "unren@cust.dev", subject: "Unrendered",
		status: "READY", receivedAt: now.Add(-time.Hour),
	})
	quote := seedQuote(t, r.db, org, rfq, "0.15", "100", "115", "0.9", readyFixture(t), nil)

	d := detail(t, r, uid, org, rfq)
	a := d.Approval
	require.NotNil(t, a.QuoteVersionID)
	assert.Equal(t, quote, uuid.UUID(*a.QuoteVersionID),
		"the handle approve takes is the version id, not the RFQ id")
	require.NotNil(t, a.Version)
	assert.Equal(t, 1, *a.Version)
	assert.Equal(t, authapi.ApprovalReadiness{
		Ready: false, Reason: authapi.ReasonQuoteNotRendered,
	}, a.Readiness)
	assert.Equal(t, authapi.SendNone, a.SendState, "never approved → nothing enqueued")
	assert.False(t, a.PdfReady)
	require.NotNil(t, a.ExpectedRecipient)
	assert.Equal(t, "unren@cust.dev", string(*a.ExpectedRecipient))
}

// TestQuoteDetailLineItemIDs: the price items expose the persisted
// app.quote_line_items ids of the SAME version — the handles
// POST /quotes/{id}/edit takes (issue #122, Devin review on #131).
// Without them a client cannot even build an edit request.
func TestQuoteDetailLineItemIDs(t *testing.T) {
	r, org, uid := approvalRig(t, "ap-lines")
	rfq := seedRfq(t, r.db, org, rfqSeed{
		number: 53, customerEmail: "lines@cust.dev", subject: "Line ids",
		status: "READY", receivedAt: now.Add(-time.Hour),
	})
	blob, err := json.Marshal(pricing.Output{
		Status:        pricing.StatusComplete,
		TotalCostBRL:  decimal.RequireFromString("100"),
		FinalPriceBRL: decimal.RequireFromString("115"),
		Groups: []pricing.GroupTotal{
			{Group: pricing.GroupLocalFees, Currency: "BRL", Sell: decimal.NewFromInt(115)},
		},
		Lines: []pricing.Line{
			{Group: pricing.GroupLocalFees, ChargeCode: "THC", Description: "Terminal handling",
				Currency: "BRL", SellOriginal: decimal.NewFromInt(80)},
			{Group: pricing.GroupLocalFees, ChargeCode: "DOC", Description: "Documentation",
				Currency: "BRL", SellOriginal: decimal.NewFromInt(35)},
		},
	})
	require.NoError(t, err)
	quote := seedQuote(t, r.db, org, rfq, "0.15", "100", "115", "0.9", blob, nil)
	lineIDs := make([]uuid.UUID, 2)
	require.NoError(t, r.db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		for i := range lineIDs {
			require.NoError(t, tx.QueryRow(ctx, `
				INSERT INTO app.quote_line_items
					(organization_id, quote_id, sort_order, category, description,
					 source_type, original_currency, original_amount, fx_rate_used,
					 cost_amount_brl, sell_amount_brl, line_confidence)
				VALUES ($1, $2, $3, 'SURCHARGE', 'line', 'ORG_FIXED_RULE', 'BRL', 10, 1, 10, 20, 0.9)
				RETURNING id`, org, quote, i).Scan(&lineIDs[i]))
		}
		return nil
	}))

	d := detail(t, r, uid, org, rfq)
	require.NotNil(t, d.Pricing)
	require.Len(t, d.Pricing.Sections, 1)
	require.Len(t, d.Pricing.Sections[0].Items, 2)
	for i, item := range d.Pricing.Sections[0].Items {
		require.NotNil(t, item.LineItemID, "item %d must carry the persisted line id", i)
		assert.Equal(t, lineIDs[i], uuid.UUID(*item.LineItemID))
	}
}

// TestQuoteDetailApprovalRenderedDraft: a rendered DRAFT is approvable —
// ready/ok with the send still none until approval enqueues S5.
func TestQuoteDetailApprovalRenderedDraft(t *testing.T) {
	r, org, uid := approvalRig(t, "ap-ren")
	rfq := seedRfq(t, r.db, org, rfqSeed{
		number: 52, customerEmail: "ren@cust.dev", subject: "Rendered",
		status: "READY", receivedAt: now.Add(-time.Hour),
	})
	quote := seedQuote(t, r.db, org, rfq, "0.15", "100", "115", "0.9", readyFixture(t), nil)
	require.NoError(t, r.db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`UPDATE app.quotes SET pdf_storage_key = $1 WHERE id = $2`,
			*pdfKey(org, quote), quote)
		return err
	}))

	d := detail(t, r, uid, org, rfq)
	assert.Equal(t, authapi.ApprovalReadiness{Ready: true, Reason: authapi.ReasonOk}, d.Approval.Readiness)
	assert.True(t, d.Approval.PdfReady)
	assert.Equal(t, authapi.SendNone, d.Approval.SendState)
}

// TestQuoteDetailApprovalNoVersion: a pre-pricing RFQ answers with the
// null handle, the not_found reason (approve would 404), sendState none
// and the recipient still resolved off the RFQ.
func TestQuoteDetailApprovalNoVersion(t *testing.T) {
	r, org, uid := approvalRig(t, "ap-nov")
	rfq := seedRfq(t, r.db, org, rfqSeed{
		number: 53, customerEmail: "early@cust.dev", subject: "Early RFQ",
		status: "PARSING", receivedAt: now.Add(-time.Hour),
	})

	d := detail(t, r, uid, org, rfq)
	a := d.Approval
	assert.Nil(t, a.QuoteVersionID)
	assert.Nil(t, a.Version)
	assert.Equal(t, authapi.ApprovalReadiness{
		Ready: false, Reason: authapi.ReasonNotFound,
	}, a.Readiness)
	assert.Equal(t, authapi.SendNone, a.SendState)
	assert.False(t, a.PdfReady)
	require.NotNil(t, a.ExpectedRecipient)
	assert.Equal(t, "early@cust.dev", string(*a.ExpectedRecipient))
}

// TestQuoteDetailApprovalRefusals covers the remaining readiness
// refusals in the approve endpoint's order: superseded, already
// approved and negative margin.
func TestQuoteDetailApprovalRefusals(t *testing.T) {
	r, org, uid := approvalRig(t, "ap-ref")
	approvedAt := now.Add(-30 * time.Minute)
	pdf := "tenants/x/q.pdf"

	for i, tc := range []struct {
		name     string
		seed     quoteSeed
		reason   authapi.ApprovalReadiness
		pdfReady bool
	}{
		{"superseded", quoteSeed{status: "SUPERSEDED", pricingJSON: readyFixture(t)},
			authapi.ApprovalReadiness{Ready: false, Reason: authapi.ReasonSuperseded}, false},
		{"already approved", quoteSeed{status: "DRAFT", approvedAt: &approvedAt, pdfKey: &pdf, pricingJSON: readyFixture(t)},
			authapi.ApprovalReadiness{Ready: false, Reason: authapi.ReasonAlreadyApproved}, true},
		{"negative margin", quoteSeed{status: "DRAFT", pdfKey: &pdf, pricingJSON: marginFixture(t, "100", "90")},
			authapi.ApprovalReadiness{Ready: false, Reason: authapi.ReasonNegativeMargin}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rfq := seedRfq(t, r.db, org, rfqSeed{
				number: 60 + i, customerEmail: "ref@cust.dev", subject: "Refusal " + tc.name,
				status: "READY", receivedAt: now.Add(-time.Hour),
			})
			tc.seed.margin, tc.seed.cost, tc.seed.price, tc.seed.conf = "0.15", "100", "115", "0.9"
			seedQuoteRow(t, r.db, org, rfq, tc.seed)
			d := detail(t, r, uid, org, rfq)
			assert.Equal(t, tc.reason, d.Approval.Readiness)
			assert.Equal(t, tc.pdfReady, d.Approval.PdfReady)
		})
	}
}

// TestQuoteDetailApprovalSendStates: the send_state derivation —
// approved-but-unsent with no job is unknown, a live river job is
// queued, a refusal audit row is failed and the stored message id is
// sent.
func TestQuoteDetailApprovalSendStates(t *testing.T) {
	r, org, uid := approvalRig(t, "ap-send")
	approvedAt := now.Add(-30 * time.Minute)

	seedApproved := func(number int) (uuid.UUID, uuid.UUID) {
		rfq := seedRfq(t, r.db, org, rfqSeed{
			number: number, customerEmail: "s@cust.dev", subject: "Send state",
			status: "READY", receivedAt: now.Add(-time.Hour),
		})
		pdf := "tenants/" + org.String() + "/quotes/q" + uuid.NewString()[:8] + ".pdf"
		return rfq, seedQuoteRow(t, r.db, org, rfq, quoteSeed{
			status: "DRAFT", margin: "0.15", cost: "100", price: "115", conf: "0.9",
			pricingJSON: readyFixture(t), approvedAt: &approvedAt, pdfKey: &pdf,
		})
	}

	t.Run("unknown", func(t *testing.T) {
		rfq, _ := seedApproved(71)
		d := detail(t, r, uid, org, rfq)
		assert.Equal(t, authapi.SendUnknown, d.Approval.SendState,
			"approved, unsent and no job row — the honest gap")
		assert.Equal(t, authapi.ReasonAlreadyApproved, d.Approval.Readiness.Reason)
	})

	t.Run("queued", func(t *testing.T) {
		rfq, quote := seedApproved(72)
		stageSendJob(t, r.db, org, quote)
		d := detail(t, r, uid, org, rfq)
		assert.Equal(t, authapi.SendQueued, d.Approval.SendState)
	})

	t.Run("failed", func(t *testing.T) {
		rfq, quote := seedApproved(73)
		auditSendRefused(t, r.db, org, quote)
		d := detail(t, r, uid, org, rfq)
		assert.Equal(t, authapi.SendFailed, d.Approval.SendState,
			"the send_refused audit row outlives the reaped job")
	})

	t.Run("sent", func(t *testing.T) {
		rfq := seedRfq(t, r.db, org, rfqSeed{
			number: 74, customerEmail: "s@cust.dev", subject: "Sent",
			status: "APPROVED_SENT", receivedAt: now.Add(-2 * time.Hour),
		})
		pdf := "tenants/" + org.String() + "/quotes/sent.pdf"
		messageID := "resend-msg-" + uuid.NewString()[:8]
		seedQuoteRow(t, r.db, org, rfq, quoteSeed{
			status: "APPROVED_SENT", margin: "0.15", cost: "100", price: "115", conf: "0.9",
			pricingJSON: readyFixture(t), approvedAt: &approvedAt,
			pdfKey: &pdf, sentMessageID: &messageID,
		})
		d := detail(t, r, uid, org, rfq)
		assert.Equal(t, authapi.SendSent, d.Approval.SendState)
		assert.Equal(t, authapi.ReasonAlreadyApproved, d.Approval.Readiness.Reason)
	})
}

// TestQuoteDetailApprovalLatestVsStale: the block describes the LATEST
// version — a superseded predecessor's render/approval state must never
// leak into the current answer.
func TestQuoteDetailApprovalLatestVsStale(t *testing.T) {
	r, org, uid := approvalRig(t, "ap-ver")
	rfq := seedRfq(t, r.db, org, rfqSeed{
		number: 81, customerEmail: "v@cust.dev", subject: "Versioned",
		status: "READY", receivedAt: now.Add(-time.Hour),
	})
	stale := seedQuoteRow(t, r.db, org, rfq, quoteSeed{
		version: 1, status: "SUPERSEDED", margin: "0.15", cost: "100", price: "115", conf: "0.9",
		pricingJSON: readyFixture(t),
	})
	latest := seedQuoteRow(t, r.db, org, rfq, quoteSeed{
		version: 2, status: "DRAFT", margin: "0.15", cost: "100", price: "120", conf: "0.9",
		pricingJSON: readyFixture(t), pdfKey: pdfKey(org, rfq),
	})

	d := detail(t, r, uid, org, rfq)
	a := d.Approval
	require.NotNil(t, a.QuoteVersionID)
	assert.Equal(t, latest, uuid.UUID(*a.QuoteVersionID))
	require.NotNil(t, a.Version)
	assert.Equal(t, 2, *a.Version, "the latest version's sequence, not the stale row's")
	assert.Equal(t, authapi.ApprovalReadiness{Ready: true, Reason: authapi.ReasonOk}, a.Readiness,
		"v2 is a rendered draft — approvable even though v1 was retired")
	assert.NotEqual(t, stale, uuid.UUID(*a.QuoteVersionID))
}

// TestQuoteDetailApprovalRecipientNormalization: expectedRecipient is the
// same derivation quote_send applies — a display-name customer_email
// normalizes to the bare addr-spec the delivery would use, never the
// stored verbatim. (A fully unparseable customer_email is contract
// drift: the contract's own `from` field cannot marshal it, so no 200
// response exists to carry a null recipient.)
func TestQuoteDetailApprovalRecipientNormalization(t *testing.T) {
	r, org, uid := approvalRig(t, "ap-rcpt")
	rfq := seedRfq(t, r.db, org, rfqSeed{
		number: 91, customerEmail: "Renata Importex <buyer@cust.dev>",
		subject: "Display name", status: "READY", receivedAt: now.Add(-time.Hour),
	})
	seedQuote(t, r.db, org, rfq, "0.15", "100", "115", "0.9", readyFixture(t), nil)

	d := detail(t, r, uid, org, rfq)
	require.NotNil(t, d.Approval.ExpectedRecipient)
	assert.Equal(t, "buyer@cust.dev", string(*d.Approval.ExpectedRecipient),
		"the bare addr-spec — exactly what quote_send would deliver to")
}
