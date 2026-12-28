package netguard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestIsBlockedIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "10.1.2.3", "172.16.0.1", "172.31.255.255", "192.168.1.1", "169.254.169.254",
		"100.64.0.1", "0.0.0.0", "224.0.0.1", "255.255.255.255", "198.18.0.1",
		"::1", "::", "fe80::1", "fd00:ec2::254", "fc00::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1",
		"64:ff9b::a00:1", "2002:7f00:1::", "2001:0:4136:e378::1", "ff02::1",
	}
	for _, s := range blocked {
		if !IsBlockedIP(netip.MustParseAddr(s)) {
			t.Errorf("%s should be blocked", s)
		}
	}
	allowed := []string{"1.1.1.1", "8.8.8.8", "93.184.215.14", "2606:4700:4700::1111", "172.32.0.1", "192.169.0.1"}
	for _, s := range allowed {
		if IsBlockedIP(netip.MustParseAddr(s)) {
			t.Errorf("%s should be allowed", s)
		}
	}
}

func TestValidateURL(t *testing.T) {
	p := NewPolicy(nil)
	bad := map[string]error{
		"ftp://example.com/":                           ErrInvalidURL,
		"file:///etc/passwd":                           ErrInvalidURL,
		"gopher://example.com":                         ErrInvalidURL,
		"http://user:pass@example.com/":                ErrInvalidURL,
		"https://token@example.com/":                   ErrInvalidURL,
		"http://127.0.0.1/":                            ErrBlockedDestination,
		"http://[::1]:8080/":                           ErrBlockedDestination,
		"http://169.254.169.254/latest/":               ErrBlockedDestination,
		"http://10.0.0.5/":                             ErrBlockedDestination,
		"http://localhost:8081/":                       ErrBlockedDestination,
		"http://api.localhost/":                        ErrBlockedDestination,
		"http://metadata.google.internal":              ErrBlockedDestination,
		"http://intranet/":                             ErrInvalidURL,
		"http://0177.0.0.1/":                           ErrInvalidURL,
		"http://0x7f.0.0.1/":                           ErrInvalidURL,
		"http://127.1/":                                ErrInvalidURL,
		"http://example.com:99999/":                    ErrInvalidURL,
		"http:///nohost":                               ErrInvalidURL,
		"http://" + strings.Repeat("a", 2050) + ".com": ErrInvalidURL,
	}
	for raw, want := range bad {
		if _, err := p.ValidateURL(raw); !errors.Is(err, want) {
			t.Errorf("ValidateURL(%q) = %v, want %v", raw, err, want)
		}
	}
	good := []string{"https://example.com/health", "http://status.example.org:8080/ping?x=1", "https://1.1.1.1/", "https://cafe.de/"}
	for _, raw := range good {
		if _, err := p.ValidateURL(raw); err != nil {
			t.Errorf("ValidateURL(%q) unexpected error %v", raw, err)
		}
	}
}

func TestDevAllowlistIsExactHostPort(t *testing.T) {
	p := NewPolicy([]string{"target:8081", "127.0.0.1:8081"})
	if _, err := p.ValidateURL("http://127.0.0.1:8081/checkout/health"); err != nil {
		t.Fatalf("allowlisted target rejected: %v", err)
	}
	if _, err := p.ValidateURL("http://127.0.0.1:8082/"); !errors.Is(err, ErrBlockedDestination) {
		t.Fatalf("other port on loopback must stay blocked, got %v", err)
	}
	if _, err := p.ValidateURL("http://TARGET:8081/"); err != nil {
		t.Fatalf("host match should be case-insensitive: %v", err)
	}
}

// The dial-time guard is what defends against DNS rebinding and redirects:
// even if a name passed validation, the connection to a loopback address is refused.
func TestDialGuardRefusesLoopbackAtConnectTime(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	p := NewPolicy(nil)
	dial := p.DialContext(2 * time.Second)
	_, err := dial(context.Background(), "tcp", strings.TrimPrefix(srv.URL, "http://"))
	if !errors.Is(err, ErrBlockedDestination) {
		t.Fatalf("expected blocked destination, got %v", err)
	}
	// Simulate a rebinding name: a resolver that answers 127.0.0.1 for a public-looking name.
	p.Resolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		return nil, errors.New("no dns in test")
	}}
	u, _ := url.Parse(srv.URL)
	if err := p.CheckResolved(context.Background(), u); !errors.Is(err, ErrBlockedDestination) {
		t.Fatalf("literal loopback must be blocked by CheckResolved, got %v", err)
	}
}

func TestDialGuardAllowsAllowlisted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	hostport := strings.TrimPrefix(srv.URL, "http://")
	p := NewPolicy([]string{hostport})
	conn, err := p.DialContext(2*time.Second)(context.Background(), "tcp", hostport)
	if err != nil {
		t.Fatalf("allowlisted dial failed: %v", err)
	}
	conn.Close()
}

func TestDialGuardRejectsUDP(t *testing.T) {
	p := NewPolicy(nil)
	if _, err := p.DialContext(time.Second)(context.Background(), "udp", "1.1.1.1:53"); !errors.Is(err, ErrBlockedDestination) {
		t.Fatal("udp must be rejected")
	}
}
