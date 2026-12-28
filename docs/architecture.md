# Architecture

## Processes

| Process | Binary | Responsibility |
|---|---|---|
| API | `backend/cmd/api` | JSON API, sessions, SSE stream, public status endpoint |
| Worker | `backend/cmd/worker` | Scheduler, check runner, notifier and retention loops. Each loop can be switched off with an environment variable, so the same binary can run as a dedicated scheduler or a dedicated check runner |
| Web | `web/` | React app, served by nginx in production, which also proxies `/api` |
| Demo target | `backend/cmd/target` | A small HTTP service whose endpoints can be switched between healthy, slow, failing, timeout and flapping. Only reachable from checks through an explicit allowlist that production mode refuses |
| CLI | `backend/cmd/sentinelctl` | Migrate, seed, reset, drive the demo target, container health probe |

There is no separate service per feature. The API and the worker share the domain, store and service packages and talk to each other only through Postgres and Redis.

## From check to incident

```mermaid
sequenceDiagram
    autonumber
    participant S as Scheduler
    participant PG as PostgreSQL
    participant R as Redis stream (per region)
    participant W as Check runner
    participant T as Target
    participant N as Notifier
    participant A as API (SSE)
    participant UI as Browser

    S->>PG: claim due monitors (FOR UPDATE SKIP LOCKED)
    S->>PG: insert scheduled_runs (unique slot key)
    S->>R: XADD run id
    R->>W: XREADGROUP
    W->>PG: claim run: queued to running, new claim token, lease
    W->>T: HTTP check through the SSRF-guarded dialer
    T-->>W: response and timings
    W->>PG: one transaction: fence on claim token, insert result,<br/>apply region state machine, open or resolve incident,<br/>write outbox rows and workspace events
    W->>R: XACK, publish workspace event
    R-->>A: pub/sub event
    A-->>UI: SSE (id = workspace event id)
    N->>PG: lock due outbox rows (SKIP LOCKED)
    N->>N: deliver: local outbox, or SMTP/webhook/Slack when enabled
    N->>PG: mark sent, or schedule a retry with backoff
```

The transaction in step 8 is the core of the system ([engine.go](../backend/internal/engine/engine.go)). It takes locks in a fixed order (`monitor_state`, `monitor_region_state`, `incidents`, `workspaces`) so concurrent results for the same monitor serialise instead of deadlocking. Because the result's primary key is the run ID and the write is fenced on the claim token, a duplicate stream delivery or a worker whose lease expired cannot insert a second result. A partial unique index on `incidents (monitor_id) WHERE status <> 'resolved'` is the last line of defence against a second open incident.

## Scheduling details

- Each monitor has a `next_run_at`. The scheduler loop locks due monitors with `SKIP LOCKED`, so several schedulers can run at once; a test runs concurrent ticks and checks that each slot is scheduled once.
- A run's slot key is `(monitor, region, trigger, scheduled_at)`. A second partial unique index allows only one active run per monitor and region.
- After downtime, a monitor runs once and moves to its next aligned slot. Missed slots are not back-filled.
- When the stream backlog for a region passes `MAX_QUEUE_BACKLOG`, the scheduler stops adding runs for that region instead of piling up work that will be stale when it runs.
- The reconciler (in the scheduler loop) re-enqueues queued runs that never reached Redis and marks runs failed after `max_attempts`. It also abandons runs that did not start within two intervals and returns runs with expired leases to the queue.
- Workers reclaim messages left pending by a crashed consumer with `XAUTOCLAIM`, and a restarted worker with a stable `WORKER_ID` replays its own pending messages first.

## Incident rules

- State is tracked per region. A region becomes `down` after `failure_threshold` consecutive failed checks (default 3) and `up` again after `recovery_threshold` consecutive passes (default 2). A degraded (slow) check never opens an incident.
- The monitor's state is the worst region state. An incident opens when the monitor becomes `down`, records the earliest failure across every failing region, and resolves automatically once every region has recovered.
- Manual checks ("run now") are recorded and shown but never move state, so a person cannot resolve an incident by clicking until a check passes.
- A manual resolve resets the region counters to unknown. If the endpoint is still failing, a new incident opens after another `failure_threshold` consecutive failures, so a manual resolve neither reopens instantly nor hides an ongoing outage. The rule is covered by `TestManualResolveDuringOngoingFailure` and `TestManualResolveRuleRequiresFreshFailures`.

## Live updates

Workspace events are written to Postgres inside the transactions that cause them, then published on Redis pub/sub. The SSE endpoint sends each event with its database ID. On reconnect the browser sends `Last-Event-ID` and the API replays anything newer from Postgres, so a dropped connection does not lose events. If the stream cannot connect, the client polls every 15 seconds, retries the stream every minute, and the header shows the polling state with a Reconnect button.

## Data model

```mermaid
erDiagram
    workspaces ||--o{ memberships : has
    users ||--o{ memberships : has
    users ||--o{ sessions : has
    workspaces ||--o{ services : groups
    services ||--o{ monitors : contains
    monitors ||--o| monitor_secrets : "encrypted headers"
    monitors ||--o{ scheduled_runs : schedules
    scheduled_runs ||--o| check_results : produces
    monitors ||--o{ monitor_region_state : "per region"
    monitors ||--|| monitor_state : aggregate
    monitors ||--o{ check_rollups_hourly : "rolled up"
    monitors ||--o{ incidents : opens
    incidents ||--o{ incident_events : timeline
    workspaces ||--o{ notification_channels : has
    notification_channels ||--o{ alert_rules : "targeted by"
    incidents ||--o{ notification_attempts : outbox
    workspaces ||--o{ status_pages : publishes
    status_pages ||--o{ public_components : shows
    status_pages ||--o{ status_incidents : has
    status_incidents ||--o{ status_updates : has
    workspaces ||--o{ workspace_events : "activity feed"
    workspaces ||--o{ audit_log : records
```

All tables live in one migration, [0001_init.sql](../backend/internal/platform/db/migrations/0001_init.sql). Timestamps are `timestamptz` and every connection sets its session time zone to UTC. The frontend converts to the workspace's display time zone.

Raw `check_results` are kept for `RAW_RETENTION_DAYS` (14 by default). The retention loop first rolls them into hourly rows with a latency histogram, so 30-day error budgets and long windows keep working after raw rows are deleted.

## Where to look in the code

| Topic | Path |
|---|---|
| HTTP routes and middleware | `backend/internal/api/routes.go`, `server.go` |
| Commands with business rules | `backend/internal/service/` |
| Queries and read models | `backend/internal/store/` |
| Pure state machine and statistics | `backend/internal/domain/` |
| Result transaction | `backend/internal/engine/engine.go` |
| Scheduler and reconciler | `backend/internal/scheduler/scheduler.go` |
| Check runner and claims | `backend/internal/worker/worker.go`, `backend/internal/checker/` |
| Outbound request policy | `backend/internal/netguard/netguard.go` |
| Notification outbox and adapters | `backend/internal/notify/` |
| Incident summary rules | `backend/internal/summary/summary.go` |
| Frontend API client and live updates | `web/src/api/`, `web/src/lib/live.tsx` |
| Pages | `web/src/pages/` |
