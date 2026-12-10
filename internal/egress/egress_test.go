package egress

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestBlocked(t *testing.T) {
	for _, s := range []string{
		"127.0.0.1", "::1", "10.0.0.5", "172.16.0.1", "192.168.1.1",
		"169.254.169.254", "fe80::1", "100.64.0.1", "0.0.0.0", "::",
		"192.0.2.1", "198.51.100.1", "203.0.113.1", "198.18.0.1", "240.0.0.1",
		"2001:db8::1", "ff02::1", "::ffff:127.0.0.1",
	} {
		if addr := netip.MustParseAddr(s); !Blocked(addr) {
			t.Errorf("%s should be blocked", s)
		}
	}
	for _, s := range []string{"1.1.1.1", "8.8.8.8", "93.184.216.34", "2606:4700:4700::1111"} {
		if addr := netip.MustParseAddr(s); Blocked(addr) {
			t.Errorf("%s should be allowed", s)
		}
	}
}

func TestDialRefusesPrivateBeforeConnecting(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		if c, err := ln.Accept(); err == nil {
			c.Close()
		}
	}()

	_, err = DialContext(false)(context.Background(), "tcp", ln.Addr().String())
	if err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("loopback dial: err = %v", err)
	}

	// With private addresses allowed, the same dial goes through.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := DialContext(true)(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("allowed dial: %v", err)
	}
	conn.Close()
}
