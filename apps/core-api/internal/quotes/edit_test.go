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

// editPricingJSON is the priced output the worker persisted for the
// edit fixture: a USD freight line and a BRL surcharge, groups and
// totals consistent with the lines.
func editPricingJSON(t *testing.T) []byte {
	t.Helper()
	dec := decimal.NewFromInt
	raw, err := json.Marshal(pricing.Output{
		Status: pricing.StatusComplete,
		Lines: []pricing.Line{
			{
				Category: pricing.CategoryIntlFreight, Group: pricing.GroupInternationalFreight,
				ChargeCode: "OCEAN", Description: "Ocean freight 40HQ", SourceType: pricing.SourcePrivateTariff,
				Currency: "USD", OriginalAmount: dec(1000), SellOriginal: dec(1150),
				FXRateUsed: dec(5), CostBRL: dec(5000), SellBRL: dec(5750),
				Flags: []string{},
			},
			{
				Category: pricing.CategorySurcharge, Group: pricing.GroupLocalFees,
				ChargeCode: "BL", Description: "BL issuance fee", SourceType: pricing.SourceOrgFixedRule,
				Currency: "BRL", OriginalAmount: dec(800), SellOriginal: dec(920),
				FXRateUsed: dec(1), CostBRL: dec(800), SellBRL: dec(920),
				Flags: []string{},
			},
		},
		Groups: []pricing.GroupTotal{
			{Group: pricing.GroupInternationalFreight, Currency: "USD", Cost: dec(1000), Sell: dec(1150)},
			{Group: pricing.GroupLocalFees, Currency: "BRL", Cost: dec(800), Sell: dec(920)},
		},
		TotalCostBRL:  dec(5800),
		FinalPriceBRL: dec(6670),
		InputsHash:    "hash-edit-fixture",
	})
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
				 inputs_hash, total_cost_brl, target_margin, final_price_brl,
				 overall_confidence, pricing_result_json)
			VALUES ($1, $2, $3, 1, 'DRAFT', 'hash-edit-fixture',
			        5800.00, 0.1500, 6670.00, 0.9000, $4)
			RETURNING id`, org, rfq, "Q-"+uuid.NewString()[:8], blob).Scan(&quoteID); err != nil {
			return err
		}
		for i, l := range []struct {
			cat, desc, src, ccy, orig, fx, cost, sell string
		}{
			{"INTL_FREIGHT", "Ocean freight 40HQ", "PRIVATE_TARIFF", "USD", "1000.0000", "5.000000", "5000.00", "5750.00"},
			{"SURCHARGE", "BL issuance fee", "ORG_FIXED_RULE", "BRL", "800.0000", "1.000000", "800.00", "920.00"},
		} {
			if _, err := tx.Exec(ctx, `
				INSERT INTO app.quote_line_items
					(id, organization_id, quote_id, sort_order, category, description,
					 source_type, original_currency, original_amount, fx_rate_used,
					 cost_amount_brl, sell_amount_brl, line_confidence)
				VALUES ($1,$2,$3,$4,$5::app.quote_line_category,$6,$7::app.line_source_type,
				        $8,$9,$10,$11,$12,0.9000)`,
				lineIDs[i], org, quoteID, i, l.cat, l.desc, l.src, l.ccy, l.orig, l.fx, l.cost, l.sell); err != nil {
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
	Status      string
	QuoteNumber string
	Version     int
	TotalCost   string
	FinalPrice  string
	ApprovedAt  *time.Time
	PDFKey      *string
	InputsHash  *string
	Confidence  string
}

func loadEditQuote(t *testing.T, db *tenantdb.DB, org, quote uuid.UUID) editColumns {
	t.Helper()
	var q editColumns
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT status::text, quote_number, version, total_cost_brl::text,
			       final_price_brl::text, approved_at, pdf_storage_key,
			       inputs_hash, overall_confidence::text
			FROM app.quotes WHERE id = $1`, quote).
			Scan(&q.Status, &q.QuoteNumber, &q.Version, &q.TotalCost,
				&q.FinalPrice, &q.ApprovedAt, &q.PDFKey, &q.InputsHash, &q.Confidence)
	}))
	return q
}

// editLineColumns reads back one line row's persisted sells and flags.
type editLineColumns struct {
	SellBRL string
	FxRate  string
	CostBRL string
	Flags   []string
}

func loadEditLines(t *testing.T, db *tenantdb.DB, org, quote uuid.UUID) []editLineColumns {
	t.Helper()
	var lines []editLineColumns
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT sell_amount_brl::text, fx_rate_used::text, cost_amount_brl::text, flags::text
			FROM app.quote_line_items WHERE quote_id = $1 ORDER BY sort_order`, quote)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l editLineColumns
			var flags []byte
			if err := rows.Scan(&l.SellBRL, &l.FxRate, &l.CostBRL, &flags); err != nil {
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
	assert.Equal(t, "5800.00", fresh.TotalCost, "costs never move")
	assert.Equal(t, "6920.00", fresh.FinalPrice, "final = 6000 + 920")
	assert.Nil(t, fresh.ApprovedAt, "the edit never approves")
	assert.Nil(t, fresh.PDFKey, "the edit never inherits a PDF")
	require.NotNil(t, fresh.InputsHash)
	assert.Equal(t, "hash-edit-fixture", *fresh.InputsHash, "inputs are identical — only sells moved")
	assert.Equal(t, "0.9000", fresh.Confidence)

	lines := loadEditLines(t, db, org, newID)
	require.Len(t, lines, 2)
	assert.Equal(t, "6000.00", lines[0].SellBRL, "sell_brl = 1200 x pinned 5.0")
	assert.Equal(t, "5.000000", lines[0].FxRate, "the FX pin carries over")
	assert.Equal(t, "5000.00", lines[0].CostBRL, "costs never move")
	assert.Contains(t, lines[0].Flags, pricing.FlagManualEdit)
	assert.Equal(t, "920.00", lines[1].SellBRL, "the untouched line is identical")
	assert.NotContains(t, lines[1].Flags, pricing.FlagManualEdit)

	stored := loadPricingOutput(t, db, org, newID)
	require.Len(t, stored.Lines, 2)
	assert.True(t, decimal.NewFromInt(1200).Equal(stored.Lines[0].SellOriginal),
		"the JSON line carries the substituted sell: %s", stored.Lines[0].SellOriginal)
	assert.True(t, decimal.NewFromInt(6000).Equal(stored.Lines[0].SellBRL))
	assert.True(t, decimal.NewFromInt(6920).Equal(stored.FinalPriceBRL),
		"the persisted final equals the rounded line sum — the 0002 invariant")
	require.Len(t, stored.Groups, 2)
	assert.True(t, decimal.NewFromInt(1200).Equal(stored.Groups[0].Sell), "the USD group re-sums")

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
	before, err := decimal.NewFromString(l0["sell_before"].(string))
	require.NoError(t, err)
	assert.True(t, decimal.NewFromInt(1150).Equal(before), "sell_before: %s", l0["sell_before"])
	after, err := decimal.NewFromString(l0["sell_after"].(string))
	require.NoError(t, err)
	assert.True(t, decimal.NewFromInt(1200).Equal(after), "sell_after: %s", l0["sell_after"])
	assert.Equal(t, "USD", l0["currency"])

	assert.Equal(t, 0, sendJobs(t, db, quote), "the edit never enqueues the send job")
	assert.Equal(t, 0, sendJobs(t, db, newID))
	assert.Equal(t, "READY", rfqStatus(t, db, org, rfq), "the edit never moves the RFQ")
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
			    cargo_cif_brl = 12345.67, fx_rates_applied_json = '[{"source":"CARRIER"}]'::jsonb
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
	var newFx string
	var newMargin string
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT quote_date, priced_at, cargo_cif_brl::text,
			       fx_rates_applied_json::text, target_margin::text
			FROM app.quotes WHERE id = $1`, newID).
			Scan(&newDate, &newPricedAt, &newCIF, &newFx, &newMargin)
	}))
	require.NotNil(t, newPricedAt)
	assert.True(t, pricedAt.Equal(*newPricedAt), "priced_at carries verbatim")
	require.NotNil(t, newDate)
	assert.Equal(t, "2025-03-10", newDate.Format("2006-01-02"))
	assert.Equal(t, "12345.67", newCIF)
	assert.JSONEq(t, `[{"source":"CARRIER"}]`, newFx, "the applied-FX blob carries verbatim")
	assert.Equal(t, "0.1500", newMargin, "target_margin stays pinned")
}

// TestEditRetiredRefused: SUPERSEDED, approved-DRAFT, APPROVED_SENT and
// REJECTED versions all refuse — the eligible state is the live
// unapproved DRAFT only.
func TestEditRetiredRefused(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "edit-retired")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RolePricingAnalyst)

	// SUPERSEDED answers its own 409 code.
	sup, _ := seedEditQuote(t, db, org, seedRfq(t, db, org))
	setQuoteStatus(t, db, org, sup, "SUPERSEDED")
	rec := rig.postEdit(t, user, org, sup,
		editBody([]map[string]any{lineEdit(uuid.New(), "1.00")}, ""))
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"error":"quote_superseded","message":"this quote version was superseded — act on the latest version"}`, rec.Body.String())

	// An approved-but-unsent DRAFT is spoken for by the send worker.
	approved, _ := seedEditQuote(t, db, org, seedRfq(t, db, org))
	stampApproved(t, db, org, approved, user)
	rec = rig.postEdit(t, user, org, approved,
		editBody([]map[string]any{lineEdit(uuid.New(), "1.00")}, ""))
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"error":"quote_not_draft","message":"this quote version is not an unapproved draft — rejected, approved and sent versions are read-only history"}`, rec.Body.String())

	// APPROVED_SENT is history.
	sent, _ := seedEditQuote(t, db, org, seedRfq(t, db, org))
	setQuoteStatus(t, db, org, sent, "APPROVED_SENT")
	rec = rig.postEdit(t, user, org, sent,
		editBody([]map[string]any{lineEdit(uuid.New(), "1.00")}, ""))
	assert.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())

	// REJECTED is terminal — the customer's path forward is a new
	// version, never an edit of the refused one.
	rejected, _ := seedEditQuote(t, db, org, seedRfq(t, db, org))
	stampRejected(t, db, org, rejected, user)
	rec = rig.postEdit(t, user, org, rejected,
		editBody([]map[string]any{lineEdit(uuid.New(), "1.00")}, ""))
	assert.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())

	n, _ := auditRows(t, db, org, "quote.edited")
	assert.Equal(t, 0, n, "refusals write no edit audit")
}

// TestEditValidationMatrix: every format-level refusal answers the same
// 422 validation_failed and writes nothing — duplicate ids, bad uuid
// shapes, non-decimal/negative/over-precision/over-ceiling amounts, an
// empty edits list and an oversized note.
func TestEditValidationMatrix(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "edit-valid")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	quote, lineIDs := seedEditQuote(t, db, org, seedRfq(t, db, org))

	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"empty edits", map[string]any{"edits": []any{}}},
		{"missing edits", map[string]any{"note": "x"}},
		{"duplicate line", editBody([]map[string]any{lineEdit(lineIDs[0], "1.00"), lineEdit(lineIDs[0], "2.00")}, "")},
		{"bad uuid", editBody([]map[string]any{{"line_item_id": "not-a-uuid", "amount": "1.00"}}, "")},
		{"negative amount", editBody([]map[string]any{lineEdit(lineIDs[0], "-5.00")}, "")},
		{"over-precision amount", editBody([]map[string]any{lineEdit(lineIDs[0], "1.234")}, "")},
		{"exponent amount", editBody([]map[string]any{lineEdit(lineIDs[0], "1e6")}, "")},
		{"non-numeric amount", editBody([]map[string]any{lineEdit(lineIDs[0], "lots")}, "")},
		{"empty amount", editBody([]map[string]any{lineEdit(lineIDs[0], "")}, "")},
		{"over-ceiling amount", editBody([]map[string]any{lineEdit(lineIDs[0], "1000000000000.00")}, "")},
		{"oversized note", editBody([]map[string]any{lineEdit(lineIDs[0], "1.00")}, strings.Repeat("x", 2001))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := rig.postEdit(t, user, org, quote, tc.body)
			assert.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
			assert.JSONEq(t, `{"error":"validation_failed","message":"the request failed validation — check the submitted fields"}`, rec.Body.String())
		})
	}

	// The version never moved — every refusal rolls back.
	fresh := loadEditQuote(t, db, org, quote)
	assert.Equal(t, "DRAFT", fresh.Status)
	assert.Equal(t, 1, fresh.Version)
	n, _ := auditRows(t, db, org, "quote.edited")
	assert.Equal(t, 0, n)
}

// TestEditForeignLineItem: a well-formed line_item_id the version does
// not carry — another quote's line or a minted id — fails the whole
// request 422: the edit is atomic, never partial.
func TestEditForeignLineItem(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "edit-foreign")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	quote, lineIDs := seedEditQuote(t, db, org, seedRfq(t, db, org))
	_, otherLines := seedEditQuote(t, db, org, seedRfq(t, db, org))

	for _, tc := range []struct {
		name   string
		lineID uuid.UUID
	}{
		{"sibling version's line", otherLines[0]},
		{"never-issued id", uuid.New()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The valid edit lands in the same request: nothing applies.
			rec := rig.postEdit(t, user, org, quote,
				editBody([]map[string]any{lineEdit(lineIDs[0], "1200.00"), lineEdit(tc.lineID, "1.00")}, ""))
			assert.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
			fresh := loadEditQuote(t, db, org, quote)
			assert.Equal(t, "DRAFT", fresh.Status, "a refused edit never supersedes")
			assert.Equal(t, 1, fresh.Version)
		})
	}
}

// TestEditUnknownAndCrossTenant404 proves the two 404 cases: an id no
// tenant owns and an id another tenant owns both answer the uniform
// not_found — RLS makes the cross-tenant row invisible to the FOR UPDATE.
func TestEditUnknownAndCrossTenant404(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	orgA, orgB := uuid.New(), uuid.New()
	testenv.SeedOrganization(t, orgA, "edit-404a")
	testenv.SeedOrganization(t, orgB, "edit-404b")
	user := seedUser(t)
	seedMembership(t, orgB, user, platform.RoleOwner)
	foreign, foreignLines := seedEditQuote(t, db, orgA, seedRfq(t, db, orgA))

	rec := rig.postEdit(t, user, orgB, uuid.New(),
		editBody([]map[string]any{lineEdit(uuid.New(), "1.00")}, ""))
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"error":"not_found","message":"the requested resource does not exist"}`, rec.Body.String())

	rec = rig.postEdit(t, user, orgB, foreign,
		editBody([]map[string]any{lineEdit(foreignLines[0], "1.00")}, ""))
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String(),
		"cross-tenant quote ids are invisible — the same uniform 404")

	q := loadEditQuote(t, db, orgA, foreign)
	assert.Equal(t, "DRAFT", q.Status, "a 404 never writes")
	assert.Equal(t, 1, q.Version)
}

// TestEditRoleMatrix covers the decision's role set: OWNER and
// PRICING_ANALYST may edit; ADMIN — allowed to approve — gets the
// RequireRole 403, like reject.
func TestEditRoleMatrix(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	for _, tc := range []struct {
		role string
		want int
	}{
		{platform.RoleOwner, http.StatusCreated},
		{platform.RolePricingAnalyst, http.StatusCreated},
		{platform.RoleAdmin, http.StatusForbidden},
	} {
		t.Run(tc.role, func(t *testing.T) {
			org := uuid.New()
			testenv.SeedOrganization(t, org, "edit-role-"+strings.ToLower(tc.role))
			user := seedUser(t)
			seedMembership(t, org, user, tc.role)
			quote, lineIDs := seedEditQuote(t, db, org, seedRfq(t, db, org))
			rec := rig.postEdit(t, user, org, quote,
				editBody([]map[string]any{lineEdit(lineIDs[0], "1300.00")}, ""))
			assert.Equal(t, tc.want, rec.Code, "%s edit: %s", tc.role, rec.Body.String())
		})
	}
}

// TestEditNoBodyAndMalformed: an absent payload is the binder's 400, not
// semantic 422 — requestBody is required; malformed JSON dies the same
// way.
func TestEditNoBodyAndMalformed(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "edit-body")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	quote, _ := seedEditQuote(t, db, org, seedRfq(t, db, org))

	rec := rig.postEdit(t, user, org, quote, nil)
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())

	raw, err := rig.cfg.SignAccess(user, uuid.New(), time.Now())
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/quotes/"+quote.String()+"/edit",
		strings.NewReader(`{"edits":[`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "qp_access", Value: raw})
	req.Header.Set("X-Organization-Id", org.String())
	rec = httptest.NewRecorder()
	rig.handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

// TestEditUnauthenticated: no qp_access cookie → the middleware's 401
// before any tenant work; a memberless user → ResolveTenant's 404.
func TestEditUnauthenticated(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "edit-unauth")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	quote, lineIDs := seedEditQuote(t, db, org, seedRfq(t, db, org))

	req := httptest.NewRequest(http.MethodPost, "/quotes/"+quote.String()+"/edit",
		strings.NewReader(`{"edits":[{"line_item_id":"`+lineIDs[0].String()+`","amount":"1.00"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Organization-Id", org.String())
	rec := httptest.NewRecorder()
	rig.handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	stranger := seedUser(t)
	rec = rig.postEdit(t, stranger, org, quote,
		editBody([]map[string]any{lineEdit(lineIDs[0], "1.00")}, ""))
	assert.Equal(t, http.StatusNotFound, rec.Code)
	fresh := loadEditQuote(t, db, org, quote)
	assert.Equal(t, 1, fresh.Version, "an unauthorized edit writes nothing")
}

// TestEditEditedVersionEditableAgain: the new DRAFT version is itself
// editable — chained edits keep superseding the previous current
// version (the analyst iterating on a quote).
func TestEditEditedVersionEditableAgain(t *testing.T) {
	db := testenv.Open(t)
	rig := newEditRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "edit-chain")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	quote, lineIDs := seedEditQuote(t, db, org, seedRfq(t, db, org))

	first := rig.postEdit(t, user, org, quote,
		editBody([]map[string]any{lineEdit(lineIDs[0], "1200.00")}, ""))
	require.Equal(t, http.StatusCreated, first.Code, first.Body.String())
	var v2 authapi.EditQuoteResponse
	require.NoError(t, json.Unmarshal(first.Body.Bytes(), &v2))
	v2ID := uuid.MustParse(v2.ID)

	// The new version's line ids are fresh copies — resolve them, then
	// edit v2 itself.
	var v2Line uuid.UUID
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT id FROM app.quote_line_items WHERE quote_id = $1 AND sort_order = 0`, v2ID).Scan(&v2Line)
	}))
	second := rig.postEdit(t, user, org, v2ID,
		editBody([]map[string]any{lineEdit(v2Line, "1400.00")}, ""))
	require.Equal(t, http.StatusCreated, second.Code, second.Body.String())
	var v3 authapi.EditQuoteResponse
	require.NoError(t, json.Unmarshal(second.Body.Bytes(), &v3))
	assert.Equal(t, 3, v3.Version, "v2's edit mints v3")
	assert.NotEqual(t, v2.QuoteNumber, v3.QuoteNumber, "every version carries its own number")

	mid := loadEditQuote(t, db, org, v2ID)
	assert.Equal(t, "SUPERSEDED", mid.Status, "v2 retires when v3 lands")
	latest := loadEditQuote(t, db, org, uuid.MustParse(v3.ID))
	assert.Equal(t, "DRAFT", latest.Status)
	assert.Equal(t, "7920.00", latest.FinalPrice, "final = 1400 x 5 + 920")

	n, _ := auditRows(t, db, org, "quote.edited")
	assert.Equal(t, 2, n, "each edit audits")
}
