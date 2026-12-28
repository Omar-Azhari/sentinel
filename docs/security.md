# Security

This document describes what Sentinel protects, how, and where the protection stops. It has not been through an external audit or penetration test.

## Assets and actors

| Asset | Why it matters |
|---|---|
| Monitor auth headers, notification addresses and webhook URLs | Credentials for other systems |
| Internal network reachable from the worker | Monitoring makes the server send requests to user-supplied URLs |
| Incident notes and check details | Internal information that must not reach the public status page |
| Workspace data | Several teams share one deployment |
| Sessions | Grant the role of the user who signed in |

Actors considered: an anonymous internet user (sign-in page and public status pages), a signed-in viewer or engineer trying to exceed their role or reach another workspace, and a user who controls a monitored hostname or the DNS behind it.

## Server-side request forgery

Checks are the largest risk. [netguard](../backend/internal/netguard/netguard.go) applies the policy at three points:

1. **When a monitor is saved and on every redirect:** only `http` and `https`; no credentials in the URL; no `localhost`, `.local`, `.internal`, `.home.arpa` or cloud metadata hostnames; no IP literals in blocked ranges, including octal, hex and integer forms and IPv4-mapped IPv6.
2. **At save time, after resolving the name:** a hostname that currently resolves to a blocked address is rejected with a clear message.
3. **On every TCP connection:** the dialer's `Control` hook checks the actual IP being dialled. This is the authoritative check. A name re-pointed at a private address after validation (DNS rebinding) or a redirect to an internal host is refused at connect time. UDP is refused outright.

Blocked ranges include loopback, RFC 1918 private space, carrier-grade NAT (`100.64.0.0/10`), link-local and the metadata address `169.254.169.254`, IPv6 unique-local (which covers `fd00:ec2::254`), multicast, documentation and benchmarking ranges, and the unspecified addresses.

Each check also has bounds: a timeout of at most 60 seconds and shorter than the monitor's interval, at most 5 redirects, at most 256 KiB of the response body read, a fresh connection per check, and no proxy from the environment.

The only way to reach a private address is `DEV_TARGET_ALLOWLIST`, an exact `host:port` list used for the demo target. Production mode refuses to start when it is set.

**Gap:** the policy does not control DNS resolution itself. A user can still make the worker's resolver look up names they control, which can be used to confirm that checks run. It cannot be used to reach internal services.

## Authentication and sessions

- Passwords are hashed with argon2id (19 MiB memory, 2 iterations), following the OWASP minimum. Hash parameters are parsed defensively, so a corrupted or hostile hash cannot request huge memory.
- Sessions are random 256-bit tokens. Only their SHA-256 hash is stored. Cookies are `HttpOnly`, `SameSite=Lax`, `Secure` in production, and expire after 12 hours.
- Unsafe methods need the session's CSRF token in `X-CSRF-Token`. Requests with an `Origin` header must come from `ALLOWED_ORIGINS`.
- Sign-in is rate limited to 10 attempts a minute per IP and 5 a minute per email address. The response does not reveal whether the account exists.

## Authorisation and tenant isolation

- Roles are owner, engineer and viewer, checked per workspace in API middleware. The last owner of a workspace cannot be demoted.
- Every store method that reads workspace data takes the workspace ID and filters by it in SQL. Requests for another workspace's resources return 404, not 403, so IDs cannot be probed.
- Integration tests cover role permissions per endpoint group and cross-workspace access.

## Public status pages

The public endpoint builds its response from published rows only and uses a separate response type, so internal fields cannot be serialised by accident. A test asserts that monitor names, URLs, error details, private notes and internal incident IDs are absent. Public text that contains a monitored endpoint's hostname is rejected on save.

## Secrets

- Monitor auth headers and notification channel addresses are encrypted with AES-256-GCM using `SECRETS_KEY`, with the row ID as associated data so ciphertext cannot be moved between rows. The API never returns them; the UI shows a hint such as `o•••@corella.example`.
- Log attributes whose key contains `password`, `secret`, `token`, `authorization` or `cookie` are redacted by the logger.
- The repository contains no real secrets. `.env.example` holds local placeholders, and the development `SECRETS_KEY` is rejected in production.

## Abuse limits

| Limit | Value |
|---|---|
| Request body | 64 KiB |
| Request headers | 64 KiB |
| State-changing requests | 120 a minute per user |
| Run now | once every 10 seconds per monitor |
| Target validation | 30 a minute per user |
| Public status page | 120 a minute per IP |
| Channel test message | 3 a minute per channel |
| Monitors per workspace | `MAX_MONITORS_PER_WORKSPACE` (100 by default) |
| Minimum check interval | 30 seconds in production |

Limits use fixed windows in Redis, shared by all API replicas. If Redis is unavailable they fall back to a per-process window.

## Browser hardening

The nginx config in [web/nginx.conf](../web/nginx.conf) sends a strict Content Security Policy (no inline or third-party scripts), `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, a referrer policy and a permissions policy. Fonts are self-hosted.

## Known gaps

- No multi-factor authentication, password reset or account lockout beyond rate limiting.
- No audit of reads, only of changes.
- Rate limits are fixed windows, so a client can send up to twice the limit across a window boundary.
- `TRUST_PROXY_HEADERS=true` trusts the first `X-Forwarded-For` value. Only enable it behind a proxy that overwrites the header, as the bundled nginx config does.
- Dependencies are scanned in CI with `govulncheck` and `npm audit`; container images are not scanned.
