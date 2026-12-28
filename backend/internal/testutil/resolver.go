package testutil

import (
	"context"
	"fmt"
	"net/netip"
)

// FakeResolver answers DNS lookups from a fixed table so tests never depend
// on the network. Unknown names fail to resolve.
type FakeResolver map[string][]string

func (f FakeResolver) LookupNetIP(_ context.Context, _ string, host string) ([]netip.Addr, error) {
	ips, ok := f[host]
	if !ok {
		return nil, fmt.Errorf("no such host %q", host)
	}
	out := make([]netip.Addr, 0, len(ips))
	for _, s := range ips {
		out = append(out, netip.MustParseAddr(s))
	}
	return out, nil
}

// PublicDNS maps the example names used in tests to documentation-safe
// public addresses, plus one name that resolves to a private address.
var PublicDNS = FakeResolver{
	"example.com":              {"93.184.215.14"},
	"status.example.org":       {"93.184.215.15"},
	"rebind.attacker.example":  {"10.0.0.7"},
	"mixed.attacker.example":   {"93.184.215.16", "169.254.169.254"},
	"internal-gw.acme.example": {"93.184.215.17"},
}
