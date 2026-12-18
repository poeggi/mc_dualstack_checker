// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

// hostName returns host as a lowercase DNS name without a trailing dot, or
// "" unless it consists of letters, digits, hyphens and underscores in
// labels of at most 63 characters, the characters resolvers accept.
func hostName(host string) string {
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	if name == "" || len(name) > maxHostLen {
		return ""
	}
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 {
			return ""
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
				return ""
			}
		}
	}
	return name
}

// localDomains only resolve inside private networks: reserved and
// customary private names, plus the checker host's own search domains.
var localDomains = append([]string{
	"localhost", "local", "internal", "lan", "home", "corp", "localdomain",
	"intranet", "private", "arpa", "test", "example", "invalid",
}, searchDomains()...)

// searchDomains reads the search and domain lines of /etc/resolv.conf.
func searchDomains() []string {
	b, err := os.ReadFile("/etc/resolv.conf")
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) > 1 && (f[0] == "search" || f[0] == "domain") {
			for _, d := range f[1:] {
				if d = strings.ToLower(strings.Trim(d, ".")); d != "" {
					out = append(out, d)
				}
			}
		}
	}
	return out
}

// localName reports whether name can only be internal: a single label, or
// a name in localDomains. Such names are never looked up.
func localName(name string) bool {
	if !strings.Contains(name, ".") {
		return true
	}
	for _, d := range localDomains {
		if name == d || strings.HasSuffix(name, "."+d) {
			return true
		}
	}
	return false
}

// resolveFamily returns the first public address of name in family ("4" or
// "6"), nil when there is none. The name is looked up as absolute, so the
// host's search domains are never appended. Local names, and names that
// point only to internal addresses, come back nil like missing records,
// so answers reveal nothing about internal names.
//
// Answers, missing records included, are kept dnsTTL; failed lookups are
// not kept.
func resolveFamily(ctx context.Context, name, family string) (net.IP, error) {
	if localName(name) {
		return nil, nil
	}
	key := family + "|" + name
	if e, ok := dns.get(key, dnsTTL); ok {
		return e.ip, nil
	}
	ctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()
	ips, err := ipResolver(ctx, "ip"+family, name+".")
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		dns.put(key, dnsEntry{})
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var found net.IP
	for _, ip := range ips {
		if !filterInternal || !internalTarget(ip) {
			found = ip
			break
		}
	}
	dns.put(key, dnsEntry{ip: found})
	return found, nil
}

// ipResolver and srvResolver look up addresses and SRV records; tests
// replace them.
var (
	ipResolver  = net.DefaultResolver.LookupIP
	srvResolver = net.DefaultResolver.LookupSRV
)

// -- name lookup cache ---------------------------------------------

const (
	dnsTTL = 60 * time.Second
	dnsMax = 10000
)

// dnsEntry is a kept answer: the address found or the SRV target, nil when
// there is none.
type dnsEntry struct {
	ip  net.IP
	srv *SRVTarget
	at  time.Time
}

// dnsCache keeps answers by "4|name", "6|name" and "srv|service|proto|name".
type dnsCache struct {
	mu sync.Mutex
	m  map[string]dnsEntry
}

var dns = &dnsCache{m: map[string]dnsEntry{}}

// get returns the answer kept for key if it is younger than maxAge.
func (c *dnsCache) get(key string, maxAge time.Duration) (dnsEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	return e, ok && time.Since(e.at) < maxAge
}

// put keeps an answer; with dnsMax kept, it keeps nothing until sweep frees
// room.
func (c *dnsCache) put(key string, e dnsEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.m[key]; ok || len(c.m) < dnsMax {
		e.at = time.Now()
		c.m[key] = e
	}
}

// resolvesTo reports whether name was found at addr within twice dnsTTL:
// port fallbacks of one check may come a little after the answer expired.
func (c *dnsCache) resolvesTo(name string, addr net.IP) bool {
	family := "6"
	if addr.To4() != nil {
		family = "4"
	}
	e, ok := c.get(family+"|"+name, 2*dnsTTL)
	return ok && e.ip.Equal(addr)
}

// sweep drops answers that resolvesTo no longer uses.
func (c *dnsCache) sweep() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.m {
		if time.Since(e.at) >= 2*dnsTTL {
			delete(c.m, k)
		}
	}
}

// lookupSRV returns where the SRV record _<service>._<proto> of name sends
// clients, nil when there is none. Clients use the name as given when the
// lookup fails, and so does this.
//
// The resolver stops at srvTimeout. Some system resolvers, the one on
// Windows among them, cannot be stopped: after srvWait the lookup is left
// to finish on its own, as the net package does with Windows address
// lookups. srvWait is later than srvTimeout, so it never cuts short a
// resolver that keeps the limit.
//
// Answers, missing records included, are kept dnsTTL; failed lookups are
// not kept.
func lookupSRV(ctx context.Context, service, proto, name string) *SRVTarget {
	if localName(name) {
		return nil
	}
	key := "srv|" + service + "|" + proto + "|" + name
	if e, ok := dns.get(key, dnsTTL); ok {
		return e.srv
	}
	ctx, cancel := context.WithTimeout(ctx, srvTimeout)
	defer cancel()
	type answer struct {
		addrs []*net.SRV
		err   error
	}
	found := make(chan answer, 1)
	go func() {
		_, addrs, err := srvResolver(ctx, service, proto, name+".")
		found <- answer{addrs, err}
	}()
	wait := time.NewTimer(srvWait)
	defer wait.Stop()
	select {
	case a := <-found:
		srv := srvTarget(a.addrs)
		var dnsErr *net.DNSError
		if a.err == nil || errors.As(a.err, &dnsErr) && dnsErr.IsNotFound {
			dns.put(key, dnsEntry{srv: srv})
		}
		return srv
	case <-wait.C:
		return nil
	}
}

// srvTarget is the first usable record, in the resolver's order of
// priority and weight. A target of "." offers no service.
func srvTarget(addrs []*net.SRV) *SRVTarget {
	for _, a := range addrs {
		if host := hostName(a.Target); host != "" && a.Port != 0 {
			return &SRVTarget{Host: host, Port: int(a.Port)}
		}
	}
	return nil
}

func lookupReason(err error) string {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsTimeout {
		return "timeout"
	}
	return "error"
}
