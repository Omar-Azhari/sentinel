// Package checker executes a single HTTP(S) check: status code, latency and a
// timing waterfall. It does not scrape or interpret page content. All
// connections go through netguard's dial-time policy.
package checker

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strings"
	"syscall"
	"time"

	"sentinel/internal/domain"
	"sentinel/internal/netguard"
)

const (
	MaxBodyBytes  = 256 << 10 // bound how much of a response body is read
	MaxRedirects  = 5
	UserAgent     = "Sentinel-Monitor/1.0 (uptime check)"
	maxHeaderSize = 64 << 10
)

type Request struct {
	URL               string
	Method            string
	Timeout           time.Duration
	ExpectedStatus    []int
	DegradedThreshold time.Duration
	FollowRedirects   bool
	Headers           map[string]string
}

// Timing is the waterfall of the request, summed across redirect hops.
type Timing struct {
	DNSMs      int `json:"dns_ms"`
	ConnectMs  int `json:"connect_ms"`
	TLSMs      int `json:"tls_ms"`
	WaitMs     int `json:"wait_ms"`
	TransferMs int `json:"transfer_ms"`
	TotalMs    int `json:"total_ms"`
	Redirects  int `json:"redirects"`
}

type Result struct {
	CheckedAt     time.Time
	Outcome       domain.Outcome
	StatusCode    *int
	LatencyMs     *int
	ErrorCategory string
	ErrorDetail   string
	Timing        Timing
	ResponseBytes int
	BodyTruncated bool
}

type Checker struct {
	Policy *netguard.Policy
	// Now is injectable for tests.
	Now func() time.Time
}

func New(p *netguard.Policy) *Checker { return &Checker{Policy: p, Now: time.Now} }

var errTooManyRedirects = errors.New("too many redirects")

func (c *Checker) Check(ctx context.Context, req Request) Result {
	res := Result{CheckedAt: c.Now().UTC()}
	if req.Timeout <= 0 {
		req.Timeout = 10 * time.Second
	}
	if len(req.ExpectedStatus) == 0 {
		req.ExpectedStatus = []int{200}
	}
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}

	u, err := c.Policy.ValidateURL(req.URL)
	if err != nil {
		return fail(res, classify(err))
	}

	ctx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()

	transport := &http.Transport{
		Proxy:                  nil, // never route checks through an environment proxy
		DialContext:            c.Policy.DialContext(req.Timeout),
		TLSHandshakeTimeout:    req.Timeout,
		ResponseHeaderTimeout:  req.Timeout,
		MaxResponseHeaderBytes: maxHeaderSize,
		DisableKeepAlives:      true, // fresh connection per check so DNS/connect/TLS timings are real
		ForceAttemptHTTP2:      true,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		Timeout:   req.Timeout,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if !req.FollowRedirects {
				return http.ErrUseLastResponse
			}
			if len(via) > MaxRedirects {
				return errTooManyRedirects
			}
			if _, err := c.Policy.ValidateURL(r.URL.String()); err != nil {
				return err
			}
			res.Timing.Redirects = len(via)
			return nil
		},
	}

	var (
		dnsStart, connStart, tlsStart, wrote, firstByte time.Time
	)
	trace := &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) { dnsStart = time.Now() },
		DNSDone: func(httptrace.DNSDoneInfo) {
			if !dnsStart.IsZero() {
				res.Timing.DNSMs += ms(time.Since(dnsStart))
			}
		},
		ConnectStart: func(string, string) { connStart = time.Now() },
		ConnectDone: func(string, string, error) {
			if !connStart.IsZero() {
				res.Timing.ConnectMs += ms(time.Since(connStart))
			}
		},
		TLSHandshakeStart: func() { tlsStart = time.Now() },
		TLSHandshakeDone: func(tls.ConnectionState, error) {
			if !tlsStart.IsZero() {
				res.Timing.TLSMs += ms(time.Since(tlsStart))
			}
		},
		WroteRequest: func(httptrace.WroteRequestInfo) { wrote = time.Now() },
		GotFirstResponseByte: func() {
			firstByte = time.Now()
			if !wrote.IsZero() {
				res.Timing.WaitMs += ms(firstByte.Sub(wrote))
			}
		},
	}

	httpReq, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), method, u.String(), nil)
	if err != nil {
		return fail(res, failure{category: "internal", detail: "could not build request"})
	}
	httpReq.Header.Set("User-Agent", UserAgent)
	httpReq.Header.Set("Accept", "*/*")
	for k, v := range req.Headers {
		httpReq.Header.Set(k, v)
	}

	start := time.Now()
	resp, err := client.Do(httpReq)
	if err != nil {
		res.Timing.TotalMs = ms(time.Since(start))
		return fail(res, classify(err))
	}
	defer resp.Body.Close()

	n, readErr := io.CopyN(io.Discard, resp.Body, MaxBodyBytes+1)
	total := time.Since(start)
	if n > MaxBodyBytes {
		res.BodyTruncated = true
		n = MaxBodyBytes
	}
	if !firstByte.IsZero() {
		res.Timing.TransferMs = ms(time.Since(firstByte))
	}
	res.Timing.TotalMs = ms(total)
	res.ResponseBytes = int(n)
	code := resp.StatusCode
	res.StatusCode = &code
	lat := ms(total)
	res.LatencyMs = &lat

	if readErr != nil && !errors.Is(readErr, io.EOF) && !res.BodyTruncated {
		f := classify(readErr)
		res.Outcome = domain.OutcomeDown
		res.ErrorCategory = f.category
		res.ErrorDetail = f.detail
		return res
	}
	if !slices.Contains(req.ExpectedStatus, code) {
		res.Outcome = domain.OutcomeDown
		res.ErrorCategory = "http_status"
		res.ErrorDetail = fmt.Sprintf("HTTP %d, expected %s", code, joinInts(req.ExpectedStatus))
		return res
	}
	if req.DegradedThreshold > 0 && total > req.DegradedThreshold {
		res.Outcome = domain.OutcomeDegraded
		return res
	}
	res.Outcome = domain.OutcomeUp
	return res
}

type failure struct{ category, detail string }

func fail(r Result, f failure) Result {
	r.Outcome = domain.OutcomeDown
	r.ErrorCategory = f.category
	r.ErrorDetail = f.detail
	return r
}

// classify maps transport errors to stable categories with safe, short
// messages. It never includes resolved IP addresses.
func classify(err error) failure {
	var dnsErr *net.DNSError
	var certErr *tls.CertificateVerificationError
	var unknownAuth x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var invalidCert x509.CertificateInvalidError
	var recordErr tls.RecordHeaderError
	switch {
	case errors.Is(err, netguard.ErrBlockedDestination):
		return failure{"blocked_destination", netguard.ErrBlockedDestination.Error()}
	case errors.Is(err, netguard.ErrInvalidURL):
		return failure{"blocked_destination", truncate(err.Error())}
	case errors.Is(err, errTooManyRedirects):
		return failure{"too_many_redirects", fmt.Sprintf("more than %d redirects", MaxRedirects)}
	case errors.Is(err, context.DeadlineExceeded), isTimeout(err):
		return failure{"timeout", "no complete response before the timeout"}
	case errors.As(err, &dnsErr):
		if dnsErr.IsNotFound {
			return failure{"dns", "host not found"}
		}
		return failure{"dns", "DNS lookup failed"}
	case errors.As(err, &certErr), errors.As(err, &unknownAuth), errors.As(err, &hostErr), errors.As(err, &invalidCert):
		return failure{"tls", "TLS certificate verification failed"}
	case errors.As(err, &recordErr):
		return failure{"tls", "server did not speak TLS"}
	case errors.Is(err, syscall.ECONNREFUSED), strings.Contains(err.Error(), "connection refused"),
		strings.Contains(err.Error(), "actively refused"):
		return failure{"connect", "connection refused"}
	case errors.Is(err, syscall.ECONNRESET), strings.Contains(err.Error(), "connection reset"),
		strings.Contains(err.Error(), "forcibly closed"):
		return failure{"connect", "connection reset by peer"}
	case strings.Contains(err.Error(), "tls:"):
		return failure{"tls", "TLS handshake failed"}
	case strings.Contains(err.Error(), "malformed HTTP") || strings.Contains(err.Error(), "EOF"):
		return failure{"invalid_response", "malformed or empty HTTP response"}
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return failure{"connect", "could not connect"}
	}
	return failure{"internal", "check failed"}
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func ms(d time.Duration) int { return int(d.Round(time.Millisecond) / time.Millisecond) }

func truncate(s string) string {
	if len(s) > 200 {
		return s[:200]
	}
	return s
}

func joinInts(v []int) string {
	parts := make([]string, len(v))
	for i, n := range v {
		parts[i] = fmt.Sprint(n)
	}
	return strings.Join(parts, "/")
}
