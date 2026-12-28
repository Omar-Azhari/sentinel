// Package app holds process bootstrap shared by the binaries: dependency
// connections with bounded retry, signal handling and the internal server.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"sentinel/internal/platform/db"
	"sentinel/internal/platform/metrics"
	"sentinel/internal/platform/redisx"
)

// SignalContext is cancelled on SIGINT or SIGTERM.
func SignalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// retry calls fn until it succeeds, ctx ends or the deadline passes, with
// exponential backoff capped at 5s. Containers start in any order.
func retry[T any](ctx context.Context, log *slog.Logger, what string, within time.Duration, fn func(context.Context) (T, error)) (T, error) {
	deadline := time.Now().Add(within)
	backoff := 250 * time.Millisecond
	for {
		v, err := fn(ctx)
		if err == nil {
			return v, nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			var zero T
			return zero, fmt.Errorf("%s: %w", what, err)
		}
		log.Warn("dependency not ready; retrying", "dependency", what, "err", err, "backoff", backoff.String())
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			var zero T
			return zero, ctx.Err()
		}
		backoff = min(backoff*2, 5*time.Second)
	}
}

func OpenPostgres(ctx context.Context, log *slog.Logger, url string) (*pgxpool.Pool, error) {
	return retry(ctx, log, "postgres", 60*time.Second, func(ctx context.Context) (*pgxpool.Pool, error) { return db.Open(ctx, url) })
}

func OpenRedis(ctx context.Context, log *slog.Logger, url string) (*redis.Client, error) {
	return retry(ctx, log, "redis", 60*time.Second, func(ctx context.Context) (*redis.Client, error) { return redisx.Open(ctx, url) })
}

// InternalServer serves /metrics (bearer token when configured) and /healthz
// on a separate listener that should not be exposed publicly.
func InternalServer(addr, token string, reg *metrics.Registry, ready func(context.Context) error) *http.Server {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", reg.Handler(token))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if ready != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			if err := ready(ctx); err != nil {
				http.Error(w, "not ready: "+err.Error(), http.StatusServiceUnavailable)
				return
			}
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	return &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
}

// Serve runs srv until ctx is cancelled, then shuts it down gracefully.
func Serve(ctx context.Context, log *slog.Logger, srv *http.Server, grace time.Duration) error {
	errCh := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	return srv.Shutdown(sctx)
}
