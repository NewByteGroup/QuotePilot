package webapi

// connectors.go — GET /v1/connectors/overview: the settings console's
// connector cards. Same Layer C domain the /ops surface reads
// (app.connectors, app.healing_sessions, app.public_snapshots — platform
// global, no RLS of their own), org-scoped through
// organization_connector_preferences inside InTenantReadTx: a source the
// org disabled drops out of every card and counter.
// Field derivations the domain cannot express 1:1 are documented in
// docs/plans/web-settings-api-decisions-overviews.md.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/shopspring/decimal"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
)

// connectorRow is the registry slice one Connector card maps from;
// repairing folds the two signals a live repair leaves: the HEALING
// status itself or an open session row (they move together through the
// provisioned transitions, but the flag stays honest if either lags).
type connectorRow struct {
	id            uuid.UUID
	slug          string
	displayName   string
	status        string
	score         decimal.NullDecimal
	lastScrapedAt *time.Time
	createdAt     time.Time
	repairing     bool
}

func connectorOverview(ctx context.Context, tx pgx.Tx, now time.Time) (authapi.ConnectorOverview, error) {
	rows, err := listConnectorRows(ctx, tx)
	if err != nil {
		return authapi.ConnectorOverview{}, err
	}
	agg, err := loadRepairAggregates(ctx, tx, now)
	if err != nil {
		return authapi.ConnectorOverview{}, err
	}
	snapshots, err := countRecentSnapshots(ctx, tx, now.Add(-recentDataWindow))
	if err != nil {
		return authapi.ConnectorOverview{}, err
	}
	live, err := loadLiveRepair(ctx, tx)
	if err != nil {
		return authapi.ConnectorOverview{}, err
	}
	return authapi.ConnectorOverview{
		Connectors: mapConnectorCards(rows),
		Stats:      connectorStats(rows, agg, snapshots),
		LiveRepair: live,
	}, nil
}

// repairOverview assembles current + queue + history + stats — the same
// aggregates the connector page reads, so both pages can never disagree.
func listConnectorRows(ctx context.Context, tx pgx.Tx) ([]connectorRow, error) {
	rows, err := tx.Query(ctx, `
		SELECT c.id, c.slug, c.display_name, c.status::text, c.confidence_score,
		       c.last_scraped_at, c.created_at,
		       (c.status = 'HEALING' OR EXISTS (
		         SELECT 1 FROM app.healing_sessions AS h
		         WHERE h.connector_id = c.id AND h.status IN ('OPEN', 'PR_READY')))
		FROM app.connectors AS c
		WHERE `+enabledConnectorFilter+`
		ORDER BY c.slug`)
	if err != nil {
		return nil, fmt.Errorf("webapi: connectors: list: %w", err)
	}
	defer rows.Close()
	out := []connectorRow{}
	for rows.Next() {
		var r connectorRow
		if err := rows.Scan(&r.id, &r.slug, &r.displayName, &r.status,
			&r.score, &r.lastScrapedAt, &r.createdAt, &r.repairing); err != nil {
			return nil, fmt.Errorf("webapi: connectors: scan: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("webapi: connectors: rows: %w", err)
	}
	return out, nil
}

// loadRepairAggregates fills the shared session tally: sessions opened in
// the week and in the day (the collection-failure proxy — a session opens
// only when a run degrades its connector), MERGED/FAILED resolved in the
// week, and the mean open→resolved duration in minutes.
func countRecentSnapshots(ctx context.Context, tx pgx.Tx, since time.Time) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `
		SELECT count(*)
		FROM app.public_snapshots AS s
		JOIN app.connectors AS c ON c.id = s.connector_id
		WHERE s.created_at >= $1 AND `+enabledConnectorFilter, since).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("webapi: connectors: snapshots: %w", err)
	}
	return n, nil
}

// queryRepairSessions runs the shared session select under one outer
// filter — the inner query numbers sessions globally before the enabled
// cut, so numbers stay stable across org views (gaps are real sessions
// on sources the org disabled).
func mapConnectorCards(rows []connectorRow) []authapi.Connector {
	cards := make([]authapi.Connector, 0, len(rows))
	for _, r := range rows {
		cards = append(cards, authapi.Connector{
			ID:            openapi_types.UUID(r.id),
			Name:          r.displayName,
			Kind:          connectorKind(r.slug),
			HealthPercent: connectorHealthPercent(r),
			LatencyMs:     0, // no latency is measured anywhere — deltas doc
			CollectedAt:   connectorCollectedAt(r),
			Repairing:     r.repairing,
		})
	}
	return cards
}

// connectorKind implements the source-kind truth Pedro+Marcelo ratified
// for v1 on 2025-12-01: the registry stores no category column, so the
// slug convention is normative. A `ptax` slug is the Banco Central
// reference feed (fx_reference); otherwise an `fx` slug is a carrier
// daily-rate feed (fx); everything else is a public tariff — v1's only
// emitted rates kind is terminal_storage_bands (connector_output contract).
func connectorKind(slug string) authapi.ConnectorKind {
	switch {
	case strings.Contains(slug, "ptax"):
		return authapi.FxReference
	case strings.Contains(slug, "fx"):
		return authapi.Fx
	default:
		return authapi.PublicTariff
	}
}

// connectorHealthPercent is the card's 0-100 health: the persisted
// S_conf scaled up. A connector without a score yet takes its status's
// floor — HEALTHY reads 100, anything else 0 — rather than a fabricated
// middle value.
func connectorHealthPercent(r connectorRow) int {
	score := r.score
	if !score.Valid {
		if r.status != connectorHealthy {
			return 0
		}
		score = decimal.NewNullDecimal(decimal.NewFromInt(1))
	}
	pct := int(score.Decimal.Mul(decimal.NewFromInt(100)).Round(0).IntPart())
	return max(0, min(100, pct))
}

// connectorCollectedAt is the last run stamp; a never-scraped connector
// falls back to its registration time so the required non-null field
// stays a real timestamp (flagged in the deltas doc).
func connectorCollectedAt(r connectorRow) time.Time {
	if r.lastScrapedAt != nil {
		return *r.lastScrapedAt
	}
	return r.createdAt
}

// connectorStats folds the card rows plus the shared aggregates into the
// header counters.
func connectorStats(rows []connectorRow, agg repairAggregates, snapshots24h int) authapi.ConnectorStats {
	return authapi.ConnectorStats{
		ActiveSources:         len(rows),
		SourceKindsSummary:    sourceKindsSummary(rows),
		AverageHealthPercent:  averageHealth(rows),
		DegradedSourceNames:   degradedNames(rows),
		Repairs7D:             agg.opened7d,
		RepairMeanMinutes:     agg.mttrMinutes,
		Snapshots24H:          snapshots24h,
		CollectionFailures24H: agg.opened24h,
	}
}

// averageHealth is the mean effective health as the contract's one-
// decimal string; an empty set reports "0.0", never a fabricated mean.
func averageHealth(rows []connectorRow) authapi.DecimalPercent {
	if len(rows) == 0 {
		return "0.0"
	}
	sum := decimal.Zero
	for _, r := range rows {
		sum = sum.Add(decimal.NewFromInt(int64(connectorHealthPercent(r))))
	}
	return sum.Div(decimal.NewFromInt(int64(len(rows)))).StringFixed(1)
}

// degradedNames lists the unhealthy display names — DEGRADED and the
// still-unhealthy HEALING alike (the mock badges its repairing source as
// degraded too).
func degradedNames(rows []connectorRow) []string {
	names := []string{}
	for _, r := range rows {
		if r.status != connectorHealthy {
			names = append(names, r.displayName)
		}
	}
	return names
}

// kindLabels mirrors the client's KIND_LABELS so the summary line speaks
// the page's own pt-BR vocabulary.
var kindLabels = map[authapi.ConnectorKind]string{
	authapi.Fx:           "câmbio",
	authapi.PublicTariff: "tarifas públicas",
	authapi.FxReference:  "câmbio referência",
}

// kindOrder pins a stable label order independent of registry order.
var kindOrder = []authapi.ConnectorKind{authapi.Fx, authapi.PublicTariff, authapi.FxReference}

// sourceKindsSummary joins the distinct kind labels present in the org's
// enabled set — an honest description of what is actually registered.
func sourceKindsSummary(rows []connectorRow) string {
	present := map[authapi.ConnectorKind]bool{}
	for _, r := range rows {
		present[connectorKind(r.slug)] = true
	}
	labels := []string{}
	for _, k := range kindOrder {
		if present[k] {
			labels = append(labels, kindLabels[k])
		}
	}
	return strings.Join(labels, ", ")
}

// buildRepairTimeline renders one session's event list. healing_sessions
// stores only created_at/resolved_at — mid-flight transitions carry no
// stamp, so completion events pin the final bound (eventStamp) until the
// schema records them (deltas doc).
