// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"testing"
	"time"
)

// The host's own addresses count as internal, also inside IPv4-mapped and
// NAT64 addresses.
func TestOwnAddressesInternal(t *testing.T) {
	t.Cleanup(func() { ownAddrs.Store(nil) })
	targets := []string{"1.2.3.4", "::ffff:1.2.3.4", "64:ff9b::102:304", "2a00::1"}
	for _, s := range targets {
		if internalTarget(net.ParseIP(s)) {
			t.Fatalf("%s internal before it is an own address", s)
		}
	}
	ownAddrs.Store(&[]netip.Addr{netip.MustParseAddr("1.2.3.4"), netip.MustParseAddr("2a00::1")})
	for _, s := range targets {
		if !internalTarget(net.ParseIP(s)) {
			t.Errorf("own address %s not internal", s)
		}
	}
	if internalTarget(net.ParseIP("1.2.3.5")) {
		t.Error("other address internal")
	}
}

func TestSystemsWindow(t *testing.T) {
	const ip = "198.51.100.1"
	for _, tc := range []struct {
		oldestAge time.Duration
		min, max  int
	}{
		{0, 60, 61},
		{30 * time.Second, 30, 31},
		// The oldest leaves the window in 2 s; the block still lasts 7 s.
		{58 * time.Second, 7, 8},
	} {
		l := &limiter{clients: map[string]*client{}}
		for i := range systemsMax {
			if wait, _ := l.admitProbe(ip, fmt.Sprint("sys", i)); wait != 0 {
				t.Fatalf("system %d refused", i)
			}
		}
		l.clients[ip].systems["sys0"] = time.Now().Add(-tc.oldestAge)
		wait, reason := l.admitProbe(ip, "new")
		if reason != "systems" || wait < tc.min || wait > tc.max {
			t.Errorf("oldest %v old: wait %d (%s), want %d-%d s", tc.oldestAge, wait, reason, tc.min, tc.max)
		}
	}
}

// A full client table drops a client that is not blocked for a new one;
// with all blocked, new clients share the overflow client.
func TestClientTableFull(t *testing.T) {
	now := time.Now()
	l := &limiter{clients: map[string]*client{}}
	for i := range clientsMax {
		l.clients[fmt.Sprint("c", i)] = &client{last: now.Add(time.Duration(i-clientsMax) * time.Millisecond)}
	}
	l.clients["c0"].blocked = now.Add(time.Minute)
	for i := range 100 {
		l.admitHealth(fmt.Sprint("new", i))
	}
	if l.clients["new99"] == nil || l.clients["c0"] == nil || len(l.clients) != clientsMax {
		t.Fatalf("new %v, blocked c0 %v, %d clients", l.clients["new99"] != nil, l.clients["c0"] != nil, len(l.clients))
	}

	for _, c := range l.clients {
		c.blocked = now.Add(time.Minute)
	}
	l.admitHealth("other")
	if l.clients["other"] != nil || l.clients[overflowClient] == nil {
		t.Fatal("all blocked: new client not charged to the overflow client")
	}
}

// Per target address: 6 fresh probes per client, 10 probing clients,
// both within the window; a full table refuses new addresses.
func TestTargetLimits(t *testing.T) {
	tt := &targetTable{m: map[netip.Addr][]targetUse{}}
	a := netip.MustParseAddr("1.2.3.4")
	now := time.Now()
	for i := range targetProbes {
		if wait, _ := tt.admit("c0", a, now.Add(time.Duration(i)*time.Second)); wait != 0 {
			t.Fatalf("probe %d refused", i)
		}
	}
	if wait, reason := tt.admit("c0", a, now.Add(10*time.Second)); reason != "target" || wait < 50 || wait > 51 {
		t.Errorf("7th probe: wait %d (%s)", wait, reason)
	}
	for i := 1; i < targetClients; i++ {
		if wait, _ := tt.admit(fmt.Sprint("c", i), a, now.Add(20*time.Second)); wait != 0 {
			t.Fatalf("client %d refused", i)
		}
	}
	if wait, reason := tt.admit("new", a, now.Add(20*time.Second)); reason != "server" || wait < 45 || wait > 46 {
		t.Errorf("11th client: wait %d (%s)", wait, reason)
	}
	if wait, _ := tt.admit("new", a, now.Add(targetWindow+6*time.Second)); wait != 0 {
		t.Error("client refused after the first client left the window")
	}
	if wait, _ := tt.admit("c0", netip.MustParseAddr("1.2.3.5"), now); wait != 0 {
		t.Error("other address refused")
	}

	for i := range targetsMax {
		tt.m[netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)})] = nil
	}
	if _, reason := tt.admit("c0", netip.MustParseAddr("9.9.9.9"), now); reason != "busy" {
		t.Errorf("full table: %q", reason)
	}
}

// A refused new probe leaves nothing in the cache; callers waiting for a
// running probe and cached answers are never asked.
func TestCacheAdmit(t *testing.T) {
	c := &probeCache{m: map[string]*cacheEntry{}}
	no := func() bool { return false }
	if res := c.get(context.Background(), "k", no, func() (PingResult, bool) { return PingResult{State: "online"}, true }); res.State != refusedState || len(c.m) != 0 {
		t.Fatalf("refused probe: %+v, %d entries", res, len(c.m))
	}
	running := make(chan struct{})
	release := make(chan struct{})
	go c.get(context.Background(), "k", func() bool { return true }, func() (PingResult, bool) {
		close(running)
		<-release
		return PingResult{State: "online"}, true
	})
	<-running
	waiter := make(chan PingResult)
	go func() { waiter <- c.get(context.Background(), "k", no, nil) }()
	time.Sleep(50 * time.Millisecond)
	close(release)
	if res := <-waiter; res.State != "online" {
		t.Errorf("waiter got %+v", res)
	}
	if res := c.get(context.Background(), "k", no, nil); res.State != "online" || !res.Cached {
		t.Errorf("cached answer %+v", res)
	}
}

func TestSystemsWindowSlides(t *testing.T) {
	const ip = "198.51.100.1"
	l := &limiter{clients: map[string]*client{}}
	for i := range systemsMax {
		l.admitProbe(ip, fmt.Sprint("sys", i))
	}
	l.clients[ip].systems["sys0"] = time.Now().Add(-systemsWindow - time.Second)
	if wait, reason := l.admitProbe(ip, "new"); wait != 0 {
		t.Errorf("new system after the oldest left: wait %d (%s)", wait, reason)
	}
}
