// Package queue dispatches scheduled run IDs through Redis Streams, one
// stream per region with a shared consumer group. Messages carry only the
// run id; Postgres holds the run itself, so the queue can be lost and rebuilt
// by the scheduler's reconciler without losing or duplicating checks.
package queue

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"sentinel/internal/platform/redisx"
)

// MaxStreamLen bounds memory: older (already delivered) entries are trimmed.
const MaxStreamLen = 100_000

type Queue struct {
	RDB *redis.Client
}

type Message struct {
	ID    string // stream entry id
	RunID string
}

func New(rdb *redis.Client) *Queue { return &Queue{RDB: rdb} }

// Ensure creates the stream and consumer group if missing. Starting at "0"
// means entries written before the group existed are still delivered; they
// are harmless duplicates if already processed because claims are atomic.
func (q *Queue) Ensure(ctx context.Context, region string) error {
	err := q.RDB.XGroupCreateMkStream(ctx, redisx.RunStream(region), redisx.StreamGroup, "0").Err()
	if err != nil && !strings.Contains(err.Error(), "BUSYGROUP") {
		return err
	}
	return nil
}

func (q *Queue) Enqueue(ctx context.Context, region, runID string) error {
	return q.RDB.XAdd(ctx, &redis.XAddArgs{
		Stream: redisx.RunStream(region),
		MaxLen: MaxStreamLen,
		Approx: true,
		Values: map[string]any{"run_id": runID},
	}).Err()
}

// Read blocks for new messages for this consumer.
func (q *Queue) Read(ctx context.Context, region, consumer string, count int, block time.Duration) ([]Message, error) {
	return q.read(ctx, region, consumer, ">", count, block)
}

// ReadOwnPending returns messages previously delivered to this consumer but
// never acknowledged, i.e. what a restarted worker with a stable ID left behind.
func (q *Queue) ReadOwnPending(ctx context.Context, region, consumer string, count int) ([]Message, error) {
	return q.read(ctx, region, consumer, "0", count, 0)
}

func (q *Queue) read(ctx context.Context, region, consumer, id string, count int, block time.Duration) ([]Message, error) {
	args := &redis.XReadGroupArgs{
		Group:    redisx.StreamGroup,
		Consumer: consumer,
		Streams:  []string{redisx.RunStream(region), id},
		Count:    int64(count),
		Block:    block,
	}
	if block == 0 {
		args.Block = -1 // no BLOCK argument
	}
	res, err := q.RDB.XReadGroup(ctx, args).Result()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Message
	for _, s := range res {
		for _, m := range s.Messages {
			runID, _ := m.Values["run_id"].(string)
			out = append(out, Message{ID: m.ID, RunID: runID})
		}
	}
	return out, nil
}

// ClaimIdle takes over messages other consumers have held longer than
// minIdle (crashed or stuck workers).
func (q *Queue) ClaimIdle(ctx context.Context, region, consumer string, minIdle time.Duration, count int) ([]Message, error) {
	msgs, _, err := q.RDB.XAutoClaim(ctx, &redis.XAutoClaimArgs{
		Stream:   redisx.RunStream(region),
		Group:    redisx.StreamGroup,
		Consumer: consumer,
		MinIdle:  minIdle,
		Start:    "0-0",
		Count:    int64(count),
	}).Result()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]Message, 0, len(msgs))
	for _, m := range msgs {
		runID, _ := m.Values["run_id"].(string)
		out = append(out, Message{ID: m.ID, RunID: runID})
	}
	return out, nil
}

func (q *Queue) Ack(ctx context.Context, region string, ids ...string) error {
	if len(ids) == 0 {
		return nil
	}
	return q.RDB.XAck(ctx, redisx.RunStream(region), redisx.StreamGroup, ids...).Err()
}

type Stats struct {
	Region    string `json:"region"`
	Length    int64  `json:"length"`
	Pending   int64  `json:"pending"`
	Consumers int64  `json:"consumers"`
}

func (q *Queue) Stats(ctx context.Context, region string) (Stats, error) {
	st := Stats{Region: region}
	stream := redisx.RunStream(region)
	n, err := q.RDB.XLen(ctx, stream).Result()
	if err != nil {
		return st, err
	}
	st.Length = n
	groups, err := q.RDB.XInfoGroups(ctx, stream).Result()
	if err != nil {
		if strings.Contains(err.Error(), "no such key") {
			return st, nil
		}
		return st, err
	}
	for _, g := range groups {
		if g.Name == redisx.StreamGroup {
			st.Pending = g.Pending
			st.Consumers = g.Consumers
		}
	}
	return st, nil
}
