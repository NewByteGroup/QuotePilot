# Web settings API decisions — connectors + repairs overviews

Implementation: `apps/core-api/internal/webapi/overviews.go` (branch
`feat/web-ops-overviews`). GET `/v1/connectors/overview` and GET
`/v1/repairs/overview` wrap the Layer C connector domain
(`app.connectors`, `app.healing_sessions`, `app.public_snapshots`) — the
same tables `/ops/connectors` and `/ops/healing` read — inside
`InTenantReadTx`, scoped per organization through
`organization_connector_preferences`.

## Owner decisions ratified 2025-12-01

- `Connector.kind`: the slug convention is the v1 truth — no registry
  kind column is added for v1.
- Honest zeros/absence for repair evidence is accepted: the API does not
  invent reprocessed-quote counts or repair schedules. `reprocessed` and
  `scheduled` remain unemitted, and `scheduledAt` remains null, until real
  storage exists.

## Scope decision (the big one)

- **Org-enabled filtering.** Every list and counter joins
  `organization_connector_preferences`: a missing row means enabled (the
  column's own `DEFAULT true`), `enabled = false` hides the connector
  from cards, queue, history, timelines and every stat. This is the
  only honest tenant scoping the schema offers — the Layer C tables are
  platform-global and every org otherwise sees the identical page.
  **Confirm:** is the settings console meant to show "my sources"
  (filtered) or "all shared sources" (unfiltered, matching `/ops`)?
  If unfiltered, drop `enabledConnectorFilter` everywhere.

## Connector card (`Connector`)

| Field | Mock | Served | Delta for Pedro+Marcelo |
|---|---|---|---|
| `id` | fake uuid | `connectors.id` | 1:1 |
| `name` | 'TCP Paranaguá' | `display_name` | 1:1 |
| `kind` | `public_tariff` | slug convention: contains `ptax` → `fx_reference`, contains `fx` → `fx`, else `public_tariff` | **RESOLVED 2025-12-01:** the slug convention is ratified as the v1 truth; no registry kind column is added for v1. The rule matches RFC-003's proposed slugs (`bcb_ptax`, `carrier_fx_daily`, terminal tables). |
| `healthPercent` | 93–100 | `round(confidence_score * 100)`; NULL score → 100 if `HEALTHY`, else 0 | The status floor for scoreless connectors is a display convention — confirm. |
| `latencyMs` | 400–2200 | **0** | Nothing measures or stores scrape latency. Needs a `latency_ms` column (or drop the field from the card). |
| `collectedAt` | today 9:xx | `last_scraped_at`, falling back to `created_at` | Contract requires non-null; a never-scraped connector shows its registration time. Prefer making the field nullable, or require a first scrape before display? |
| `detail` | '6 armadores' | **null** | No source. Candidates: latest snapshot's rate-row count or `parser_version`. Product decision what the label should carry. |
| `repairing` | true/false | `status = 'HEALING'` OR open (`OPEN`/`PR_READY`) healing session exists | Union of both signals — they can drift if a status flips without a session row. Confirm the contract's intent. |

## ConnectorStats

| Field | Mock | Served | Delta |
|---|---|---|---|
| `activeSources` | 18 | count of enabled connector rows | Mock counted sub-sources ("6 armadores" inside one connector); the registry is the only unit we have. |
| `sourceKindsSummary` | 'câmbio, terminais, sobretaxas, PTAX' | distinct kinds present, mapped to the client's own pt-BR labels (`câmbio`, `tarifas públicas`, `câmbio referência`), fixed order | Server-composed copy — Marcelo to ratify wording. |
| `averageHealthPercent` | '98.2' | mean of effective `healthPercent`, `StringFixed(1)`, `"0.0"` when empty | Includes the status-floor fallback for scoreless connectors. |
| `degradedSourceNames` | `['TCP']` | `display_name`s with status `DEGRADED` **or** `HEALING` | Mock uses short names; only `display_name` exists. HEALING counts as degraded — still unhealthy. |
| `repairs7d` | 5 | `healing_sessions.created_at >= now-7d` on enabled connectors | Window anchored at creation; "resolved in 7d" is the alternative — confirm. |
| `repairMeanMinutes` | 12 | mean `resolved_at - created_at` minutes of sessions resolved in 7d | Same value as `RepairStats.mttrMinutes` — one shared aggregate query keeps both pages consistent. |
| `snapshots24h` | 1204 | `public_snapshots.created_at >= now-24h` on enabled connectors | Scoped to enabled set for consistency with the cards. |
| `collectionFailures24h` | 0 | `healing_sessions.created_at >= now-24h` | Proxy: a session opens only when a run degrades its connector. There is **no run log** — a failed scrape that did not open a session is invisible. Needs a `connector_runs` table for the real count. |

## RepairTimeline (`liveRepair` / `current`)

Newest `OPEN`/`PR_READY` session on enabled connectors; `null` when none.

| Event | Mock | Served | Delta |
|---|---|---|---|
| `anomaly` | 'score 93% (< 95%) na tabela landside' | at `created_at`; message = `score X% (< 95%)` from the pinned `failing_snapshot`'s `confidence_score`, else the connector's live score, else "conector degradado na coleta"; appends `· falhas: <names>` for `result='fail'` entries in the snapshot's `check_results_json` | The mock's "which table/locale" detail has no source. `created_at` is the session-open moment; the detection itself has no earlier stamp. |
| `session_opened` | 'Sessão Devin #221 aberta' | at `created_at`; `sessionUrl` = `devin_session_url`; tag `sessão #N` | N is a **derived** global creation ordinal (`row_number` over `created_at`) — `healing_sessions` stores no number. Persist a `session_number` column? |
| `tests_passed` | at 9:47 | emitted when `pytest_passed = true`; stamped `resolved_at` when terminal, else `created_at` | **Schema gap: no per-transition timestamps.** Mid-flight events pin the nearest bound; real ones need e.g. `pr_ready_at`. pytest counts ("12/12") are not stored. |
| `pull_request_merged` | 'PR #84 merged após revisão humana' | emitted only on `status = 'MERGED'`, at `resolved_at` (the honest stamp); tag `PR #N` parsed off `github_pr_url`'s `/pull/<n>` tail, else `PR` | `resolved_at` is accurate here. Message copy is provisional — Marcelo. |
| `reprocessed` | 'Conector restaurado · 3 cotações reprocessadas' | **never emitted** | **RESOLVED 2025-12-01:** honest absence is accepted for v1. The waiter registry (ADR-005 §6) is unimplemented, so no table or counter records reprocessed quotes; emitting the event would fabricate. A future waiter table + reprocess count can reopen the event. |

Message/tag copy mirrors the mock's pt-BR vocabulary as a placeholder —
Marcelo owns the final strings.

## Repair queue (`RepairQueueItem`)

| State | Served | Delta |
|---|---|---|
| `in_progress` | connector has an open session **or** `status = 'HEALING'` | |
| `waiting_slot` | `status = 'DEGRADED'` with no open session | "waiting for the healing loop" |
| `scheduled` | **never emitted** | **RESOLVED 2025-12-01:** honest absence is accepted for v1 — no repair scheduling exists anywhere. |
| `scheduledAt` | always `null` | **RESOLVED 2025-12-01:** null is the honest v1 value until a schedule column/table exists. |

## Session history (`RepairSession`)

| Field | Mock | Served | Delta |
|---|---|---|---|
| `sessionNumber` | 221 | global creation ordinal (`row_number` over `created_at, id`) | Not persisted; ordinals can gap in a filtered view. Confirm a real `session_number` column. |
| `connectorName` | 'TCP Paranaguá' | `display_name` | 1:1 |
| `anomaly` | 'score 93% (< 95%)' | same builder as the timeline's anomaly event | |
| `result` | resolved/escalated | `MERGED` → `resolved`; `FAILED` → `escalated` | Terminal states only (`resolved_at IS NOT NULL`); open sessions live in the queue. |
| `durationMinutes` | 12 | `resolved_at - created_at` in minutes | Open→close span; includes queue wait before the Devin session actually started — if "repair duration" should exclude waiting, the schema needs a started stamp. |
| `finishedAt` | timestamp | `resolved_at` | 1:1 |

## RepairStats

| Field | Mock | Served | Delta |
|---|---|---|---|
| `repairs7d` | 5 | sessions created in 7d (same aggregate as the connector page) | |
| `successRatePercent` | 100 | `MERGED / (MERGED+FAILED)` resolved in 7d, rounded; **0 when none** | Mock's 100 implies "no data → 100". 0 is honest but may read as alarm on a fresh deploy — confirm (or contract could make it nullable). |
| `escalated7d` | 0 | `FAILED` resolved in 7d | |
| `mttrMinutes` | 12 | mean open→resolve minutes of sessions resolved in 7d | Same as `repairMeanMinutes`. |
| `queued` | 3 | live queue length (in_progress + waiting_slot on enabled connectors) | |

## Overlap with `/ops/*` (product decision, not implemented)

`/v1/connectors/overview` and `/v1/repairs/overview` now duplicate the
`/ops/connectors` and `/ops/healing` reads: same tables, same joins,
different shapes and audience (org members vs platform admins; the web
surface is org-preference-scoped and aggregates stats/timelines the ops
surface doesn't compute). Options for later consolidation:

- Keep both: `/ops` = platform truth (unfiltered, full session columns),
  `/v1` = the product console's "my sources" view.
- Point the web pages at `/ops/*` plus a small tenant-scoped stats
  endpoint — but `/ops` is gated on `is_platform_admin`, so this needs
  the admin boundary re-thought first.

Pedro+Marcelo to decide whether the pages consolidate; the code paths
stay deliberately separate (the `ops` package's sqlc queries are not
shared with `webapi` — the two surfaces evolve on different contracts).

## Out-of-scope needs flagged

- `packages/contracts`: `Connector.latencyMs`, `Connector.collectedAt`
  (nullability), `RepairSession.sessionNumber`, `tests_passed` evidence
  columns, and a connector-run log (`collectionFailures24h`) still want
  schema/contract follow-ups. The ratified `Connector.kind` slug
  convention and the accepted v1 absence of `reprocessed`/`scheduled`
  evidence are not open contract gaps.
