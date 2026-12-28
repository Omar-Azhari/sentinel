// Command target is the controlled demo target: a small HTTP service whose
// behaviour per synthetic service can be switched between healthy, slow,
// failing, timeout and flapping. It exists only so the local demo has real
// HTTP endpoints to monitor; it is never part of a production deployment.
//
// Endpoints:
//
//	GET  /{service}/health        behaves according to the service's mode
//	GET  /{service}/{anything}    same behaviour (lets monitors use distinct paths)
//	GET  /control                 current modes (bearer token)
//	POST /control                 {"service":"checkout-api","mode":"failing"} (bearer token)
//	POST /control/reset           all services healthy (bearer token)
package main

import (
	"crypto/subtle"
	"encoding/json"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"sentinel/internal/app"
	"sentinel/internal/platform/logx"
)

type profile struct {
	BaseMs, JitterMs int
}

var services = map[string]profile{
	"checkout-api":        {BaseMs: 45, JitterMs: 40},
	"identity":            {BaseMs: 30, JitterMs: 25},
	"asset-cdn":           {BaseMs: 8, JitterMs: 12},
	"notification-worker": {BaseMs: 60, JitterMs: 50},
	"customer-portal":     {BaseMs: 90, JitterMs: 70},
}

var modes = []string{"healthy", "slow", "failing", "timeout", "flapping"}

type state struct {
	mu      sync.Mutex
	modes   map[string]string
	changed map[string]time.Time
	hits    map[string]int
}

func main() {
	// All times are handled and emitted in UTC regardless of the host zone.
	time.Local = time.UTC
	log := logx.New("target", os.Getenv("LOG_LEVEL"))
	token := os.Getenv("TARGET_CONTROL_TOKEN")
	if token == "" {
		log.Error("TARGET_CONTROL_TOKEN is required")
		os.Exit(2)
	}
	addr := os.Getenv("TARGET_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8090"
	}
	st := &state{modes: map[string]string{}, changed: map[string]time.Time{}, hits: map[string]int{}}
	for name := range services {
		st.modes[name] = "healthy"
		st.changed[name] = time.Now().UTC()
	}

	mux := http.NewServeMux()
	auth := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("GET /control", auth(func(w http.ResponseWriter, r *http.Request) { writeState(w, st) }))
	mux.HandleFunc("POST /control", auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Service, Mode string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if _, ok := services[in.Service]; !ok {
			http.Error(w, "unknown service", http.StatusBadRequest)
			return
		}
		if !slices.Contains(modes, in.Mode) {
			http.Error(w, "unknown mode", http.StatusBadRequest)
			return
		}
		st.mu.Lock()
		st.modes[in.Service] = in.Mode
		st.changed[in.Service] = time.Now().UTC()
		st.mu.Unlock()
		log.Info("mode changed", "service", in.Service, "mode", in.Mode)
		writeState(w, st)
	}))
	mux.HandleFunc("POST /control/reset", auth(func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		for name := range services {
			st.modes[name] = "healthy"
			st.changed[name] = time.Now().UTC()
		}
		st.mu.Unlock()
		writeState(w, st)
	}))
	mux.HandleFunc("GET /{service}/{rest...}", func(w http.ResponseWriter, r *http.Request) { serve(w, r, st, log) })
	mux.HandleFunc("HEAD /{service}/{rest...}", func(w http.ResponseWriter, r *http.Request) { serve(w, r, st, log) })

	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := app.SignalContext()
	defer stop()
	if err := app.Serve(ctx, log, srv, 5*time.Second); err != nil {
		log.Error("target stopped", "err", err)
		os.Exit(1)
	}
}

func serve(w http.ResponseWriter, r *http.Request, st *state, log *slog.Logger) {
	name := r.PathValue("service")
	p, ok := services[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	st.mu.Lock()
	mode := st.modes[name]
	st.hits[name]++
	hit := st.hits[name]
	st.mu.Unlock()
	if mode == "flapping" {
		if (hit/2)%2 == 0 {
			mode = "healthy"
		} else {
			mode = "failing"
		}
	}
	delay := time.Duration(p.BaseMs+rand.IntN(p.JitterMs+1)) * time.Millisecond
	status := http.StatusOK
	switch mode {
	case "slow":
		delay = time.Duration(1400+rand.IntN(900)) * time.Millisecond
	case "failing":
		status = http.StatusServiceUnavailable
		delay = time.Duration(5+rand.IntN(20)) * time.Millisecond
	case "timeout":
		delay = 30 * time.Second
	}
	select {
	case <-time.After(delay):
	case <-r.Context().Done():
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	body := map[string]any{"service": name, "status": map[bool]string{true: "ok", false: "unavailable"}[status == 200], "synthetic": true}
	_ = json.NewEncoder(w).Encode(body)
}

func writeState(w http.ResponseWriter, st *state) {
	st.mu.Lock()
	defer st.mu.Unlock()
	type svc struct {
		Service   string    `json:"service"`
		Mode      string    `json:"mode"`
		ChangedAt time.Time `json:"changed_at"`
	}
	out := []svc{}
	for name := range services {
		out = append(out, svc{name, st.modes[name], st.changed[name]})
	}
	slices.SortFunc(out, func(a, b svc) int { return strings.Compare(a.Service, b.Service) })
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"services": out, "modes": modes})
}
