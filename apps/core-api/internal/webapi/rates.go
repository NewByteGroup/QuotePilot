package webapi

// GET /v1/rates/net-rate-tables — the org's negotiated carrier tables: one
// item per private_tariff_batches upload with carrier, lane and validity
// aggregated off its live private_tariffs rows, plus the count of quotes
// still pinned to expired tariff rows — all inside one InTenantReadTx
// snapshot. The fields the batch itself does not own (lane label, week
// label, the expiring threshold, the never-set progress percent) are
// documented in docs/plans/web-settings-api-decisions-rates.md.
import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
)

// expiringSoonDays bounds the "expiring" badge: an ACTIVE batch whose live
// coverage ends within this many days of today. The web mock implies a 3–5
// day window (its "active" fixture ends +5d, "expiring" +2d); the contract
// names no threshold — the decisions doc records it for Pedro+Marcelo.
const expiringSoonDays = 3

// statusBatchActive is the only app.batch_status whose validity rollup can
// mark a table usable (migration 0002). Every other status — PENDING_REVIEW
// today, anything the enum gains later — reports "processing": a table the
// pipeline has not finished reviewing must never claim to be in force.
const statusBatchActive = "ACTIVE"

// isoDate is the date-only literal format the status/stale comparisons use.
const isoDate = "2006-01-02"

// lanePairSep joins a locode pair inside the SQL mode() aggregate — '|'
// cannot appear in a LOCODE, so the mapper splits on it safely.
const lanePairSep = "|"

// ListNetRateTables implements the rates page. ResolveTenant on the mount
// already proved membership; an absent org context means a mis-mounted
// route and answers the fail-closed 401 — the inbox's own rule for a
// missing identity pair.
func (e *Endpoints) ListNetRateTables(ctx context.Context, _ authapi.ListNetRateTablesRequestObject) (authapi.ListNetRateTablesResponseObject, error) {
	orgID, ok := platform.OrgID(ctx)
	if !ok {
		return authapi.ListNetRateTables401JSONResponse{
			UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
		}, nil
	}
	var page authapi.NetRateTablePage
	err := e.runner.InTenantReadTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		page, err = e.netRateTablePage(ctx, tx, e.now())
		return err
	})
	if err != nil {
		return nil, err
	}
	return authapi.ListNetRateTables200JSONResponse(page), nil
}

// netRateTablePage runs the two reads — the aggregated table list and the
// stale-quote tally — off the one tx's snapshot.
func (e *Endpoints) netRateTablePage(ctx context.Context, tx pgx.Tx, now time.Time) (authapi.NetRateTablePage, error) {
	items, err := listNetRateTables(ctx, tx, now)
	if err != nil {
		return authapi.NetRateTablePage{}, err
	}
	stale, err := staleTariffQuoteCount(ctx, tx, now)
	if err != nil {
		return authapi.NetRateTablePage{}, err
	}
	return authapi.NetRateTablePage{Items: items, StaleQuoteCount: stale}, nil
}

// netRateRow is one batch plus its live-row aggregates: the dominant
// carrier, the dominant lane as a sep-joined locode pair, the distinct-lane
// count and the coverage window. The nullable members stay NULL while a
// pending batch has no rows — the parser writes private_tariffs before the
// human activation, so rowless means the parse has not landed yet.
type netRateRow struct {
	id         uuid.UUID
	sourceName string
	sourceType string
	status     string
	uploadedAt time.Time
	carrier    *string
	lanePair   *string
	laneCount  int
	validFrom  *time.Time
	validTo    *time.Time
}

// listNetRateTables is the item read: every batch, newest upload first.
// Tombstones (is_removed) are out of the aggregates — they mark a price
// gone, not coverage the table still offers. mode() picks the dominant
// carrier/lane so a sparse update batch reports what it mostly carries
// rather than an arbitrary row; RLS scopes everything to the tx's tenant.
func listNetRateTables(ctx context.Context, tx pgx.Tx, now time.Time) ([]authapi.NetRateTable, error) {
	rows, err := tx.Query(ctx, `
		SELECT b.id, coalesce(b.source_filename, ''),
		       b.source_type::text, b.status::text, b.created_at,
		       agg.carrier, agg.lane_pair, agg.lane_count,
		       agg.valid_from, agg.valid_until
		FROM app.private_tariff_batches AS b
		LEFT JOIN LATERAL (
			SELECT mode() WITHIN GROUP (ORDER BY t.carrier_or_agent) AS carrier,
			       mode() WITHIN GROUP (ORDER BY t.origin_locode || '|' || t.dest_locode) AS lane_pair,
			       count(DISTINCT (t.origin_locode, t.dest_locode)) AS lane_count,
			       min(t.valid_from) AS valid_from,
			       max(t.valid_until) AS valid_until
			FROM app.private_tariffs AS t
			WHERE t.batch_id = b.id AND NOT t.is_removed
		) AS agg ON true
		ORDER BY b.created_at DESC, b.id DESC`)
	if err != nil {
		return nil, fmt.Errorf("webapi: rates: list: %w", err)
	}
	defer rows.Close()
	items := []authapi.NetRateTable{}
	for rows.Next() {
		var r netRateRow
		if err := rows.Scan(&r.id, &r.sourceName, &r.sourceType, &r.status, &r.uploadedAt,
			&r.carrier, &r.lanePair, &r.laneCount, &r.validFrom, &r.validTo); err != nil {
			return nil, fmt.Errorf("webapi: rates: scan: %w", err)
		}
		items = append(items, mapNetRateTable(r, now))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("webapi: rates: rows: %w", err)
	}
	return items, nil
}

// staleTariffQuoteCount tallies the quotes still pinned to tariff rows
// whose window closed before today — the banner's "reprocess?" set. The pin
// is quote_line_items.private_tariff_id (migration 0002): replay reads the
// recorded row, so the row's own valid_until decides staleness — never the
// batch's current status.
func staleTariffQuoteCount(ctx context.Context, tx pgx.Tx, now time.Time) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `
		SELECT count(DISTINCT li.quote_id)
		FROM app.quote_line_items AS li
		JOIN app.private_tariffs AS t ON t.id = li.private_tariff_id
		WHERE t.valid_until < $1::date`, now.Format(isoDate)).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("webapi: rates: stale quotes: %w", err)
	}
	return n, nil
}

// mapNetRateTable folds one aggregated row into the contract item. now is
// the injected clock so the status rollup is testable — never time.Now
// inside the mapper. A rowless batch falls back to its upload date for the
// validity window — the only date the batch itself owns.
func mapNetRateTable(r netRateRow, now time.Time) authapi.NetRateTable {
	from, to := r.uploadedAt, r.uploadedAt
	if r.validFrom != nil && r.validTo != nil {
		from, to = *r.validFrom, *r.validTo
	}
	carrier := ""
	if r.carrier != nil {
		carrier = *r.carrier
	}
	return authapi.NetRateTable{
		ID:         openapi_types.UUID(r.id),
		Carrier:    carrier,
		Lane:       laneLabel(r.lanePair, r.laneCount),
		WeekLabel:  weekLabel(from),
		ValidFrom:  openapi_types.Date{Time: from},
		ValidTo:    openapi_types.Date{Time: to},
		UploadedAt: r.uploadedAt,
		FileName:   fileNameOr(r.sourceName, r.sourceType, r.uploadedAt),
		Status:     netRateStatus(r.status, to, now),
	}
}

// netRateStatus rolls the two-value batch enum plus the coverage window
// onto the contract's four statuses: only ACTIVE tables carry a meaningful
// window (expired ends before today, expiring ends inside expiringSoonDays,
// everything else is in force); every non-ACTIVE status is the in-flight
// "processing" bucket — the loud default a future enum value lands on.
func netRateStatus(dbStatus string, validTo, now time.Time) authapi.NetRateTableStatus {
	if dbStatus != statusBatchActive {
		return authapi.RateTableProcessing
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	end := time.Date(validTo.Year(), validTo.Month(), validTo.Day(), 0, 0, 0, 0, time.UTC)
	if end.Before(today) {
		return authapi.RateTableExpired
	}
	if !end.After(today.AddDate(0, 0, expiringSoonDays)) {
		return authapi.RateTableExpiring
	}
	return authapi.RateTableActive
}

// laneLabel renders the dominant "ORIG → DEST" pair; a multi-lane batch
// earns a "+N" suffix over the remaining distinct pairs, and a rowless
// batch renders "". The friendly lane names the mock shows ("Ásia →
// Santos") have no domain source yet — the decisions doc records that gap.
func laneLabel(pair *string, laneCount int) string {
	if pair == nil || *pair == "" {
		return ""
	}
	label := strings.Replace(*pair, lanePairSep, " → ", 1)
	if laneCount > 1 {
		label = fmt.Sprintf("%s +%d", label, laneCount-1)
	}
	return label
}

// weekLabel is the ISO-8601 week of the validity start in the mock's own
// "w44" shape — unpadded, off Go's ISOWeek.
func weekLabel(d time.Time) string {
	_, w := d.ISOWeek()
	return fmt.Sprintf("w%d", w)
}

// fileNameOr falls back when source_filename is NULL (an inbound-mail batch
// can carry no filename): "<source>-<upload date>", a deterministic label
// the contract's required string always carries.
func fileNameOr(name, sourceType string, uploadedAt time.Time) string {
	if name != "" {
		return name
	}
	return strings.ToLower(sourceType) + "-" + uploadedAt.Format(isoDate)
}
