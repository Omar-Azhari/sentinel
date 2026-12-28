package checker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sentinel/internal/domain"
	"sentinel/internal/netguard"
)

func newServer(t *testing.T, h http.HandlerFunc) (*httptest.Server, *Checker) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	hostport := strings.TrimPrefix(srv.URL, "http://")
	return srv, New(netguard.NewPolicy([]string{hostport}))
}

func TestCheckUp(t *testing.T) {
	srv, c := newServer(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	res := c.Check(context.Background(), Request{URL: srv.URL + "/health", Timeout: 2 * time.Second, ExpectedStatus: []int{200}})
	if res.Outcome != domain.OutcomeUp || res.StatusCode == nil || *res.StatusCode != 200 || res.LatencyMs == nil {
		t.Fatalf("unexpected %+v", res)
	}
	if res.ResponseBytes != 2 {
		t.Fatalf("bytes %d", res.ResponseBytes)
	}
}

func TestCheckUnexpectedStatusIsDown(t *testing.T) {
	srv, c := newServer(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) })
	res := c.Check(context.Background(), Request{URL: srv.URL, Timeout: 2 * time.Second})
	if res.Outcome != domain.OutcomeDown || res.ErrorCategory != "http_status" || *res.StatusCode != 503 {
		t.Fatalf("unexpected %+v", res)
	}
}

func TestCheckSlowIsDegraded(t *testing.T) {
	srv, c := newServer(t, func(w http.ResponseWriter, r *http.Request) { time.Sleep(120 * time.Millisecond) })
	res := c.Check(context.Background(), Request{URL: srv.URL, Timeout: 2 * time.Second, DegradedThreshold: 50 * time.Millisecond})
	if res.Outcome != domain.OutcomeDegraded {
		t.Fatalf("want degraded got %+v", res)
	}
}

func TestCheckTimeoutEnforced(t *testing.T) {
	srv, c := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(3 * time.Second):
		case <-r.Context().Done():
		}
	})
	start := time.Now()
	res := c.Check(context.Background(), Request{URL: srv.URL, Timeout: 200 * time.Millisecond})
	if res.Outcome != domain.OutcomeDown || res.ErrorCategory != "timeout" {
		t.Fatalf("want timeout got %+v", res)
	}
	if time.Since(start) > 1500*time.Millisecond {
		t.Fatalf("timeout not enforced: %v", time.Since(start))
	}
}

func TestCheckBodyBounded(t *testing.T) {
	srv, c := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		chunk := strings.Repeat("x", 64<<10)
		for i := 0; i < 16; i++ {
			if _, err := w.Write([]byte(chunk)); err != nil {
				return
			}
		}
	})
	res := c.Check(context.Background(), Request{URL: srv.URL, Timeout: 3 * time.Second})
	if !res.BodyTruncated || res.ResponseBytes != MaxBodyBytes {
		t.Fatalf("body not bounded: %+v", res)
	}
	if res.Outcome != domain.OutcomeUp {
		t.Fatalf("truncation is not a failure: %+v", res)
	}
}

func TestRedirectToBlockedDestinationRefused(t *testing.T) {
	// Allowlisted server redirects to the cloud metadata address.
	srv, c := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	})
	res := c.Check(context.Background(), Request{URL: srv.URL, Timeout: 2 * time.Second, FollowRedirects: true})
	if res.ErrorCategory != "blocked_destination" {
		t.Fatalf("redirect to metadata must be blocked: %+v", res)
	}
	if strings.Contains(res.ErrorDetail, "169.254") {
		t.Fatal("error detail must not echo internal addresses")
	}
}

func TestRedirectLoopBounded(t *testing.T) {
	srv, c := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/again", http.StatusFound)
	})
	res := c.Check(context.Background(), Request{URL: srv.URL, Timeout: 2 * time.Second, FollowRedirects: true})
	if res.ErrorCategory != "too_many_redirects" {
		t.Fatalf("want too_many_redirects got %+v", res)
	}
}

func TestNoFollowReturnsRedirectStatus(t *testing.T) {
	srv, c := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusMovedPermanently)
	})
	res := c.Check(context.Background(), Request{URL: srv.URL, Timeout: 2 * time.Second, ExpectedStatus: []int{301}})
	if res.Outcome != domain.OutcomeUp || *res.StatusCode != 301 {
		t.Fatalf("got %+v", res)
	}
}

func TestLoopbackNotAllowlistedIsBlocked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	c := New(netguard.NewPolicy(nil))
	res := c.Check(context.Background(), Request{URL: srv.URL, Timeout: time.Second})
	if res.ErrorCategory != "blocked_destination" {
		t.Fatalf("want blocked got %+v", res)
	}
}

func TestConnectionRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	hostport := strings.TrimPrefix(srv.URL, "http://")
	srv.Close()
	c := New(netguard.NewPolicy([]string{hostport}))
	res := c.Check(context.Background(), Request{URL: "http://" + hostport, Timeout: 2 * time.Second})
	if res.ErrorCategory != "connect" && res.ErrorCategory != "timeout" {
		t.Fatalf("want connect error got %+v", res)
	}
}
