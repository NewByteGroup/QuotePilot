package webapi

// overviews.go — GET /v1/connectors/overview and GET /v1/repairs/overview:
// the settings console's shared-source pages. Both wrap the same Layer C
// domain the /ops surface reads — app.connectors, app.healing_sessions
// and app.public_snapshots are platform-global and qp_app keeps SELECT —
// but scoped to the caller's organization through
// organization_connector_preferences: a disabled source drops out of
// every card, queue item, session row and counter here, so the org sees
// its own sources while /ops keeps the platform-wide view. Reads run
// inside InTenantReadTx like the inbox: the pinned tenant GUC is what
// scopes the Layer B preference join — the Layer C tables themselves
// carry no RLS at all.
//
// Fields the domain cannot express 1:1 — connector kind from the
// registry slug, queue states, mid-flight event timestamps, session
// numbers — follow the derivations documented in
// docs/plans/web-settings-api-decisions-overviews.md.
import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/shopspring/decimal"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
)

// The app.connector_status / app.healing_status text forms (migration
// 0002) — compared as ::text like the ops reads, so no enum casts.
const (
	connectorHealthy  = "HEALTHY"
	connectorDegraded = "DEGRADED"
	connectorHealing  = "HEALING"

	sessionOpen    = "OPEN"
	sessionPRReady = "PR_READY"
	sessionMerged  = "MERGED"
	sessionFailed  = "FAILED"
)

// Repair counters read a rolling week; snapshot and failure counters a
// rolling day. Both slide off the injected clock — never time.Now inside
// the tx.
const (
	repairStatsWindow = 7 * 24 * time.Hour
	recentDataWindow  = 24 * time.Hour
)

// enabledConnectorFilter is the org-scope fragment every overview query
// shares: inside InTenantReadTx the preferences table is RLS-narrowed to
// the pinned org, so a missing row means the tenant never disabled the
// source (the column's own DEFAULT true governs).
const enabledConnectorFilter = `
	NOT EXISTS (
		SELECT 1 FROM app.organization_connector_preferences AS p
		WHERE p.connector_id = c.id AND NOT p.enabled
	)`

// repairSessionSelect is the session+connector+snapshot join both
// repair reads share: the /ops healing read ported from
// db/queries/ops.sql plus the pinned failing snapshot's score (the
// anomaly's evidence), the connector's live score (fallback) and a
// creation-ordinal session number — the table stores no number, so the
// contract's sessionNumber is the global position (deltas doc).
const repairSessionSelect = `
	SELECT h.id, c.display_name, h.status::text, h.created_at, h.resolved_at,
	       h.devin_session_url, h.github_pr_url, h.pytest_passed,
	       s.confidence_score, s.check_results_json, c.confidence_score,
	       row_number() OVER (ORDER BY h.created_at, h.id) AS session_number,
	       ` + enabledConnectorFilter + ` AS enabled
	FROM app.healing_sessions AS h
	JOIN app.connectors AS c ON c.id = h.connector_id
	LEFT JOIN app.public_snapshots AS s ON s.id = h.failing_snapshot_id`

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

// repairSessionRow is the join slice both the timeline and the history
// table map from. failScore/failChecks come off the pinned failing
// snapshot; connScore is the connector's current score — the anomaly
// prefers the pinned evidence and falls back to the live one.
type repairSessionRow struct {
	id            uuid.UUID
	connectorName string
	status        string
	number        int
	createdAt     time.Time
	resolvedAt    *time.Time
	devinURL      *string
	githubPRURL   *string
	pytestPassed  *bool
	failScore     decimal.NullDecimal
	failChecks    []byte
	connScore     decimal.NullDecimal
}

// repairAggregates is the one-row session tally both endpoints' stats
// read — opened in the window, opened today, resolved/escalated in the
// window and the mean repair duration.
type repairAggregates struct {
	opened7d    int
	opened24h   int
	resolved7d  int
	escalated7d int
	mttrMinutes int
}

// GetConnectorOverview implements GET /v1/connectors/overview. Resolve-
// TenantDefault on the mount already proved membership; an absent org
// context means a mis-mounted route and answers the fail-closed 401.
func (e *Endpoints) GetConnectorOverview(ctx context.Context, _ authapi.GetConnectorOverviewRequestObject) (authapi.GetConnectorOverviewResponseObject, error) {
	orgID, ok := platform.OrgID(ctx)
	if !ok {
		return authapi.GetConnectorOverview401JSONResponse{
			UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
		}, nil
	}
	var page authapi.ConnectorOverview
	err := e.runner.InTenantReadTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		page, err = connectorOverview(ctx, tx, e.now())
		return err
	})
	if err != nil {
		return nil, err
	}
	return authapi.GetConnectorOverview200JSONResponse(page), nil
}

// GetRepairOverview implements GET /v1/repairs/overview — same org gate
// and one-tx snapshot as the connector page.
func (e *Endpoints) GetRepairOverview(ctx context.Context, _ authapi.GetRepairOverviewRequestObject) (authapi.GetRepairOverviewResponseObject, error) {
	orgID, ok := platform.OrgID(ctx)
	if !ok {
		return authapi.GetRepairOverview401JSONResponse{
			UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
		}, nil
	}
	var page authapi.RepairOverview
	err := e.runner.InTenantReadTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		page, err = repairOverview(ctx, tx, e.now())
		return err
	})
	if err != nil {
		return nil, err
	}
	return authapi.GetRepairOverview200JSONResponse(page), nil
}

// connectorOverview assembles cards + stats + live repair off one tx.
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
func repairOverview(ctx context.Context, tx pgx.Tx, now time.Time) (authapi.RepairOverview, error) {
	current, err := loadLiveRepair(ctx, tx)
	if err != nil {
		return authapi.RepairOverview{}, err
	}
	queue, err := listRepairQueue(ctx, tx)
	if err != nil {
		return authapi.RepairOverview{}, err
	}
	history, err := listRepairHistory(ctx, tx)
	if err != nil {
		return authapi.RepairOverview{}, err
	}
	agg, err := loadRepairAggregates(ctx, tx, now)
	if err != nil {
		return authapi.RepairOverview{}, err
	}
	return authapi.RepairOverview{
		Current: current,
		Queue:   queue,
		History: history,
		Stats:   repairStats(agg, len(queue)),
	}, nil
}

// listConnectorRows is the registry read — the /ops connector query's
// column set plus the repairing flag, narrowed to enabled sources and
// slug-ordered like ListOpsConnectors.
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
func loadRepairAggregates(ctx context.Context, tx pgx.Tx, now time.Time) (repairAggregates, error) {
	var a repairAggregates
	err := tx.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE h.created_at >= $1),
		       count(*) FILTER (WHERE h.created_at >= $2),
		       count(*) FILTER (WHERE h.status = 'MERGED' AND h.resolved_at >= $1),
		       count(*) FILTER (WHERE h.status = 'FAILED' AND h.resolved_at >= $1),
		       coalesce(round(avg(extract(epoch from (h.resolved_at - h.created_at)) / 60)
		         FILTER (WHERE h.resolved_at IS NOT NULL AND h.resolved_at >= $1))::int, 0)
		FROM app.healing_sessions AS h
		JOIN app.connectors AS c ON c.id = h.connector_id
		WHERE `+enabledConnectorFilter,
		now.Add(-repairStatsWindow), now.Add(-recentDataWindow)).
		Scan(&a.opened7d, &a.opened24h, &a.resolved7d, &a.escalated7d, &a.mttrMinutes)
	if err != nil {
		return a, fmt.Errorf("webapi: repairs: aggregates: %w", err)
	}
	return a, nil
}

// countRecentSnapshots is the immutable-snapshot tally for the window —
// collection activity on the org's enabled sources.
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
func queryRepairSessions(ctx context.Context, tx pgx.Tx, filter string) ([]repairSessionRow, error) {
	rows, err := tx.Query(ctx, `SELECT * FROM (`+repairSessionSelect+`) AS t `+filter)
	if err != nil {
		return nil, fmt.Errorf("webapi: repairs: sessions: %w", err)
	}
	defer rows.Close()
	out := []repairSessionRow{}
	for rows.Next() {
		var r repairSessionRow
		var enabled bool
		if err := rows.Scan(&r.id, &r.connectorName, &r.status, &r.createdAt,
			&r.resolvedAt, &r.devinURL, &r.githubPRURL, &r.pytestPassed,
			&r.failScore, &r.failChecks, &r.connScore, &r.number, &enabled); err != nil {
			return nil, fmt.Errorf("webapi: repairs: scan: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("webapi: repairs: rows: %w", err)
	}
	return out, nil
}

// loadLiveRepair builds the timeline of the newest open session — the
// same "current" both pages show. nil when nothing is mid-repair.
func loadLiveRepair(ctx context.Context, tx pgx.Tx) (*authapi.RepairTimeline, error) {
	rows, err := queryRepairSessions(ctx, tx, `
		WHERE t.enabled AND t.status IN ('OPEN', 'PR_READY')
		ORDER BY t.created_at DESC, t.id DESC
		LIMIT 1`)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return buildRepairTimeline(rows[0]), nil
}

// listRepairHistory maps the closed sessions — terminal states carry
// resolved_at — newest first for the audit table.
func listRepairHistory(ctx context.Context, tx pgx.Tx) ([]authapi.RepairSession, error) {
	rows, err := queryRepairSessions(ctx, tx, `
		WHERE t.enabled AND t.resolved_at IS NOT NULL
		ORDER BY t.resolved_at DESC, t.id DESC`)
	if err != nil {
		return nil, err
	}
	history := make([]authapi.RepairSession, 0, len(rows))
	for _, r := range rows {
		history = append(history, mapRepairSession(r))
	}
	return history, nil
}

// listRepairQueue reads the repair backlog: connectors mid-session or
// still degraded with none. 'scheduled' never emits — the domain keeps
// no repair schedule (deltas doc); an open session or a HEALING status
// is in_progress, a bare DEGRADED is waiting for the healing loop's slot.
func listRepairQueue(ctx context.Context, tx pgx.Tx) ([]authapi.RepairQueueItem, error) {
	rows, err := tx.Query(ctx, `
		SELECT c.display_name,
		       (c.status = 'HEALING' OR EXISTS (
		         SELECT 1 FROM app.healing_sessions AS h
		         WHERE h.connector_id = c.id AND h.status IN ('OPEN', 'PR_READY'))) AS repairing
		FROM app.connectors AS c
		WHERE `+enabledConnectorFilter+`
		  AND (c.status IN ('DEGRADED', 'HEALING') OR EXISTS (
		        SELECT 1 FROM app.healing_sessions AS h
		        WHERE h.connector_id = c.id AND h.status IN ('OPEN', 'PR_READY')))
		ORDER BY repairing DESC, c.display_name`)
	if err != nil {
		return nil, fmt.Errorf("webapi: repairs: queue: %w", err)
	}
	defer rows.Close()
	queue := []authapi.RepairQueueItem{}
	for rows.Next() {
		var name string
		var repairing bool
		if err := rows.Scan(&name, &repairing); err != nil {
			return nil, fmt.Errorf("webapi: repairs: queue scan: %w", err)
		}
		queue = append(queue, authapi.RepairQueueItem{
			ConnectorName: name,
			State:         queueState(repairing),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("webapi: repairs: queue rows: %w", err)
	}
	return queue, nil
}

// mapConnectorCards folds registry rows into the contract cards.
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

// connectorKind derives the card's source kind from the registry slug —
// the table stores no category column: a `ptax` slug is the Banco Central
// reference feed (fx_reference), an `fx` slug is a carrier daily-rate
// feed (fx), and everything else is a public tariff — v1's only emitted
// rates kind is terminal_storage_bands (connector_output contract).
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
func buildRepairTimeline(r repairSessionRow) *authapi.RepairTimeline {
	return &authapi.RepairTimeline{
		ConnectorName: r.connectorName,
		Events:        repairEvents(r),
	}
}

// repairEvents emits the events the session row actually proves:
// detection and session-open always; tests_passed only when the flag
// landed true; pull_request_merged only on a MERGED close. There is no
// reprocess source — the waiter registry of ADR-005 §6 is unimplemented —
// so `reprocessed` is never emitted rather than faked.
func repairEvents(r repairSessionRow) []authapi.RepairEvent {
	events := []authapi.RepairEvent{
		{At: r.createdAt, Kind: authapi.Anomaly,
			Message: anomalyMessage(r), Tag: "anomalia"},
		{At: r.createdAt, Kind: authapi.SessionOpened,
			Message: fmt.Sprintf("Sessão Devin #%d aberta", r.number),
			Tag:     fmt.Sprintf("sessão #%d", r.number), SessionURL: r.devinURL},
	}
	if r.pytestPassed != nil && *r.pytestPassed {
		events = append(events, authapi.RepairEvent{
			At: eventStamp(r), Kind: authapi.TestsPassed,
			Message: "testes do parser verdes", Tag: "testes",
		})
	}
	if r.status == sessionMerged {
		events = append(events, authapi.RepairEvent{
			At: eventStamp(r), Kind: authapi.PullRequestMerged,
			Message: "PR merged", Tag: prTag(r.githubPRURL),
		})
	}
	return events
}

// eventStamp is the honest bound an unstamped transition carries:
// resolved_at when the session closed, else its own open stamp.
func eventStamp(r repairSessionRow) time.Time {
	if r.resolvedAt != nil {
		return *r.resolvedAt
	}
	return r.createdAt
}

// anomalyMessage composes the detection line: the pinned failing
// snapshot's score first, the connector's live score as the fallback,
// and any failed check names the snapshot's check_results_json recorded.
// A score-less session degrades to the plain "marked degraded" fact.
func anomalyMessage(r repairSessionRow) string {
	score := r.connScore
	if r.failScore.Valid {
		score = r.failScore
	}
	msg := "conector degradado na coleta"
	if score.Valid {
		pct := score.Decimal.Mul(decimal.NewFromInt(100)).Round(0)
		msg = fmt.Sprintf("score %s%% (< 95%%)", pct.String())
	}
	if names := failedChecks(r.failChecks); len(names) > 0 {
		msg += " · falhas: " + strings.Join(names, ", ")
	}
	return msg
}

// snapshotCheck mirrors connectorCheck's persisted json (internal/jobs'
// type is unexported — name + result are all the anomaly needs).
type snapshotCheck struct {
	Name   string `json:"name"`
	Result string `json:"result"`
}

// failedChecks decodes the failing snapshot's check_results_json into
// the names that failed. An undecodable blob yields nothing — the score
// line alone stays honest rather than trusting the payload blindly.
func failedChecks(raw []byte) []string {
	var checks []snapshotCheck
	if err := json.Unmarshal(raw, &checks); err != nil {
		return nil
	}
	names := []string{}
	for _, c := range checks {
		if c.Result == "fail" && c.Name != "" {
			names = append(names, c.Name)
		}
	}
	return names
}

// prURLTail locates the /pull/<n> tail on a github_pr_url.
var prURLTail = regexp.MustCompile(`/pull/(\d+)`)

// prTag renders the merge label: the PR number parsed off the stored
// URL's /pull/<n> tail, else a bare "PR" — the column keeps the URL only.
func prTag(url *string) string {
	if url != nil {
		if m := prURLTail.FindStringSubmatch(*url); m != nil {
			return "PR #" + m[1]
		}
	}
	return "PR"
}

// mapRepairSession folds one terminal session into the history row.
func mapRepairSession(r repairSessionRow) authapi.RepairSession {
	return authapi.RepairSession{
		SessionNumber:   r.number,
		ConnectorName:   r.connectorName,
		Anomaly:         anomalyMessage(r),
		Result:          repairResult(r.status),
		DurationMinutes: int(r.resolvedAt.Sub(r.createdAt).Minutes()),
		FinishedAt:      *r.resolvedAt,
	}
}

// repairResult maps the terminal healing status: MERGED is a resolved
// repair; anything else that still closed (FAILED — or contract drift)
// reports escalated rather than claim a success the row cannot prove.
func repairResult(status string) authapi.RepairSessionResult {
	if status == sessionMerged {
		return authapi.Resolved
	}
	return authapi.Escalated
}

// queueState maps the repair signal: a live session (or the HEALING
// status claiming one) is in_progress; a bare DEGRADED is waiting on the
// healing loop's slot.
func queueState(repairing bool) authapi.RepairQueueItemState {
	if repairing {
		return authapi.InProgress
	}
	return authapi.WaitingSlot
}

// repairStats folds the shared aggregates plus the live queue length.
// The success rate is resolved/(resolved+escalated) over the 7d window —
// zero repairs report 0 rather than a hollow 100.
func repairStats(a repairAggregates, queued int) authapi.RepairStats {
	finished := a.resolved7d + a.escalated7d
	rate := 0
	if finished > 0 {
		rate = int(decimal.NewFromInt(int64(a.resolved7d)).
			Div(decimal.NewFromInt(int64(finished))).
			Mul(decimal.NewFromInt(100)).Round(0).IntPart())
	}
	return authapi.RepairStats{
		Repairs7D:          a.opened7d,
		SuccessRatePercent: rate,
		Escalated7D:        a.escalated7d,
		MttrMinutes:        a.mttrMinutes,
		Queued:             queued,
	}
}
