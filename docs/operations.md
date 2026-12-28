# Operations

## Deploying on a single host

The Compose file is the reference deployment. For anything beyond a demo:

1. Put a TLS-terminating proxy or load balancer in front of the `web` service.
2. Set `APP_ENV=production`, `DEMO_MODE=false` and `COOKIE_SECURE=true`, and leave `DEV_TARGET_ALLOWLIST` empty. Remove the `target` and `seed` services.
3. Generate `SECRETS_KEY` with `openssl rand -base64 32` and set a long random `METRICS_TOKEN`. Keep both in your secret store, not in `.env` on disk.
4. Set `PUBLIC_URL` and `ALLOWED_ORIGINS` to the public HTTPS origin.
5. Use a managed or backed-up Postgres. Redis needs no backups (see below) but should have `appendonly yes` so a restart does not drop the stream.
6. Create users directly in the database or by adapting `sentinelctl seed`. There is no sign-up flow.
7. The API and worker apply pending migrations on startup under a Postgres advisory lock, so replicas starting together do not race. Set `AUTO_MIGRATE=false` on the API to run `sentinelctl migrate` as a separate release step instead.

The API and worker refuse to start in production mode when an unsafe setting is present, and the error names the setting.

### Running in a cloud

This repository does not deploy to a cloud and nothing here has been deployed to one. A straightforward AWS layout would be:

- the API and worker images on ECS Fargate, two services from the same image with different entrypoints
- the web image on the same cluster behind an Application Load Balancer with an ACM certificate
- RDS for PostgreSQL with automated backups, ElastiCache for Redis
- secrets in Secrets Manager, injected as environment variables
- one worker service per real region if region labels should mean different vantage points

## Health and readiness

| Endpoint | Process | Meaning |
|---|---|---|
| `GET /healthz` | API | Process is serving |
| `GET /readyz` | API | Postgres and Redis respond; used by the Compose health check |
| `GET /healthz` on `INTERNAL_ADDR` | API, worker | Postgres responds (the worker also checks Redis) |
| `GET /metrics` on `INTERNAL_ADDR` | API, worker | Prometheus text format, bearer `METRICS_TOKEN` |

Keep `INTERNAL_ADDR` off the public network. The images include `sentinelctl probe <url>` for health checks because they have no shell or curl.

## Metrics worth alerting on

| Metric | Watch for |
|---|---|
| `sentinel_scheduler_lag_seconds` | Growing lag: the scheduler is behind or Postgres is slow |
| `sentinel_scheduler_backpressure_total` | Increases: workers cannot keep up and new runs are being held back |
| `sentinel_leases_expired_total` | Increases: workers are crashing or checks exceed their lease |
| `sentinel_runs_failed_total` | Runs gave up after their attempt limit |
| `sentinel_result_commit_errors_total` | The result transaction is failing |
| `sentinel_notifications_failed_total` | Delivery failures by adapter |
| `sentinel_duplicate_deliveries_total` | Informational: duplicates are expected after restarts and are dropped |

Logs are JSON on stdout. Every API log line carries the `request_id`, which is also returned in the `X-Request-ID` response header and shown in UI error messages, so a user report can be matched to a log line.

## Shutdown and restarts

On SIGTERM the API stops accepting requests, closes SSE streams and drains in-flight requests. The worker stops reading from the streams and waits for in-flight checks. Checks still running when the grace period ends keep their leases, which expire and are retried by another worker. Unacknowledged stream messages are reclaimed. Restarting any process never double counts a check.

## Backup and restore

Postgres holds everything that matters. Redis holds only dispatch state that the reconciler rebuilds from Postgres, live-event fan-out and rate-limit counters.

```sh
# Backup (custom format, compressed)
pg_dump --format=custom --no-owner --file=sentinel-$(date -u +%Y%m%dT%H%MZ).dump "$DATABASE_URL"

# Restore into an empty database, then point DATABASE_URL at it
createdb sentinel_restored
pg_restore --no-owner --dbname=sentinel_restored sentinel-20261228T0300Z.dump
```

`SECRETS_KEY` must be backed up separately. Without it, monitor auth headers and notification addresses in a restored database cannot be decrypted; everything else still works and those fields can be re-entered. There is no built-in key rotation.

After a restore, queued runs from the time of the backup are reconciled: runs that are too old are abandoned and monitors continue from their next slot.

## Runbook

**Dashboards say data is stale.** Settings → System shows the last worker heartbeat. If no worker reported in the last 30 seconds, check that a worker is running for each region in `REGIONS` and that it can reach Postgres and Redis. Its `/healthz` on `INTERNAL_ADDR` says which dependency fails.

**Runs are queuing up.** "Runs queued" in Settings → System is the real backlog. Add workers or raise `WORKER_CONCURRENCY`. If the oldest queued run is older than two intervals, the reconciler abandons it rather than running a stale check, and `sentinel_runs_abandoned_total` rises.

**An incident did not open.** Open the monitor's Checks tab. Incidents open only after `failure_threshold` consecutive failures in a region; degraded checks and manual checks never open one. A paused monitor is not checked at all.

**Notifications are not arriving.** Check the outbox on the Alert rules page. A notification marked sent through the local outbox means live delivery is off: set `NOTIFY_LIVE_DELIVERY=true` and switch the channel's delivery mode to live. "Suppressed" shows the cooldown or dedupe reason. "Dead" shows the last error after the final attempt.

**A check is refused as a blocked address.** The target resolves to a private, loopback, link-local or metadata address. This is intended. For local development only, add the exact `host:port` to `DEV_TARGET_ALLOWLIST`.

**Reset the demo.** `sentinelctl reset --yes` drops all data, migrates and reseeds. It refuses to run in production mode.
