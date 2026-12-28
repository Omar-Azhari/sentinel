# Sentinel

[![ci](https://github.com/Omar-Azhari/sentinel/actions/workflows/ci.yml/badge.svg)](https://github.com/Omar-Azhari/sentinel/actions/workflows/ci.yml)

Sentinel is a self-hosted uptime monitor and incident tracker for a small engineering team. It checks HTTP(S) endpoints from several regions and opens one incident when failures are confirmed. It notifies on-call through alert rules, and it keeps customers informed through a public status page that the team drafts and publishes deliberately.

The repository contains a Go API, a Go worker (scheduler, check runner, notifier, retention), a React frontend, a controllable demo target, and the Docker Compose and CI setup that runs it all.

![Overview](docs/screenshots/overview.png)

## What it does

- **Monitors.** HTTP(S) checks with method, expected status, timeout, degraded threshold and redirect policy. Every check records DNS, connect, TLS and server timings. Monitors can be paused, run on demand and edited with server-side validation.
- **Scheduling that survives restarts.** The scheduler claims due monitors in Postgres with `FOR UPDATE SKIP LOCKED` and gives every run a unique slot key. It hands run IDs to Redis streams, one per region. Workers fence each run with a claim token, so a duplicate delivery or a worker that lost its lease cannot record a second result. Missed slots are skipped rather than back-filled, so a restart does not cause a burst of checks.
- **Incidents.** A per-region state machine with consecutive failure and recovery thresholds. A partial unique index allows at most one open incident per monitor. Engineers can acknowledge, assign, change severity, add private notes and resolve by hand. Incidents also resolve themselves after the recovery threshold passes in every region.
- **Alerting.** Rules choose which incident events notify which channel (email, webhook, Slack). Notifications are written to an outbox in the same transaction as the incident event, deduplicated per rule, incident and event, and rate limited by a per-rule cooldown. Delivery retries with exponential backoff. By default nothing leaves the machine: messages stay in a local outbox you can inspect in the UI. Live delivery is opt-in per channel and globally.
- **Public status pages.** Customer-facing component names, incident updates and a draft/preview/publish workflow. The public API returns only what was published: monitor names, URLs, error bodies and private notes never appear. Public text that mentions a monitored hostname is rejected.
- **Live dashboard.** Server-Sent Events with replay from Postgres after a reconnect, and a polling fallback that the header labels as such. Overview shows availability, p50/p95/p99 latency, a latency timeline with incident bands, a service health matrix with 30-day error budgets, and an activity feed.
- **Incident summary.** A rule-based summary that cites the checks and events behind each statement and phrases its findings as hypotheses, never as a root cause.
- **Workspaces and roles.** Owner, engineer and viewer, enforced in the API per workspace. Every query that reads workspace data filters by workspace ID in SQL.

| Incident | Public status page |
|---|---|
| ![Incident detail](docs/screenshots/incident.png) | ![Public status page](docs/screenshots/status-page.png) |

| Monitors | Mobile |
|---|---|
| ![Monitors](docs/screenshots/monitors.png) | <img src="docs/screenshots/mobile.png" alt="Overview on a phone" width="260"> |

## Architecture

```mermaid
flowchart LR
  browser[Browser] -->|JSON, SSE| web[web: nginx + React]
  web -->|/api| api[api: Go]
  api --> pg[(PostgreSQL)]
  api <--> redis[(Redis)]
  scheduler[worker: scheduler] --> pg
  scheduler -->|run IDs per region| redis
  redis --> runner[worker: check runner]
  runner -->|HTTP checks| targets[Monitored endpoints]
  runner -->|result, state, incident, outbox: one transaction| pg
  notifier[worker: notifier] --> pg
  notifier -->|opt-in| channels[Email, webhook, Slack]
```

PostgreSQL is the source of truth for runs, results, state, incidents and notifications. Redis carries dispatch, live-event fan-out and rate-limit counters. If Redis loses data, work is delayed, not lost or duplicated: a reconciler re-enqueues queued runs and expired leases make runs claimable again.

More detail, including the check-to-incident sequence diagram and the data model, is in [docs/architecture.md](docs/architecture.md).

## Stack

| Area | Choice |
|---|---|
| API and worker | Go 1.27, standard library `net/http` router, pgx v5, go-redis v9, argon2id |
| Storage | PostgreSQL 18 (embedded SQL migrations), Redis 7 streams and pub/sub |
| Frontend | React 19, TypeScript, Vite, React Router, TanStack Query, hand-built SVG charts, IBM Plex |
| API contract | OpenAPI 3.1 in [api/openapi.yaml](api/openapi.yaml); frontend types are generated from it |
| Tests | Go integration tests against a real Postgres, Vitest, Playwright |
| Delivery | Multi-stage Dockerfiles (distroless Go images, nginx for the web app), Docker Compose, GitHub Actions |

## Running it

### With Docker Compose

```sh
cp .env.example .env    # optional: every value has a local default
docker compose up --build
```

Open <http://localhost:8080>. CI runs the Playwright suite against this same stack. It runs in demo mode with a seeded workspace of synthetic services, and the sign-in page lists the demo accounts. All of them use the password `sentinel-demo` unless you set `SEED_PASSWORD`.

| Account | Role | Workspace |
|---|---|---|
| mei@corella.example | Owner | Corella Commerce |
| liam@corella.example | Engineer | Corella Commerce |
| priya@corella.example | Viewer | Corella Commerce |
| noah@bilby.example | Owner | Bilby Analytics (used to show tenant isolation) |

### Native development

Requirements: Go 1.27, Node 24, PostgreSQL 18. Redis 7 is optional for development: `cmd/devredis` runs an in-memory Redis-compatible server.

```sh
cp .env.example .env                 # then point DATABASE_URL at your Postgres
set -a; . ./.env; set +a

cd backend
go run ./cmd/devredis &              # skip if you run a real Redis on 6379
go run ./cmd/sentinelctl migrate
go run ./cmd/sentinelctl seed
go run ./cmd/target &                # demo target on 127.0.0.1:8090
go run ./cmd/api &                   # API on 127.0.0.1:8180
INTERNAL_ADDR=127.0.0.1:9091 go run ./cmd/worker &

cd ../web
npm ci
npm run dev                          # http://localhost:5173, proxies /api to the Go API
```

`sentinelctl` also has `reset --yes` (drop, migrate and reseed; refused in production), `target <service> <mode>` to break the demo services from the command line, and `probe <url>` for container health checks.

## Demo walkthrough

1. Sign in as Mei (owner). The overview shows every Corella service healthy.
2. Open **Settings → Demo controls** and set `checkout-api` to `failing`.
3. After three consecutive failed checks per region, one incident opens per affected monitor. The outbox in **Alert rules** shows exactly one "opened" notification per channel.
4. Open the incident, acknowledge it and add a private note.
5. Choose **Public update**, draft an "Identified" update and publish it after the confirmation step.
6. Set `checkout-api` back to `healthy`. After two passing checks in every region the incident resolves itself, and the timeline says why.
7. Open `/status/corella` in a private window. The published update is there; the private note, monitor names and URLs are not.
8. **Settings → Demo controls → Send duplicate jobs** puts extra copies of a run on the queue. **Settings → System** then shows them under "Duplicates dropped", next to queue depth, worker heartbeats and live stream clients.

## Tests

```sh
# Backend: unit tests always run; integration tests need a Postgres they can create databases in
cd backend
TEST_DATABASE_URL=postgres://user:pass@127.0.0.1:5432/postgres?sslmode=disable go test ./...

# Frontend
cd web
npm run lint && npm run typecheck && npm test && npm run build

# End to end, against a running stack (Compose on :8080 or the dev server on :5173)
E2E_BASE_URL=http://localhost:8080 npx playwright test
```

What the suites cover:

- **SSRF policy:** schemes, embedded credentials, private, loopback, link-local, CGNAT and metadata addresses, IPv4-mapped IPv6 and odd numeric forms, redirects into private space, and names that resolve to private addresses at dial time.
- **Scheduling and workers:** concurrent schedulers claim each slot once, leases expire and are reclaimed, retries stop at the attempt limit, duplicate deliveries do not double count, and a restarted worker picks up its own pending messages.
- **Incident engine:** thresholds per region, worst-of aggregation, exactly one incident under duplicate and concurrent results, automatic recovery, and the manual-resolve rule.
- **API:** role checks, CSRF and Origin checks, validation errors, cross-workspace access returning 404, and public status payload filtering.
- **Statistics:** percentile maths matching Postgres `percentile_cont`, time windows on a daylight-saving transition day, empty buckets reported as no data rather than downtime, and paused monitors not being checked.
- **Notifications and config:** outbox by default, live delivery only when both switches are on, backoff and dead-lettering, and production mode refusing unsafe settings.
- **Playwright:** the full incident workflow above, viewer permission denial in UI and API, and the public page without a session.

## Configuration

Everything is configured through environment variables, documented in [.env.example](.env.example). With `APP_ENV=production` the API and worker refuse to start if any of these hold:

- demo mode is on
- the demo target allowlist is set
- cookies are not marked secure
- `SECRETS_KEY` is the development key
- `METRICS_TOKEN` is empty
- the minimum check interval is below 30 seconds

## Documentation

- [Architecture](docs/architecture.md): processes, the check-to-incident transaction, data model
- [Security](docs/security.md): threat model, SSRF policy, auth, known gaps
- [Operations](docs/operations.md): deployment, health checks, metrics, backup and restore, runbook
- [Design](docs/design.md): visual concept, tokens and layout rules
- Decision records: [standard library router](docs/adr/0001-standard-library-router.md), [Redis streams with Postgres as source of truth](docs/adr/0002-redis-streams-with-postgres-as-source-of-truth.md)

## Limitations

- Regions are labels. Every check runs from wherever the worker runs; running a worker per real region is a deployment choice that the code supports but this repository does not provision.
- Email delivery is plain SMTP without authentication, intended for a local relay. Slack and webhook delivery have not been tested against the real services.
- There is no user invitation or password reset flow. Accounts come from the seed or the database.
- The SSRF policy checks the dialled address on every connection, which covers DNS rebinding for checks. It does not apply to DNS resolution itself, so a monitored hostname can still be used to make the resolver issue lookups.
- There are no Kubernetes manifests and no infrastructure-as-code; [docs/operations.md](docs/operations.md) describes a single-host deployment and what a cloud setup would need.

## License

MIT. See [LICENSE](LICENSE).
