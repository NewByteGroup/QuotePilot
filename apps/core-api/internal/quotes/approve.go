package quotes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/jobs"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/tenantdb"
)

// Quote status strings as the app.quote_status enum stores them (migration
// 0002). Approval keeps DRAFT — the send worker owns the flip to
// APPROVED_SENT; SUPERSEDED arrives only through recalculation (rule 9).
const (
	statusDraft        = "DRAFT"
	statusSuperseded   = "SUPERSEDED"
	statusApprovedSent = "APPROVED_SENT"
)

// approvedViaAPI is the provenance stamped on every endpoint approval.
const approvedViaAPI = "api"

// Endpoints implements the quote operations the strict surface delegates.
// runner is the only DB path (ADR-002); inserter stages the S5 job inside
// the same tenant transaction that stamps the approval — stamp, audit row
// and job commit or roll back together (spec section 3, ADR-004).
type Endpoints struct {
	runner   tenantdb.TenantRunner
	inserter jobs.JobInserter
}

// NewEndpoints binds the delegate. Production passes the tenant runner
// and the River client:
//
//	endpoints.Quotes = quotes.NewEndpoints(db, riverClient)
func NewEndpoints(runner tenantdb.TenantRunner, inserter jobs.JobInserter) *Endpoints {
	return &Endpoints{runner: runner, inserter: inserter}
}

// ApproveQuote implements POST /quotes/{id}/approve. The middleware chain
// (Authenticate + ResolveTenant + RequireRole) has already proven
// identity, membership and role; a missing ctx pair means a mis-mounted
// route and answers the uniform 401 like me.go's rule.
func (e *Endpoints) ApproveQuote(
	ctx context.Context,
	req authapi.ApproveQuoteRequestObject,
) (authapi.ApproveQuoteResponseObject, error) {
	orgID, ok := platform.OrgID(ctx)
	userID, ok2 := platform.UserID(ctx)
	if !ok || !ok2 {
		return approveUnauthenticated(), nil
	}
	out, err := e.approve(ctx, orgID, userID, platform.CorrelationUUID(ctx), uuid.UUID(req.ID))
	if err != nil {
		return nil, err
	}
	return out.response(uuid.UUID(req.ID)), nil
}

// approveKind is what the tenant transaction decided; response() maps it
// onto the contract's status codes.
type approveKind int

const (
	kindApproved approveKind = iota
	kindAlreadyApproved
	kindNotFound
	kindSuperseded
	kindNegativeMargin
	kindRejectedVersion
	kindPdfNotReady
)

// approveOutcome carries the decision plus the stored stamp the 200 body
// needs — for a no-op those are the first approval's values, so a
// re-approve answers byte-identically.
type approveOutcome struct {
	kind       approveKind
	status     string
	approvedAt time.Time
	approvedBy uuid.UUID
	usd        approveUSD
}

// approveUSD is the nullable canonical money trio the approval response
// exposes. Every pointer stays nil together on transition-era v1 rows.
type approveUSD struct {
	totalCost *authapi.Money
	final     *authapi.Money
	margin    *authapi.Money
}

// quoteRow is the slice of app.quotes the decision reads — locked FOR
// UPDATE so a concurrent approve/reject cannot interleave. The rejected_*
// pair rides along because both actions read them: approve must refuse a
// REJECTED version outright, and reject's idempotent no-op returns them.
type quoteRow struct {
	id           uuid.UUID
	rfqID        uuid.UUID
	status       string
	quoteNumber  string
	version      int
	approvedAt   *time.Time
	approvedBy   *uuid.UUID
	rejectedAt   *time.Time
	rejectedBy   *uuid.UUID
	pdfKey       *string
	pricingJSON  []byte
	totalCostUSD decimal.NullDecimal
	finalUSD     decimal.NullDecimal
}

// approve runs the whole Approval contract inside one InTenantTx: lock →
// refuse → margin gate → stamp → audit → enqueue.
func (e *Endpoints) approve(
	ctx context.Context,
	orgID, userID, correlationID, quoteID uuid.UUID,
) (approveOutcome, error) {
	var out approveOutcome
	err := e.runner.InTenantTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		q, found, err := lockQuote(ctx, tx, quoteID)
		if err != nil {
			return fmt.Errorf("quotes: approve: lock %s: %w", quoteID, err)
		}
		if !found {
			out = approveOutcome{kind: kindNotFound}
			return nil
		}
		// Refusal order per spec Approval: a retired version is refused
		// before the approval check — a superseded version that was once
		// approved must still 409, not no-op. REJECTED joins the retired
		// set (migration 0021): the analyst's refusal is terminal, so a
		// rejected version can never be approved back to life — only a
		// new DRAFT version moves the customer forward.
		switch {
		case q.status == statusSuperseded:
			out = approveOutcome{kind: kindSuperseded}
			return nil
		case q.status == statusRejected:
			out = approveOutcome{kind: kindRejectedVersion}
			return nil
		case q.approvedAt != nil || q.status == statusApprovedSent:
			// The no-op: already stamped, or already sent (which implies
			// stamped — a sent quote without approval fields is data
			// drift, surfaced as a fault rather than a false success).
			if q.approvedAt == nil || q.approvedBy == nil {
				return fmt.Errorf("quotes: approve: quote %s is %s without an approval stamp", quoteID, q.status)
			}
			out = approveOutcome{
				kind:       kindAlreadyApproved,
				status:     q.status,
				approvedAt: *q.approvedAt,
				approvedBy: *q.approvedBy,
				usd:        q.approveUSD(),
			}
			return nil
		}
		negative, err := negativeMargin(q.pricingJSON)
		if err != nil {
			return fmt.Errorf("quotes: approve: pricing_result_json on %s: %w", quoteID, err)
		}
		if negative {
			if err := audit(ctx, tx, orgID, &userID, "quote.approve_refused", q.id,
				map[string]any{"reason": "negative_margin"}); err != nil {
				return err
			}
			out = approveOutcome{kind: kindNegativeMargin}
			return nil
		}
		// Issue #121: the rendered PDF must exist before the send can be
		// released — approving an unrendered version would enqueue a send
		// the worker can only refuse. Key presence only: no storage call
		// runs under the row lock (the worker's own missing-object check
		// stays). Unlike negative_margin this refusal writes no audit —
		// it is recoverable render timing, not a policy violation.
		if q.pdfKey == nil || *q.pdfKey == "" {
			out = approveOutcome{kind: kindPdfNotReady}
			return nil
		}
		return e.stamp(ctx, tx, orgID, userID, correlationID, q, &out)
	})
	return out, err
}

// lockQuote SELECTs the version FOR UPDATE; RLS scopes the lookup so an
// unknown or other-tenant id is the same found=false.
func lockQuote(ctx context.Context, tx pgx.Tx, quoteID uuid.UUID) (quoteRow, bool, error) {
	var q quoteRow
	err := tx.QueryRow(ctx, `
		SELECT id, rfq_id, status::text, quote_number, version,
		       approved_at, approved_by_user_id,
		       rejected_at, rejected_by_user_id, pdf_storage_key,
		       pricing_result_json, total_cost_usd, final_price_usd
		FROM app.quotes WHERE id = $1 FOR UPDATE`, quoteID).
		Scan(&q.id, &q.rfqID, &q.status, &q.quoteNumber, &q.version,
			&q.approvedAt, &q.approvedBy,
			&q.rejectedAt, &q.rejectedBy, &q.pdfKey, &q.pricingJSON,
			&q.totalCostUSD, &q.finalUSD)
	if errors.Is(err, pgx.ErrNoRows) {
		return quoteRow{}, false, nil
	}
	return q, err == nil, err
}

// approveUSD projects the dual-written columns into the response. NULLs
// mean a transition-era v1 row and stay absent together; when both totals
// exist, the margin is arithmetic on the same version — never a decode of
// a second source or a live conversion.
func (q quoteRow) approveUSD() approveUSD {
	if !q.totalCostUSD.Valid || !q.finalUSD.Valid {
		return approveUSD{}
	}
	money := func(d decimal.Decimal) *authapi.Money {
		return &authapi.Money{Amount: d.StringFixed(2), Currency: "USD"}
	}
	return approveUSD{
		totalCost: money(q.totalCostUSD.Decimal),
		final:     money(q.finalUSD.Decimal),
		margin:    money(q.finalUSD.Decimal.Sub(q.totalCostUSD.Decimal)),
	}
}

// negativeMargin decodes the pinned engine output and applies the hard
// block (spec: priced below cost is never sent — checked at approval AND
// at send). A NULL or corrupt blob is contract drift, an error — a priced
// quote always carries its output envelope.
func negativeMargin(raw []byte) (bool, error) {
	if len(raw) == 0 {
		return false, errors.New("pricing_result_json is NULL")
	}
	var out pricing.Output
	if err := json.Unmarshal(raw, &out); err != nil {
		return false, fmt.Errorf("decode: %w", err)
	}
	// Output.NegativeMargin is version-aware: envelope v2 compares the
	// canonical USD totals, while v1 history keeps its BRL comparison.
	return out.NegativeMargin(), nil
}

// stamp is the commit sequence: approval fields, the quote.approved audit
// row, then the S5 job — unique on (kind, quote_id) via SendArgs.
func (e *Endpoints) stamp(
	ctx context.Context,
	tx pgx.Tx,
	orgID, userID, correlationID uuid.UUID,
	q quoteRow,
	out *approveOutcome,
) error {
	var approvedAt time.Time
	err := tx.QueryRow(ctx, `
		UPDATE app.quotes
		SET approved_at = now(), approved_by_user_id = $2,
		    approved_via = $3, updated_at = now()
		WHERE id = $1 RETURNING approved_at`,
		q.id, userID, approvedViaAPI).Scan(&approvedAt)
	if err != nil {
		return fmt.Errorf("quotes: approve: stamp %s: %w", q.id, err)
	}
	if err := audit(ctx, tx, orgID, &userID, "quote.approved", q.id,
		map[string]any{"quote_number": q.quoteNumber, "version": q.version}); err != nil {
		return err
	}
	if e.inserter == nil {
		return errors.New("quotes: approve: job inserter not configured")
	}
	if _, err := e.inserter.InsertTx(ctx, tx, jobs.SendArgs{
		OrganizationID: orgID,
		CorrelationID:  correlationID,
		QuoteID:        q.id,
	}, nil); err != nil {
		return fmt.Errorf("quotes: approve: enqueue quote_send %s: %w", q.id, err)
	}
	*out = approveOutcome{
		kind:       kindApproved,
		status:     q.status,
		approvedAt: approvedAt,
		approvedBy: userID,
		usd:        q.approveUSD(),
	}
	return nil
}

// audit writes one tenant_audit_logs row — approval and refusal alike,
// because refusal auditability is the point of the margin gate.
func audit(ctx context.Context, tx pgx.Tx, orgID uuid.UUID, actor *uuid.UUID, action string, quoteID uuid.UUID, meta map[string]any) error {
	if _, err := platform.NewStore(tx).InsertAuditLog(ctx, platform.AuditEntry{
		OrganizationID: orgID,
		ActorUserID:    actor,
		Action:         action,
		EntityType:     "quote",
		EntityID:       quoteID,
		Metadata:       meta,
	}); err != nil {
		return fmt.Errorf("quotes: approve: audit %q on %s: %w", action, quoteID, err)
	}
	return nil
}

// response maps the decision onto the contract's status codes; each
// refusal carries the machine-readable code the 409 body needs.
func (o approveOutcome) response(quoteID uuid.UUID) authapi.ApproveQuoteResponseObject {
	switch o.kind {
	case kindApproved, kindAlreadyApproved:
		return authapi.ApproveQuote200JSONResponse{
			ID:               quoteID.String(),
			Status:           authapi.QuoteStatus(o.status),
			ApprovedAt:       o.approvedAt,
			ApprovedByUserID: o.approvedBy.String(),
			TotalCostUsd:     o.usd.totalCost,
			FinalPriceUsd:    o.usd.final,
			MarginUsd:        o.usd.margin,
		}
	case kindNotFound:
		return authapi.ApproveQuote404JSONResponse{
			NotFoundJSONResponse: authapi.NotFoundJSONResponse(authapi.NewError(authapi.ErrorCodeNotFound)),
		}
	case kindSuperseded:
		return authapi.ApproveQuote409JSONResponse{
			ConflictJSONResponse: authapi.ConflictJSONResponse(authapi.NewError(authapi.ErrorCodeQuoteSuperseded)),
		}
	case kindRejectedVersion:
		return authapi.ApproveQuote409JSONResponse{
			ConflictJSONResponse: authapi.ConflictJSONResponse(authapi.NewError(authapi.ErrorCodeQuoteNotDraft)),
		}
	case kindNegativeMargin:
		return authapi.ApproveQuote409JSONResponse{
			ConflictJSONResponse: authapi.ConflictJSONResponse(authapi.NewError(authapi.ErrorCodeNegativeMargin)),
		}
	case kindPdfNotReady:
		return authapi.ApproveQuote409JSONResponse{
			ConflictJSONResponse: authapi.ConflictJSONResponse(authapi.NewError(authapi.ErrorCodeQuoteNotRendered)),
		}
	}
	return authapi.ApproveQuote500JSONResponse{
		InternalErrorJSONResponse: authapi.InternalErrorJSONResponse(authapi.NewError(authapi.ErrorCodeInternal)),
	}
}

// approveUnauthenticated is the fail-closed answer for a mis-mounted
// route — the same body the middleware emits for a bad token.
func approveUnauthenticated() authapi.ApproveQuoteResponseObject {
	return authapi.ApproveQuote401JSONResponse{
		UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
	}
}
