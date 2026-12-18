// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// Anonymous usage numbers: probe requests and unique clients per minute,
// hour, day and month (UTC), each split by address family and by cache
// use. Unique clients are counted with HyperLogLog sketches, which keep no
// addresses.
// One worker owns all numbers. Requests hand it a sample without waiting.
// Only finished periods are published, one file per kind of period under
// stats/, rewritten when a period of that kind ends; site.go serves them.
// The worker's own state is written after new requests, so the numbers
// survive restarts.

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"hash/fnv"
	"log"
	"math"
	"math/bits"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	statsPublic  = "stats"
	statsPrivate = "stats.state"
	hllP         = 12 // 4096 registers: 4 KB per sketch, about 1.6 % error
	hllM         = 1 << hllP
)

// sketch is a HyperLogLog register set.
type sketch []byte

func newSketch() sketch { return make(sketch, hllM) }

// valid reports whether s can be a sketch: hllM registers, none above the
// highest rank add can set.
func (s sketch) valid() bool {
	return len(s) == hllM && !slices.ContainsFunc(s, func(r byte) bool { return r > 64-hllP+1 })
}

func (s sketch) add(h uint64) {
	i := h >> (64 - hllP)
	rank := uint8(bits.LeadingZeros64(h<<hllP|1<<(hllP-1))) + 1
	if rank > s[i] {
		s[i] = rank
	}
}

func (s sketch) estimate() uint64 {
	m := float64(hllM)
	sum, zeros := 0.0, 0
	for _, r := range s {
		sum += math.Ldexp(1, -int(r))
		if r == 0 {
			zeros++
		}
	}
	e := 0.7213 / (1 + 1.079/m) * m * m / sum
	if e <= 2.5*m && zeros > 0 {
		e = m * math.Log(m/float64(zeros))
	}
	return uint64(e + 0.5)
}

type counts struct {
	Requests uint64 `json:"requests"`
	Clients  uint64 `json:"clients"`
}

// servers counts the distinct server addresses and ports probed, by the
// family of the server's address.
type servers struct {
	IPv4 uint64 `json:"ipv4"`
	IPv6 uint64 `json:"ipv6"`
}

// bucket is one period. Fresh and Cached split its requests by whether the
// answer came from the result cache. Cached clients are those without a
// fresh answer. Those two and Servers are nil when the period was not
// counted in full.
type bucket struct {
	Start   time.Time `json:"start"`
	IPv4    counts    `json:"ipv4"`
	IPv6    counts    `json:"ipv6"`
	Fresh   *counts   `json:"fresh,omitempty"`
	Cached  *counts   `json:"cached,omitempty"`
	Servers *servers  `json:"servers,omitempty"`
}

func newBucket(start time.Time) bucket {
	return bucket{Start: start, Fresh: &counts{}, Cached: &counts{}, Servers: &servers{}}
}

// series is one kind of period: the running bucket with its sketches of
// clients per family, of clients with a fresh answer and of servers per
// family, and the finished buckets, newest first.
type series struct {
	Cur     bucket
	Sketch  [2]sketch
	Fresh   sketch
	Servers [2]sketch
	Done    []bucket
}

// newSketches gives s empty sketches for a new running bucket.
func (s *series) newSketches() {
	s.Sketch = [2]sketch{newSketch(), newSketch()}
	s.Fresh = newSketch()
	s.Servers = [2]sketch{newSketch(), newSketch()}
}

type periodKind struct {
	name  string
	keep  int // finished buckets published
	start func(time.Time) time.Time
	next  func(time.Time) time.Time
}

var periodKinds = []periodKind{
	{"minutes", 60, func(t time.Time) time.Time { return t.Truncate(time.Minute) },
		func(t time.Time) time.Time { return t.Add(time.Minute) }},
	{"hours", 48, func(t time.Time) time.Time { return t.Truncate(time.Hour) },
		func(t time.Time) time.Time { return t.Add(time.Hour) }},
	{"days", 30, func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC) },
		func(t time.Time) time.Time { return t.AddDate(0, 0, 1) }},
	{"months", 12, func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC) },
		func(t time.Time) time.Time { return t.AddDate(0, 1, 0) }},
}

// usage is the worker's state; only the worker touches it. rolled names
// the kinds whose published file is due; dirty is set by new requests.
type usage struct {
	Salt   uint64
	Series map[string]*series
	rolled map[string]bool
	dirty  bool
}

// sample is one answered probe request: the client's family and key,
// whether the answer was cached, and the server probed, invalid when none
// was.
type sample struct {
	v6     bool
	cached bool
	key    string
	server netip.AddrPort
}

var samples = make(chan sample, 1024)

// countPing hands one answered probe request to the stats worker. It never
// waits: when the worker is behind, the sample is dropped.
func countPing(client string, cached bool, server netip.AddrPort) {
	select {
	case samples <- sample{strings.Contains(client, ":"), cached, client, server}:
	default:
	}
}

func newUsage() *usage {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return &usage{Salt: binary.LittleEndian.Uint64(b[:]), Series: map[string]*series{}, rolled: map[string]bool{}}
}

// loadUsage reads the state kept in dir, or starts empty.
func loadUsage(dir string) *usage {
	u := newUsage()
	if dir == "" {
		return u
	}
	b, err := os.ReadFile(filepath.Join(dir, statsPrivate))
	if err != nil {
		return u
	}
	var kept usage
	if json.Unmarshal(b, &kept) != nil || kept.Series == nil {
		return u
	}
	u.Salt = kept.Salt
	now := time.Now()
	for _, k := range periodKinds {
		s := kept.Series[k.name]
		// A running period that starts in the future, or so far back that
		// catching up would take long, starts this kind afresh.
		if s == nil || s.Cur.Start.After(now) || s.Cur.Start.Before(now.AddDate(-2, 0, 0)) {
			continue
		}
		if len(s.Done) > k.keep {
			s.Done = s.Done[:k.keep]
		}
		for f := range s.Sketch {
			if !s.Sketch[f].valid() {
				s.Sketch[f] = newSketch()
			}
		}
		if !s.Fresh.valid() || s.Cur.Fresh == nil || s.Cur.Cached == nil {
			s.Fresh = newSketch()
			s.Cur.Fresh, s.Cur.Cached = nil, nil
		}
		if !s.Servers[0].valid() || !s.Servers[1].valid() || s.Cur.Servers == nil {
			s.Servers = [2]sketch{newSketch(), newSketch()}
			s.Cur.Servers = nil
		}
		u.Series[k.name] = s
	}
	return u
}

func (u *usage) hash(key string) uint64 {
	h := fnv.New64a()
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], u.Salt)
	h.Write(b[:])
	h.Write([]byte(key))
	x := h.Sum64()
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	x *= 0xc4ceb9fe1a85ec53
	return x ^ x>>33
}

// roll finishes every running bucket whose period has ended. Periods
// without requests become empty buckets.
func (u *usage) roll(now time.Time) {
	now = now.UTC()
	for _, k := range periodKinds {
		s := u.Series[k.name]
		if s == nil {
			s = &series{}
			s.newSketches()
			u.Series[k.name] = s
		}
		start := k.start(now)
		if s.Cur.Start.Equal(start) {
			continue
		}
		if !s.Cur.Start.IsZero() {
			s.Done = slices.Insert(s.Done, 0, s.finished())
			// Missed periods, newest last; only the newest keep matter.
			var missed []bucket
			for t := k.next(s.Cur.Start); t.Before(start); t = k.next(t) {
				missed = append(missed, newBucket(t))
				if len(missed) > k.keep {
					missed = missed[1:]
				}
			}
			slices.Reverse(missed)
			s.Done = slices.Insert(s.Done, 0, missed...)
		}
		if len(s.Done) > k.keep {
			s.Done = s.Done[:k.keep]
		}
		s.Cur = newBucket(start)
		s.newSketches()
		u.rolled[k.name] = true
	}
}

// finished is the running bucket with its client and server estimates. The
// fresh clients are kept within what the exact request counts allow.
func (s *series) finished() bucket {
	b := s.Cur
	b.IPv4.Clients = s.Sketch[0].estimate()
	b.IPv6.Clients = s.Sketch[1].estimate()
	if b.Servers != nil {
		b.Servers = &servers{IPv4: s.Servers[0].estimate(), IPv6: s.Servers[1].estimate()}
	}
	if b.Fresh != nil {
		fresh, cached := *b.Fresh, *b.Cached
		total := b.IPv4.Clients + b.IPv6.Clients
		fresh.Clients = min(s.Fresh.estimate(), total, fresh.Requests)
		if cached.Requests < total {
			fresh.Clients = max(fresh.Clients, total-cached.Requests)
		}
		cached.Clients = total - fresh.Clients
		b.Fresh, b.Cached = &fresh, &cached
	}
	return b
}

func (u *usage) add(now time.Time, smp sample) {
	u.roll(now)
	u.dirty = true
	h := u.hash(smp.key)
	var hs uint64
	sf := 0
	if smp.server.IsValid() {
		hs = u.hash(smp.server.String())
		if smp.server.Addr().Is6() {
			sf = 1
		}
	}
	for _, k := range periodKinds {
		s := u.Series[k.name]
		if smp.v6 {
			s.Cur.IPv6.Requests++
			s.Sketch[1].add(h)
		} else {
			s.Cur.IPv4.Requests++
			s.Sketch[0].add(h)
		}
		switch {
		case s.Cur.Fresh == nil:
		case smp.cached:
			s.Cur.Cached.Requests++
		default:
			s.Cur.Fresh.Requests++
			s.Fresh.add(h)
		}
		if smp.server.IsValid() && s.Cur.Servers != nil {
			s.Servers[sf].add(hs)
		}
	}
}

// public is the published file of one kind: its finished periods, newest
// first.
func (u *usage) public(kind string, now time.Time) []byte {
	periods := append([]bucket{}, u.Series[kind].Done...)
	b, _ := json.Marshal(map[string]any{
		"updated": now.UTC().Truncate(time.Second),
		"periods": periods,
	})
	return b
}

// writeFile replaces path in one step: readers see the old or the new
// file, never a partial one.
func writeFile(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// publish writes the state when there were new requests, and the file of
// every kind whose period ended.
func (u *usage) publish(dir string, now time.Time) {
	u.roll(now)
	if dir == "" {
		clear(u.rolled)
		return
	}
	if u.dirty {
		kept, _ := json.Marshal(u)
		if err := writeFile(filepath.Join(dir, statsPrivate), kept, 0o600); err != nil {
			log.Printf("stats: %v", err)
			return
		}
		u.dirty = false
	}
	for name := range u.rolled {
		if err := writeFile(filepath.Join(dir, statsPublic, name+".json"), u.public(name, now), 0o644); err != nil {
			log.Printf("stats: %v", err)
			return
		}
		delete(u.rolled, name)
	}
}

// untilNextMinute is the wait until just after the next full minute.
func untilNextMinute(now time.Time) time.Duration {
	return now.Truncate(time.Minute).Add(time.Minute + time.Second).Sub(now)
}

// runStats counts samples and publishes at start, just after every full
// minute, and when stop closes; then it closes done.
func runStats(u *usage, dir string, stop <-chan struct{}, done chan<- struct{}) {
	if dir != "" {
		if err := os.MkdirAll(filepath.Join(dir, statsPublic), 0o755); err != nil {
			log.Printf("stats: %v", err)
		}
	}
	for _, k := range periodKinds {
		u.rolled[k.name] = true
	}
	u.publish(dir, time.Now())
	tick := time.NewTimer(untilNextMinute(time.Now()))
	defer tick.Stop()
	for {
		select {
		case smp := <-samples:
			u.add(time.Now(), smp)
		case <-tick.C:
			u.publish(dir, time.Now())
			tick.Reset(untilNextMinute(time.Now()))
		case <-stop:
			u.publish(dir, time.Now())
			close(done)
			return
		}
	}
}
