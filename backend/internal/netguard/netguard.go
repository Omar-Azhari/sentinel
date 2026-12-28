// Package netguard is Sentinel's outbound request policy. Monitoring lets
// users make the server send HTTP requests to arbitrary URLs, which is a
// server-side request forgery (SSRF) risk. The policy is applied in three
// places:
//
//  1. ValidateURL: static checks when a monitor is created or edited and on
//     every redirect hop (scheme, credentials, host, port, literal IPs).
//  2. CheckResolved: resolves the host at save time and rejects names that
//     currently point at blocked addresses (fast, friendly feedback).
//  3. DialContext: the authoritative check. It runs on every TCP connection
//     the checker opens, after DNS resolution, against the actual IP being
//     dialled. A name that is re-pointed at a private address after
//     validation (DNS rebinding) or a redirect to an internal host is
//     therefore still refused.
//
// The only exception is an explicit host:port development allowlist (the
// local controlled target), which config refuses in production mode.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var (
	// ErrBlockedDestination is returned whenever a destination is refused. The
	// message intentionally does not echo resolved addresses.
	ErrBlockedDestination = errors.New("destination address is not permitted by egress policy")
	ErrInvalidURL         = errors.New("invalid monitor URL")
)

// blockedPrefixes complements netip's classification helpers with special
// purpose ranges (RFC 6890 and friends) that must never be monitored.
var blockedPrefixes = mustPrefixes(
	"0.0.0.0/8",       // "this" network
	"10.0.0.0/8",      // private
	"100.64.0.0/10",   // carrier-grade NAT
	"127.0.0.0/8",     // loopback
	"169.254.0.0/16",  // link-local, includes cloud metadata 169.254.169.254
	"172.16.0.0/12",   // private
	"192.0.0.0/24",    // IETF protocol assignments
	"192.0.2.0/24",    // TEST-NET-1
	"192.88.99.0/24",  // 6to4 relay anycast
	"192.168.0.0/16",  // private
	"198.18.0.0/15",   // benchmarking
	"198.51.100.0/24", // TEST-NET-2
	"203.0.113.0/24",  // TEST-NET-3
	"224.0.0.0/4",     // multicast
	"240.0.0.0/4",     // reserved + broadcast
	"::/128",          // unspecified
	"::1/128",         // loopback
	"64:ff9b::/96",    // NAT64 (could reach embedded private IPv4)
	"64:ff9b:1::/48",  // local-use NAT64
	"100::/64",        // discard-only
	"2001::/32",       // Teredo
	"2001:db8::/32",   // documentation
	"2002::/16",       // 6to4 (embeds IPv4)
	"fc00::/7",        // unique local, includes AWS IMDS fd00:ec2::254
	"fe80::/10",       // link-local
	"ff00::/8",        // multicast
)

var blockedHostnames = []string{"localhost", "metadata.google.internal", "metadata", "instance-data"}
var blockedSuffixes = []string{".localhost", ".local", ".internal", ".home.arpa"}

func mustPrefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// IsBlockedIP reports whether an address may never be dialled by checks.
func IsBlockedIP(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// Policy holds the development allowlist. The zero value blocks everything
// non-public, which is the production behaviour.
type Policy struct {
	allow    map[string]bool
	Resolver *net.Resolver
	// Lookup is used by CheckResolved; it defaults to Resolver and can be
	// replaced in tests. Dial-time checks always inspect the address actually
	// connected to, whatever Lookup returned earlier.
	Lookup interface {
		LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
	}
}

func NewPolicy(devAllowlist []string) *Policy {
	p := &Policy{allow: map[string]bool{}, Resolver: net.DefaultResolver, Lookup: net.DefaultResolver}
	for _, hp := range devAllowlist {
		p.allow[strings.ToLower(hp)] = true
	}
	return p
}

// Allowlisted reports whether host:port is an explicitly permitted dev target.
func (p *Policy) Allowlisted(hostport string) bool {
	return p != nil && p.allow[strings.ToLower(hostport)]
}

// ValidateURL performs static validation and returns the normalised URL.
func (p *Policy) ValidateURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) > 2048 {
		return nil, fmt.Errorf("%w: longer than 2048 characters", ErrInvalidURL)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: cannot be parsed", ErrInvalidURL)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("%w: only http and https are supported", ErrInvalidURL)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: credentials in URLs are not allowed; use a secret auth header", ErrInvalidURL)
	}
	if u.Opaque != "" {
		return nil, fmt.Errorf("%w: malformed URL", ErrInvalidURL)
	}
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("%w: missing host", ErrInvalidURL)
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return nil, fmt.Errorf("%w: invalid port", ErrInvalidURL)
	}
	u.Fragment = ""
	hostport := net.JoinHostPort(strings.ToLower(host), port)
	if p.Allowlisted(hostport) {
		return u, nil
	}
	lower := strings.ToLower(strings.TrimSuffix(host, "."))
	for _, h := range blockedHostnames {
		if lower == h {
			return nil, ErrBlockedDestination
		}
	}
	for _, s := range blockedSuffixes {
		if strings.HasSuffix(lower, s) {
			return nil, ErrBlockedDestination
		}
	}
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		if IsBlockedIP(ip) {
			return nil, ErrBlockedDestination
		}
	} else if !strings.Contains(lower, ".") {
		// Single-label names resolve through search domains to internal hosts.
		return nil, fmt.Errorf("%w: use a fully qualified domain name", ErrInvalidURL)
	}
	// Non-canonical IPv4 spellings ("0177.0.0.1", "0x7f.0.0.1", "127.1") can be
	// interpreted as addresses by some resolvers. Real TLDs are never numeric,
	// so a numeric final label must be a canonical IP literal (checked above).
	if numericLabel(lastLabel(lower)) {
		if _, err := netip.ParseAddr(lower); err != nil {
			return nil, fmt.Errorf("%w: non-canonical numeric host", ErrInvalidURL)
		}
	}
	return u, nil
}

func lastLabel(h string) string {
	if i := strings.LastIndexByte(h, '.'); i >= 0 {
		return h[i+1:]
	}
	return h
}

func numericLabel(l string) bool {
	if strings.HasPrefix(l, "0x") {
		return true
	}
	if l == "" {
		return false
	}
	for _, r := range l {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// CheckResolved resolves the URL's host and rejects it if any address is blocked.
func (p *Policy) CheckResolved(ctx context.Context, u *url.URL) error {
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[u.Scheme]
	}
	if p.Allowlisted(net.JoinHostPort(strings.ToLower(host), port)) {
		return nil
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if IsBlockedIP(ip) {
			return ErrBlockedDestination
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	addrs, err := p.Lookup.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("%w: host could not be resolved", ErrInvalidURL)
	}
	for _, a := range addrs {
		if IsBlockedIP(a) {
			return ErrBlockedDestination
		}
	}
	return nil
}

// DialContext returns a dial function for http.Transport. For allowlisted
// host:port pairs it dials normally; otherwise every connection attempt is
// checked against the resolved IP in the dialer's Control hook.
func (p *Policy) DialContext(timeout time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	guarded := &net.Dialer{Timeout: timeout, Control: controlBlocked, Resolver: p.Resolver}
	plain := &net.Dialer{Timeout: timeout}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network != "tcp" && network != "tcp4" && network != "tcp6" {
			return nil, ErrBlockedDestination
		}
		if p.Allowlisted(addr) {
			return plain.DialContext(ctx, network, addr)
		}
		return guarded.DialContext(ctx, network, addr)
	}
}

func controlBlocked(network, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return ErrBlockedDestination
	}
	if IsBlockedIP(ap.Addr()) {
		return ErrBlockedDestination
	}
	return nil
}
