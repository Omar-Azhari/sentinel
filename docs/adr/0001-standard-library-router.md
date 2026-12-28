# 1. Use the standard library HTTP router

Status: accepted

## Context

The API has around 60 routes with path parameters (`/api/w/{ws}/monitors/{id}`) and method-specific handlers, plus a few middleware layers: request IDs, logging, panic recovery, sessions, CSRF, workspace membership and rate limits. The usual Go choices are chi, gorilla/mux, echo or gin.

Since Go 1.22, `net/http.ServeMux` matches methods and path wildcards (`GET /api/w/{ws}/monitors/{id}`) and exposes values through `r.PathValue`.

## Decision

Use `http.ServeMux` with plain `func(http.Handler) http.Handler` middleware. Routes are registered in one file, [routes.go](../../backend/internal/api/routes.go), so the full API surface can be read in one place and checked against `api/openapi.yaml`.

## Consequences

- No router dependency to track or upgrade, and handlers are ordinary `http.HandlerFunc`s that work with any tooling.
- Route groups are written by hand: each route states which role it needs, which is more verbose than a chi `Group` but easy to grep.
- ServeMux has no route-level middleware chaining. Authentication and workspace resolution are wrapped explicitly per route, which also makes it obvious that the public endpoints have none.
- A conflicting pattern panics at startup rather than silently shadowing another route, which a test run catches immediately.
