// Package logx configures structured JSON logging and carries request-scoped
// attributes (request ID, workspace, user) through context.
package logx

import (
	"context"
	"log/slog"
	"os"
	"strings"
)

type ctxKey struct{}

// New returns a JSON logger tagged with the process name.
func New(process, level string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(level) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	h := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lvl, ReplaceAttr: redact})
	return slog.New(h).With("process", process)
}

// redact removes values for keys that look like secrets, defensively.
func redact(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.TimeKey && a.Value.Kind() == slog.KindTime {
		return slog.Time(a.Key, a.Value.Time().UTC())
	}
	k := strings.ToLower(a.Key)
	for _, s := range []string{"password", "secret", "token", "authorization", "cookie"} {
		if strings.Contains(k, s) && !strings.HasSuffix(k, "_id") {
			return slog.String(a.Key, "[redacted]")
		}
	}
	return a
}

// WithAttrs stores attributes on the context for FromContext.
func WithAttrs(ctx context.Context, args ...any) context.Context {
	prev, _ := ctx.Value(ctxKey{}).([]any)
	next := make([]any, 0, len(prev)+len(args))
	next = append(next, prev...)
	next = append(next, args...)
	return context.WithValue(ctx, ctxKey{}, next)
}

// FromContext returns base enriched with any attributes stored on ctx.
func FromContext(ctx context.Context, base *slog.Logger) *slog.Logger {
	if attrs, ok := ctx.Value(ctxKey{}).([]any); ok && len(attrs) > 0 {
		return base.With(attrs...)
	}
	return base
}
