// Command devredis runs an in-memory Redis-compatible server (miniredis) for
// local development on machines without Redis or Docker. It implements the
// subset Sentinel uses (streams, consumer groups, pub/sub, INCR/EXPIRE) but
// is not Redis: no persistence, single process, not for production or for
// performance measurements. Docker Compose and CI use real Redis 7.
package main

import (
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/alicebob/miniredis/v2"

	"sentinel/internal/platform/logx"
)

func main() {
	log := logx.New("devredis", "info")
	addr := os.Getenv("DEVREDIS_ADDR")
	if addr == "" {
		addr = "127.0.0.1:6379"
	}
	m := miniredis.NewMiniRedis()
	if err := m.StartAddr(addr); err != nil {
		log.Error("start failed", "err", err)
		os.Exit(1)
	}
	log.Info("devredis listening (in-memory, development only)", "addr", m.Addr())
	// miniredis expires keys only when time is advanced explicitly.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			m.FastForward(time.Second)
		case <-stop:
			m.Close()
			return
		}
	}
}
