package api

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

type rateLimited struct{ retryAfter time.Duration }

func (e *rateLimited) Error() string { return "rate limited" }

// Limiter is a fixed-window counter in Redis, shared by all API replicas. If
// Redis is unreachable it falls back to a per-process window so limits still
// apply (more loosely) instead of failing open entirely.
type Limiter struct {
	rdb *redis.Client
	log *slog.Logger

	mu    sync.Mutex
	local map[string]*window
}

type window struct {
	start time.Time
	count int
}

func NewLimiter(rdb *redis.Client, log *slog.Logger) *Limiter {
	return &Limiter{rdb: rdb, log: log, local: map[string]*window{}}
}

func (l *Limiter) Allow(ctx context.Context, bucket, subject string, limit int, per time.Duration) error {
	now := time.Now()
	slot := now.Truncate(per)
	key := fmt.Sprintf("sentinel:rl:%s:%s:%d", bucket, subject, slot.Unix())
	retry := slot.Add(per).Sub(now)
	if l.rdb != nil {
		pipe := l.rdb.TxPipeline()
		incr := pipe.Incr(ctx, key)
		pipe.Expire(ctx, key, per+time.Second)
		if _, err := pipe.Exec(ctx); err == nil {
			if incr.Val() > int64(limit) {
				return &rateLimited{retryAfter: retry}
			}
			return nil
		} else if l.log != nil {
			l.log.Warn("rate limiter falling back to local window", "err", err)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	w, ok := l.local[key]
	if !ok {
		if len(l.local) > 10000 {
			l.local = map[string]*window{}
		}
		w = &window{start: slot}
		l.local[key] = w
	}
	w.count++
	if w.count > limit {
		return &rateLimited{retryAfter: retry}
	}
	return nil
}
