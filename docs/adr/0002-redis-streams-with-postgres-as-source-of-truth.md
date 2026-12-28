# 2. Dispatch checks through Redis streams, keep Postgres as the source of truth

Status: accepted

## Context

Checks must run on schedule across several workers with these guarantees:

- a scheduled slot runs once, even with several schedulers running
- a worker crash or restart does not lose a check or record it twice
- a duplicate delivery never double counts a result or opens a second incident
- an outage of the scheduler does not cause a burst of catch-up checks
- the UI can show queue depth and stuck work

Two designs were considered.

**A. Relational queue only.** Workers poll `scheduled_runs` with `SELECT ... FOR UPDATE SKIP LOCKED`. One system, fully transactional, and simple to reason about. The cost is constant polling load on the primary database from every worker, and either latency (long poll intervals) or more load (short ones). Region routing becomes a `WHERE region = $1` on a hot table.

**B. Redis queue only.** Schedulers push jobs to Redis lists or streams and workers pop them. Low latency and cheap fan-out, but Redis would hold the only copy of pending work, so a Redis restart without persistence loses it. Exactly-once effects would have to be built on top of a store that is not where results are written.

## Decision

Combine them, with clear ownership:

- **Postgres owns state.** The scheduler inserts a `scheduled_runs` row per slot with a unique key before anything reaches Redis. A worker must claim the row (setting a fresh claim token and a lease) before running the check, and the result transaction is fenced on that token. The result's primary key is the run ID.
- **Redis owns dispatch.** The scheduler adds the run ID to a stream per region. Workers in a consumer group read from the streams for the regions they serve, so routing and wake-up are push-based and cheap.
- **A reconciler closes the gap.** Queued runs that never reached Redis are re-enqueued, expired leases are returned to the queue, runs that ran out of attempts are failed, and runs that were never started within two intervals are abandoned. Pending stream messages from dead consumers are reclaimed with `XAUTOCLAIM`.

## Consequences

- Losing Redis delays checks but cannot lose or duplicate them. Tests cover concurrent schedulers, duplicate deliveries, a crashed worker recovered by another, and a restarted worker replaying its own pending messages.
- There are two places to look when debugging. Settings → System shows both sides: stream entries and unacknowledged messages from Redis, and run states and worker heartbeats from Postgres.
- Postgres still takes one write per check for the run row and one for the result. At the scale this project targets (hundreds of monitors at 30-second intervals) that load is small. A much larger deployment would partition `check_results` by time.
- Redis is also used for live-event pub/sub and rate-limit counters, so it is a required dependency. `cmd/devredis` provides an in-memory server for development without Docker.
