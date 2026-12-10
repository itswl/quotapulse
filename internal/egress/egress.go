// Package egress is the dialer for every request QuotaPulse makes on a
// user's behalf: provider reads and notification deliveries.
//
// A provider definition or a channel can point anywhere, and a caller who
// may save one (an admin-scope agent, or a proposal the person approved)
// must not be able to turn the server into a reader of the network it sits
// on — cloud metadata endpoints, LAN services, the loopback interface.
// So by default only public addresses are dialed, and the address that was
// checked is the one that is dialed: resolving again between the check and
// the connection would let a hostile DNS answer change its mind.
//
// QUOTAPULSE_ALLOW_PRIVATE=1 lifts the restriction for installs that read
// a platform on their own LAN (a local model gateway, say). It is a
// deliberate, operator-level choice, made in the environment — never in a
// definition an agent can save.
package egress

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"time"
)

// DialContext returns a dial function for http.Transport that refuses
// non-public addresses unless allowPrivate is set.
func DialContext(allowPrivate bool) func(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		var refused string
		for _, ip := range ips {
			addr := ip.Unmap()
			if !allowPrivate && Blocked(addr) {
				refused = addr.String()
				continue
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(addr.String(), port))
		}
		if refused != "" {
			return nil, fmt.Errorf("refusing to connect to %s: not a public address (set QUOTAPULSE_ALLOW_PRIVATE=1 to allow private addresses)", refused)
		}
		return nil, fmt.Errorf("refusing to connect to %s: no address could be used", host)
	}
}

// Blocked reports whether an address is not a public one: loopback,
// private, link-local, multicast, unspecified, or in a documentation or
// benchmarking range that no real service lives in.
func Blocked(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	for _, prefix := range reserved {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

var reserved = []netip.Prefix{
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("100.64.0.0/10"),   // shared/CGNAT space
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
}
