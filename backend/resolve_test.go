// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

func TestHostName(t *testing.T) {
	for in, want := range map[string]string{
		"Play_X.Example-1.net.":          "play_x.example-1.net",
		"a b.example":                    "",
		"ex!ample.net":                   "",
		"a..example":                     "",
		strings.Repeat("a", 64) + ".net": "",
	} {
		if got := hostName(in); got != want {
			t.Errorf("hostName(%q) = %q, want %q", in, got, want)
		}
	}
}

// A resolver that ignores its deadline is waited for until srvWait: an
// answer after srvTimeout still counts, a later one is not waited for.
// It runs in parallel only with tests that use neither srvResolver nor the
// lookup cache.
func TestLookupSRVWait(t *testing.T) {
	t.Parallel()
	defer func(r func(context.Context, string, string, string) (string, []*net.SRV, error)) { srvResolver = r }(srvResolver)
	answerAfter := func(d time.Duration) func(context.Context, string, string, string) (string, []*net.SRV, error) {
		return func(context.Context, string, string, string) (string, []*net.SRV, error) {
			time.Sleep(d)
			return "", []*net.SRV{{Target: "mc.example.net.", Port: 25577}}, nil
		}
	}

	srvResolver = answerAfter(srvTimeout + 200*time.Millisecond)
	if got := lookupSRV(context.Background(), "minecraft", "tcp", "play.example.net"); got == nil {
		t.Errorf("answer before srvWait dropped")
	}

	clear(dns.m)
	srvResolver = answerAfter(10 * time.Second)
	start := time.Now()
	if got := lookupSRV(context.Background(), "minecraft", "tcp", "play.example.net"); got != nil {
		t.Errorf("answer after srvWait used: %+v", got)
	}
	if waited := time.Since(start); waited < srvWait || waited > srvWait+time.Second {
		t.Errorf("waited %v, want about %v", waited, srvWait)
	}
}

// Answers and missing records are kept, failed lookups are not.
func TestLookupCache(t *testing.T) {
	defer func(r func(context.Context, string, string) ([]net.IP, error)) { ipResolver = r }(ipResolver)
	defer func(r func(context.Context, string, string, string) (string, []*net.SRV, error)) { srvResolver = r }(srvResolver)
	t.Cleanup(func() { clear(dns.m) })
	clear(dns.m)
	lookups := 0
	answer := func(ips []net.IP, err error) {
		ipResolver = func(context.Context, string, string) ([]net.IP, error) { lookups++; return ips, err }
	}
	notFound := &net.DNSError{Err: "no such host", IsNotFound: true}

	answer([]net.IP{net.ParseIP("1.2.3.4")}, nil)
	for range 2 {
		if ip, err := resolveFamily(context.Background(), "a.example.net", "4"); err != nil || !ip.Equal(net.ParseIP("1.2.3.4")) {
			t.Fatalf("found: %v %v", ip, err)
		}
	}
	answer(nil, notFound)
	for range 2 {
		if ip, err := resolveFamily(context.Background(), "b.example.net", "6"); err != nil || ip != nil {
			t.Fatalf("missing: %v %v", ip, err)
		}
	}
	answer(nil, context.Canceled)
	for range 2 {
		if _, err := resolveFamily(context.Background(), "c.example.net", "4"); err == nil {
			t.Fatal("failed lookup answered")
		}
	}
	if lookups != 4 {
		t.Errorf("%d lookups, want 1 found + 1 missing + 2 failed", lookups)
	}
	if !dns.resolvesTo("a.example.net", net.ParseIP("1.2.3.4")) || dns.resolvesTo("a.example.net", net.ParseIP("1.2.3.5")) ||
		dns.resolvesTo("b.example.net", net.ParseIP("1.2.3.4")) {
		t.Error("resolvesTo")
	}

	srvLookups := 0
	srvResolver = func(context.Context, string, string, string) (string, []*net.SRV, error) {
		srvLookups++
		return "", nil, context.DeadlineExceeded
	}
	lookupSRV(context.Background(), "minecraft", "tcp", "d.example.net")
	lookupSRV(context.Background(), "minecraft", "tcp", "d.example.net")
	srvResolver = func(context.Context, string, string, string) (string, []*net.SRV, error) {
		srvLookups++
		return "", nil, notFound
	}
	lookupSRV(context.Background(), "minecraft", "tcp", "e.example.net")
	lookupSRV(context.Background(), "minecraft", "tcp", "e.example.net")
	if srvLookups != 3 {
		t.Errorf("%d SRV lookups, want 2 failed + 1 missing", srvLookups)
	}
}

func TestSRVTarget(t *testing.T) {
	got := srvTarget([]*net.SRV{{Target: ".", Port: 25565}, {Target: "mc.example.net.", Port: 0}, {Target: "MC.Example.net.", Port: 25577}})
	if got == nil || got.Host != "mc.example.net" || got.Port != 25577 {
		t.Errorf("srvTarget = %+v, want mc.example.net:25577", got)
	}
	if got := srvTarget([]*net.SRV{{Target: "play_x.example.net.", Port: 25565}}); got == nil || got.Host != "play_x.example.net" {
		t.Errorf("target with an underscore dropped: %+v", got)
	}
	if srvTarget(nil) != nil {
		t.Errorf("no records gave a target")
	}
}
