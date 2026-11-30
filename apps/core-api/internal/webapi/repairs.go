package webapi

// repairs.go — GET /v1/repairs/overview: the settings console's repair
// timeline, queue and history over app.healing_sessions — the same Layer
// C domain the /ops healing read queries, org-scoped through
// organization_connector_preferences inside InTenantReadTx.
// Field derivations the domain cannot express 1:1 are documented in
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
	"github.com/shopspring/decimal"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
)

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
