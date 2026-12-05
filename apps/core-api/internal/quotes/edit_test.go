package quotes_test

// Real-Postgres integration tests for POST /quotes/{id}/edit (issue
// #122): the endpoint writes a new version inside InTenantTx under the
// real role model, so only the qp_app pool proves the RLS scope, the
// FOR UPDATE lock, the version+1 insert, the copied line items with
// substituted sells, the supersede and the quote.edited audit row.
// Mounted like cmd/server mounts it — Authenticate + ResolveTenant +
// RequireRole(OWNER, PRICING_ANALYST) around the strict surface (ADMIN is
// deliberately out of the edit set, like reject).

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/quotes"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/tenantdb"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

// editRig mounts the strict surface behind the production edit chain —
// Correlation/CheckOrigin sit outside it in cmd/server and are
// irrelevant here.
type editRig struct {
	handler http.Handler
	cfg     *platform.Config
	db      *tenantdb.DB
}

// newEditRig builds the whole chain: auth.NewServer (which routes the
// edit path through the same Quotes delegate approve and reject use)
// behind the three middlewares, with the decision's narrower role set.
// The River client is insert-only and must never see a job — an edit
// enqueues nothing.
func newEditRig(t *testing.T, db *tenantdb.DB) *editRig {
	t.Helper()
	cfg := approveConfig()
	store := platform.NewStore(db.Pool())
	inserter, err := river.NewClient(riverpgxv5.New(db.Pool()), &river.Config{Schema: "river"})
	require.NoError(t, err)
	endpoints := auth.NewEndpoints(cfg, store, store.InStorePgxTx, db,
		func(context.Context, pgx.Tx, uuid.UUID) error {
			t.Fatal("edit never stages mail")
			return nil
		},
		platform.NewLimiter(platform.LoginIPCapacity, platform.LimitWindow, time.Now),
		platform.NewLimiter(platform.LoginEmailCapacity, platform.LimitWindow, time.Now),
		time.Now)
	endpoints.Quotes = quotes.NewEndpoints(db, inserter)
	server := platform.Authenticate(cfg)(
		platform.ResolveTenant(store)(
			platform.RequireRole(platform.RoleOwner, platform.RolePricingAnalyst)(
				auth.NewServer(endpoints))))
	return &editRig{handler: server, cfg: cfg, db: db}
}

// postEdit fires the request the web app sends: cookie + tenant header +
// the edits body. body == nil sends no JSON payload at all.
func (r *editRig) postEdit(t *testing.T, userID, orgID, quoteID uuid.UUID, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := r.cfg.SignAccess(userID, uuid.New(), time.Now())
	require.NoError(t, err)
	var payload []byte
	if body != nil {
		payload, err = json.Marshal(body)
		require.NoError(t, err)
	}
	req := httptest.NewRequest(http.MethodPost, "/quotes/"+quoteID.String()+"/edit", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "qp_access", Value: raw})
	req.Header.Set("X-Organization-Id", orgID.String())
	rec := httptest.NewRecorder()
	r.handler.ServeHTTP(rec, req)
	return rec
}

// editBody renders the EditQuoteRequest shape; note empty omits it.
func editBody(edits []map[string]any, note string) map[string]any {
	body := map[string]any{"edits": edits}
	if note != "" {
		body["note"] = note
	}
	return body
}

func lineEdit(lineID uuid.UUID, amount string) map[string]any {
	return map[string]any{"line_item_id": lineID.String(), "amount": amount}
}

// editPricingJSON is the priced output the worker persisted for the edit
// fixture: a carrier-priced USD freight line and a BRL surcharge pinned at
// unspread PTAX USD 5.0. The fixture is coherent envelope v2: canonical
// USD totals are authoritative, BRL is derived provenance, and the
// transitional usd_display is a read-through of those canonical values.
func editPricingJSON(t *testing.T) []byte {
	t.Helper()
	dec := decimal.NewFromInt
	pinDate := time.Date(2026, 3, 13, 0, 0, 0, 0, time.UTC)
	out := pricing.Output{
		EnvelopeVersion: pricing.EnvelopeVersion2,
		Status:          pricing.StatusComplete,
		Lines: []pricing.Line{
			{
				Category: pricing.CategoryIntlFreight, Group: pricing.GroupInternationalFreight,
				ChargeCode: "OCEAN", Description: "Ocean freight 40HQ", SourceType: pricing.SourcePrivateTariff,
				Currency: "USD", OriginalAmount: dec(1000),
				CostUSD: dec(1020), SellUSD: dec(1150), CostBRL: dec(5100), SellBRL: dec(5750),
				FXRateUsed: decimal.RequireFromString("5.1"), Flags: []string{},
			},
			{
				Category: pricing.CategorySurcharge, Group: pricing.GroupLocalFees,
				ChargeCode: "BL", Description: "BL issuance fee", SourceType: pricing.SourceOrgFixedRule,
				Currency: "BRL", OriginalAmount: dec(800),
				CostUSD: dec(160), SellUSD: dec(160), CostBRL: dec(800), SellBRL: dec(800),
				FXRateUsed: dec(1), Flags: []string{},
			},
		},
		Groups: []pricing.GroupTotal{
			{Group: pricing.GroupInternationalFreight, Currency: "USD", Cost: dec(1020), Sell: dec(1150)},
			{Group: pricing.GroupLocalFees, Currency: "USD", Cost: dec(160), Sell: dec(160)},
		},
		TotalCostUSD:  dec(1180),
		FinalPriceUSD: dec(1310),
		TotalCostBRL:  dec(5900),
		FinalPriceBRL: dec(6550),
		FXApplied: []pricing.FXApplied{
			{Source: pricing.FXSourcePTAX, Currency: "USD", Date: pinDate, Rate: dec(5), Spread: decimal.Zero},
			{Source: pricing.FXSourcePTAX, Currency: "USD", Date: pinDate, Rate: dec(5), Spread: decimal.RequireFromString("0.02")},
		},
		InputsHash: "hash-edit-fixture",
	}
	out.USDDisplay = out.QuoteUSDDisplay()
	raw, err := out.CanonicalJSON()
	require.NoError(t, err)
	return raw
}

// seedEditQuote inserts one quote version WITH its line items — the
// shape an edit actually rewrites — inside one tenant tx. Returns the
// quote id and the line item ids in sort_order. Always seeds DRAFT: the
// line-mutation trigger forbids attaching rows to retired parents, so
// refusal tests flip the status afterwards.
func seedEditQuote(t *testing.T, db *tenantdb.DB, org, rfq uuid.UUID) (uuid.UUID, []uuid.UUID) {
	t.Helper()
	lineIDs := []uuid.UUID{uuid.New(), uuid.New()}
	blob := editPricingJSON(t)
	var quoteID uuid.UUID
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			INSERT INTO app.quotes
				(organization_id, rfq_id, quote_number, version, status,
				 inputs_hash, total_cost_brl, total_cost_usd, target_margin,
				 final_price_brl, final_price_usd, overall_confidence, pricing_result_json)
			VALUES ($1, $2, $3, 1, 'DRAFT', 'hash-edit-fixture',
			        5900.00, 1180.00, 0.1500, 6550.00, 1310.00, 0.9000, $4)
			RETURNING id`, org, rfq, "Q-"+uuid.NewString()[:8], blob).Scan(&quoteID); err != nil {
			return err
		}
		for i, l := range []struct {
			cat, desc, src, ccy, orig, fx, costBRL, costUSD, sellBRL, sellUSD string
		}{
			{"INTL_FREIGHT", "Ocean freight 40HQ", "PRIVATE_TARIFF", "USD", "1000.0000", "1.020000", "5100.00", "1020.00", "5750.00", "1150.00"},
			{"SURCHARGE", "BL issuance fee", "ORG_FIXED_RULE", "BRL", "800.0000", "0.200000", "800.00", "160.00", "800.00", "160.00"},
		} {
			if _, err := tx.Exec(ctx, `
				INSERT INTO app.quote_line_items
					(id, organization_id, quote_id, sort_order, category, description,
					 source_type, original_currency, original_amount, fx_rate_used,
					 cost_amount_brl, cost_amount_usd, sell_amount_brl, sell_amount_usd,
					 line_confidence)
				VALUES ($1,$2,$3,$4,$5::app.quote_line_category,$6,$7::app.line_source_type,
				        $8,$9,$10,$11,$12,$13,$14,0.9000)`,
				lineIDs[i], org, quoteID, i, l.cat, l.desc, l.src, l.ccy, l.orig, l.fx,
				l.costBRL, l.costUSD, l.sellBRL, l.sellUSD); err != nil {
				return err
			}
		}
		return nil
	}))
	return quoteID, lineIDs
}

// setQuoteStatus flips a seeded version's status inside the tenant tx —
// the retire DRAFT→SUPERSEDED/APPROVED_SENT/REJECTED transitions the
// mutation trigger allows.
func setQuoteStatus(t *testing.T, db *tenantdb.DB, org, quote uuid.UUID, status string) {
	t.Helper()
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE app.quotes SET status = $2::app.quote_status WHERE id = $1`, quote, status)
		return err
	}))
}

// stampRejected writes the full rejection trio a refused edit must not
// disturb — the trio CHECK makes a bare status flip impossible.
func stampRejected(t *testing.T, db *tenantdb.DB, org, quote, user uuid.UUID) {
	t.Helper()
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE app.quotes
			SET status = 'REJECTED', rejected_at = now(),
			    rejected_by_user_id = $2, rejection_reason = 'seeded refusal'
			WHERE id = $1`, quote, user)
		return err
	}))
}

// editColumns reads back the fields a new version must get right.
type editColumns struct {
	Status       string
	QuoteNumber  string
	Version      int
	TotalCost    string
	TotalCostUSD string
	FinalPrice   string
	FinalUSD     string
	ApprovedAt   *time.Time
	PDFKey       *string
	InputsHash   *string
	Confidence   string
}

func loadEditQuote(t *testing.T, db *tenantdb.DB, org, quote uuid.UUID) editColumns {
	t.Helper()
	var q editColumns
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT status::text, quote_number, version, total_cost_brl::text,
			       total_cost_usd::text, final_price_brl::text, final_price_usd::text,
			       approved_at, pdf_storage_key, inputs_hash, overall_confidence::text
			FROM app.quotes WHERE id = $1`, quote).
			Scan(&q.Status, &q.QuoteNumber, &q.Version, &q.TotalCost, &q.TotalCostUSD,
				&q.FinalPrice, &q.FinalUSD, &q.ApprovedAt, &q.PDFKey, &q.InputsHash, &q.Confidence)
	}))
	return q
}

// editLineColumns reads back one line row's persisted sells and flags.
type editLineColumns struct {
	SellBRL string
	SellUSD string
	FxRate  string
	CostBRL string
	CostUSD string
	Flags   []string
}

func loadEditLines(t *testing.T, db *tenantdb.DB, org, quote uuid.UUID) []editLineColumns {
	t.Helper()
	var lines []editLineColumns
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT sell_amount_brl::text, sell_amount_usd::text, fx_rate_used::text,
			       cost_amount_brl::text, cost_amount_usd::text, flags::text
			FROM app.quote_line_items WHERE quote_id = $1 ORDER BY sort_order`, quote)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l editLineColumns
			var flags []byte
			if err := rows.Scan(&l.SellBRL, &l.SellUSD, &l.FxRate, &l.CostBRL, &l.CostUSD, &flags); err != nil {
				return err
			}
			if err := json.Unmarshal(flags, &l.Flags); err != nil {
				return err
			}
			lines = append(lines, l)
		}
		return rows.Err()
	}))
	return lines
}

// loadPricingOutput decodes a version's stored pricing_result_json.
func loadPricingOutput(t *testing.T, db *tenantdb.DB, org, quote uuid.UUID) pricing.Output {
	t.Helper()
	var raw []byte
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT pricing_result_json FROM app.quotes WHERE id = $1`, quote).Scan(&raw)
	}))
	var out pricing.Output
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

// TestEditHappyPath is the issue-#122 sequence end to end: one tx writes
// version 2 as an unapproved DRAFT with the substituted sell, retires
// version 1 to SUPERSEDED, audits quote.edited — and enqueues nothing.
func TestEditHappyPath(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	org := uuid.New()
	slug := testenv.SeedOrganization(t, org, "edit-happy")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RolePricingAnalyst)
	rfq := seedRfq(t, db, org)
	quote, lineIDs := seedEditQuote(t, db, org, rfq)

	rec := rig.postEdit(t, user, org, quote,
		editBody([]map[string]any{lineEdit(lineIDs[0], "1200.00")}, "client negotiated freight"))
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var body authapi.EditQuoteResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.NotEqual(t, quote.String(), body.ID, "the edit returns the NEW version's id")
	assert.Equal(t, authapi.DRAFT, body.Status)
	assert.Equal(t, 2, body.Version)
	assert.Regexp(t, "^"+strings.ToUpper(slug)+"-\\d{4}-\\d{4}$", body.QuoteNumber,
		"the new version carries its own minted number")

	newID := uuid.MustParse(body.ID)
	fresh := loadEditQuote(t, db, org, newID)
	assert.Equal(t, "DRAFT", fresh.Status)
	assert.Equal(t, "5900.00", fresh.TotalCost, "costs never move")
	assert.Equal(t, "1180.00", fresh.TotalCostUSD, "canonical USD costs never move")
	assert.Equal(t, "6800.00", fresh.FinalPrice, "final BRL = 6000 + 800")
	assert.Equal(t, "1360.00", fresh.FinalUSD, "final USD = 1200 + 160")
	assert.Nil(t, fresh.ApprovedAt, "the edit never approves")
	assert.Nil(t, fresh.PDFKey, "the edit never inherits a PDF")
	require.NotNil(t, fresh.InputsHash)
	assert.Equal(t, "hash-edit-fixture", *fresh.InputsHash, "inputs are identical — only sells moved")
	assert.Equal(t, "0.9000", fresh.Confidence)

	lines := loadEditLines(t, db, org, newID)
	require.Len(t, lines, 2)
	assert.Equal(t, "6000.00", lines[0].SellBRL, "sell_brl = 1200 x pinned 5.0")
	assert.Equal(t, "1200.00", lines[0].SellUSD, "the manual edit stores canonical USD natively")
	assert.Equal(t, "1.020000", lines[0].FxRate, "the effective FX provenance carries over")
	assert.Equal(t, "5100.00", lines[0].CostBRL, "costs never move")
	assert.Equal(t, "1020.00", lines[0].CostUSD, "canonical USD costs never move")
	assert.Contains(t, lines[0].Flags, pricing.FlagManualEdit)
	assert.Equal(t, "800.00", lines[1].SellBRL, "the untouched line is identical")
	assert.Equal(t, "160.00", lines[1].SellUSD)
	assert.NotContains(t, lines[1].Flags, pricing.FlagManualEdit)

	stored := loadPricingOutput(t, db, org, newID)
	require.Len(t, stored.Lines, 2)
	assert.True(t, decimal.NewFromInt(1200).Equal(stored.Lines[0].SellUSD),
		"the JSON line carries the substituted canonical USD sell: %s", stored.Lines[0].SellUSD)
	assert.True(t, decimal.NewFromInt(6000).Equal(stored.Lines[0].SellBRL))
	assert.True(t, decimal.NewFromInt(1360).Equal(stored.FinalPriceUSD),
		"the canonical final equals the rounded USD line sum")
	assert.True(t, decimal.NewFromInt(6800).Equal(stored.FinalPriceBRL),
		"the persisted final equals the rounded BRL line sum — the 0002 invariant")
	require.Len(t, stored.Groups, 2)
	assert.True(t, decimal.NewFromInt(1200).Equal(stored.Groups[0].Sell), "the USD group re-sums")
	require.NotNil(t, stored.USDDisplay, "the transitional display survives as canonical read-through")
	assert.True(t, decimal.NewFromInt(1200).Equal(stored.USDDisplay.SellLines[0]))

	old := loadEditQuote(t, db, org, quote)
	assert.Equal(t, "SUPERSEDED", old.Status, "the edited version retires")
	assert.Equal(t, 1, old.Version)

	n, meta := auditRows(t, db, org, "quote.edited")
	assert.Equal(t, 1, n, "one quote.edited audit row")
	assert.Equal(t, "client negotiated freight", meta["note"])
	assert.EqualValues(t, 2, meta["version"])
	assert.Equal(t, quote.String(), meta["superseded_quote_id"])
	editLines, ok := meta["lines"].([]any)
	require.True(t, ok, "audit carries the per-line before/after")
	require.Len(t, editLines, 1)
	l0, _ := editLines[0].(map[string]any)
	assert.Equal(t, lineIDs[0].String(), l0["line_item_id"])
	before, err := decimal.NewFromString(l0["sell_before_usd"].(string))
	require.NoError(t, err)
	assert.True(t, decimal.NewFromInt(1150).Equal(before), "sell_before_usd: %s", l0["sell_before_usd"])
	after, err := decimal.NewFromString(l0["sell_after_usd"].(string))
	require.NoError(t, err)
	assert.True(t, decimal.NewFromInt(1200).Equal(after), "sell_after_usd: %s", l0["sell_after_usd"])
	assert.Equal(t, "USD", l0["original_currency"])
	assert.Equal(t, "1000", l0["original_amount"])

	assert.Equal(t, 0, sendJobs(t, db, quote), "the edit never enqueues the send job")
	assert.Equal(t, 0, sendJobs(t, db, newID))
	assert.Equal(t, 1, renderJobs(t, db, newID), "the replacement version stages its own render — Devin review")
	rfqSt, _ := rfqPark(t, db, org, rfq)
	assert.Equal(t, "READY", rfqSt, "the edit never moves the RFQ")
}

// TestEditEveryPinCarries: fields the engine pinned — quote_date,
// priced_at, inputs_hash, carrier offer, CIF, FX blob, margin and
// confidence — must survive verbatim on the new version.
func TestEditEveryPinCarries(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "edit-pins")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	rfq := seedRfq(t, db, org)
	quote, lineIDs := seedEditQuote(t, db, org, rfq)
	pricedAt := time.Date(2025, 3, 10, 9, 30, 0, 0, time.UTC)
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE app.quotes
			SET quote_date = '2025-03-10', priced_at = $2, inputs_hash = 'pin-hash',
			    cargo_cif_brl = 57500.00, cargo_cif_usd = 11500.00,
			    fx_rates_applied_json = '[{"source":"PTAX","currency":"USD"}]'::jsonb
			WHERE id = $1`, quote, pricedAt)
		return err
	}))

	rec := rig.postEdit(t, user, org, quote, editBody([]map[string]any{lineEdit(lineIDs[1], "999.99")}, ""))
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var body authapi.EditQuoteResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	newID := uuid.MustParse(body.ID)

	var newDate *time.Time
	var newPricedAt *time.Time
	var newCIF string
	var newCIFUSD string
	var newFx string
	var newMargin string
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT quote_date, priced_at, cargo_cif_brl::text, cargo_cif_usd::text,
			       fx_rates_applied_json::text, target_margin::text
			FROM app.quotes WHERE id = $1`, newID).
			Scan(&newDate, &newPricedAt, &newCIF, &newCIFUSD, &newFx, &newMargin)
	}))
	require.NotNil(t, newPricedAt)
	assert.True(t, pricedAt.Equal(*newPricedAt), "priced_at carries verbatim")
	require.NotNil(t, newDate)
	assert.Equal(t, "2025-03-10", newDate.Format("2006-01-02"))
	assert.Equal(t, "57500.00", newCIF)
	assert.Equal(t, "11500.00", newCIFUSD, "the canonical CIF pin carries too")
	assert.JSONEq(t, `[{"source":"PTAX","currency":"USD"}]`, newFx, "the applied-FX blob carries verbatim")
	assert.Equal(t, "0.1500", newMargin, "target_margin stays pinned")
}
