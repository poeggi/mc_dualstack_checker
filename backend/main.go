// SPDX-License-Identifier: AGPL-3.0-or-later

// mc_dualstack_check backend. It does the network work the browser cannot:
// a name lookup per address family and a Minecraft status probe. Everything
// else (fallback order, dual-stack logic, rendering) lives in the frontend.
// The API is documented in docs/api.md.
//
//	GET /ping?ip=<addr>&port=<n>&edition=bedrock|java     -> one probe, cached 60 s
//	GET /ping?host=<name>&family=4|6&port=<n>&edition=... -> the same, resolved here
//	    &id=<connection id>                               -> Java only
//	GET /health
//
// Everything else is the host's own pages, see site.go.
// Listens on loopback only; a reverse proxy in front is the public side.
// Environment: PORT, ALLOWED_ORIGINS, FILTER_INTERNAL_TARGETS (default true),
// STATE_DIRECTORY (where the usage numbers are written).
// With -health it asks the running instance for /health and exits 0 when
// the instance answers: the container health check, since the image holds
// no other program.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// A name lookup and a probe together stay within 10 s. The SRV lookup is
// part of the name lookup's time.
const (
	resolveTimeout = 4 * time.Second
	srvTimeout     = 2 * time.Second
	srvWait        = srvTimeout + 500*time.Millisecond
	pingTimeout    = 6 * time.Second
	maxHostLen     = 253
	maxIDLen       = 64
	healthInterval = 7 * time.Second
	shutdownWait   = 6 * time.Second
)

// version is set at build time: -ldflags "-X main.version=v1.2".
var version = "dev"

// filterInternal keeps probes off internal addresses, see internalTarget.
var filterInternal = true

// ipv6Egress is set by readInterfaces. A ticker refreshes it and ownAddrs
// every healthInterval, so requests only read them. The same tick sweeps
// the result cache, the client and target tables and the lookup cache.
var ipv6Egress atomic.Bool

func main() {
	health := flag.Bool("health", false, "check the running instance's /health and exit")
	flag.Parse()
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		log.Fatalf("PORT %q is not a port number", port)
	}
	if *health {
		os.Exit(healthCheck(port))
	}
	origins := strings.Split(os.Getenv("ALLOWED_ORIGINS"), ",")
	if v, err := strconv.ParseBool(os.Getenv("FILTER_INTERNAL_TARGETS")); err == nil {
		filterInternal = v
	}

	readInterfaces()
	go func() {
		for range time.Tick(healthInterval) {
			readInterfaces()
			cache.sweep()
			limits.sweep()
			targets.sweep()
			dns.sweep()
		}
	}()

	statsDir := os.Getenv("STATE_DIRECTORY")
	stop, done := make(chan struct{}), make(chan struct{})
	go runStats(loadUsage(statsDir), statsDir, stop, done)
	signals, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stopSignals()

	mux := http.NewServeMux()
	mux.HandleFunc("/ping", endpoint(origins, handlePing))
	mux.HandleFunc("/health", endpoint(origins, handleHealth))
	mux.HandleFunc("/", siteHandler(statsDir))

	srv := &http.Server{
		Addr:              "127.0.0.1:" + port,
		Handler:           secured(mux),
		ReadHeaderTimeout: 5 * time.Second,
		// No endpoint reads a body; this ends one sent slowly.
		ReadTimeout:  10 * time.Second,
		WriteTimeout: resolveTimeout + pingTimeout + 2*time.Second,
		// Longer than the reverse proxy keeps idle connections (2 min in
		// Caddy), so the proxy always closes first.
		IdleTimeout:    3 * time.Minute,
		MaxHeaderBytes: 16 << 10,
	}
	log.Printf("%s listening on %s (ipv6 egress: %v, internal targets filtered: %v)",
		version, srv.Addr, ipv6Egress.Load(), filterInternal)
	go func() {
		if err := srv.ListenAndServe(); err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	// On stop or restart, new requests are refused and running ones may
	// finish; then the usage numbers are written once more. Both together
	// stay within the 10 s a container gets to stop.
	<-signals.Done()
	ctx, cancel := context.WithTimeout(context.Background(), shutdownWait)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("shutdown: %v", err)
	}
	close(stop)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
}

// connectionID reports whether id can match an entry of a server's
// allowed-connection-ids. The server splits that list at commas and trims
// the entries.
func connectionID(id string) bool {
	if id == "" || len(id) > maxIDLen || id[0] == ' ' || id[len(id)-1] == ' ' {
		return false
	}
	for i := range len(id) {
		if id[i] < ' ' || id[i] > '~' || id[i] == ',' {
			return false
		}
	}
	return true
}

func handlePing(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	edName := q.Get("edition")
	if edName == "" {
		edName = defaultEdition
	}
	ed, ok := editions[edName]
	if !ok {
		httpError(w, http.StatusBadRequest, editionError)
		return
	}
	port, err := strconv.Atoi(q.Get("port"))
	if err != nil || port < 1 || port > 65535 {
		httpError(w, http.StatusBadRequest, "port must be between 1 and 65535")
		return
	}
	id := q.Get("id")
	switch {
	case id != "" && !ed.connectionIDs:
		httpError(w, http.StatusBadRequest, "id is for java only")
		return
	case id != "" && !connectionID(id):
		httpError(w, http.StatusBadRequest, "id must be 1 to "+strconv.Itoa(maxIDLen)+" printable ASCII characters, no comma, no space at either end")
		return
	}
	// With ip, an invalid host is dropped; without, it is an error.
	host := hostName(strings.TrimSpace(q.Get("host")))
	var ip net.IP
	family := ""
	if raw := q.Get("ip"); raw != "" {
		lit := strings.Trim(raw, "[]")
		if ip = net.ParseIP(lit); ip == nil {
			httpError(w, http.StatusBadRequest, "ip must be a literal IPv4 or IPv6 address")
			return
		}
		// It would be probed over IPv4 while asked for as IPv6.
		if ip.To4() != nil && strings.Contains(lit, ":") {
			httpError(w, http.StatusBadRequest, "ip is an IPv4-mapped IPv6 address; give the IPv4 address")
			return
		}
		if filterInternal && internalTarget(ip) {
			httpError(w, http.StatusBadRequest, "target address is not public")
			return
		}
	} else {
		if host == "" {
			httpError(w, http.StatusBadRequest, "ip or host is missing or invalid")
			return
		}
		if family = q.Get("family"); family != "4" && family != "6" {
			httpError(w, http.StatusBadRequest, "family must be 4 or 6 when host is given without ip")
			return
		}
	}
	// The system a client is charged for: the name it asked about, or the
	// literal address. Both families and all port fallbacks count once. An
	// address given with a name counts as that name only when the name was
	// found there, so a name cannot cover probes of other addresses.
	system := host
	if system == "" || ip != nil && !dns.resolvesTo(host, ip) {
		system = ip.String()
	}
	client := clientKey(r)
	if wait, reason := limits.admitProbe(client, system); limited(w, wait, reason) {
		return
	}
	// Counted once answered, unless a per-target limit refused it; cached
	// when the answer is the cached result, with the server address and
	// port when a probe answered.
	cached, refused := false, false
	var server netip.AddrPort
	defer func() {
		if !refused {
			countPing(client, cached, server)
		}
	}()

	// The name a client would send: the SRV target when there is one.
	label := host
	var srv *SRVTarget
	if ip == nil {
		// A lookup takes one of the in-flight slots while it runs.
		if !acquireSlot() {
			busy(w)
			return
		}
		lctx, cancel := context.WithTimeout(r.Context(), resolveTimeout)
		if ed.srvPort != 0 && port == ed.srvPort {
			if srv = lookupSRV(lctx, ed.srvService, "tcp", host); srv != nil {
				label, port = srv.Host, srv.Port
			}
		}
		ip, err = resolveFamily(lctx, label, family)
		cancel()
		releaseSlot()
		switch {
		case err != nil:
			writeJSON(w, PingResult{State: "dns_error", Error: lookupReason(err), SRV: srv})
			return
		case ip == nil:
			writeJSON(w, PingResult{State: "no_dns", SRV: srv})
			return
		}
	}

	// The probe may be shared and its result cached, so it does not end
	// when this client goes away.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), pingTimeout)
	defer cancel()
	// Proxies answer per name, and a server with connection IDs answers
	// only the right one: a result is shared only with the same name and ID.
	key := strings.Join([]string{edName, ip.String(), strconv.Itoa(port), label, id}, "|")
	addr, _ := netip.AddrFromSlice(ip)
	addr = addr.Unmap()
	var wait int
	var reason string
	admit := func() bool {
		wait, reason = targets.admit(client, addr, time.Now())
		return wait == 0
	}
	res := cache.get(ctx, key, admit, func() (PingResult, bool) {
		if !acquireSlot() {
			return PingResult{State: "busy"}, false
		}
		defer releaseSlot()
		return ping(ctx, ed, target{ip: ip, port: port, host: label, id: id}), true
	})
	cached = res.Cached
	switch {
	case res.State == refusedState && reason == "busy":
		refused = true
		busy(w)
		return
	case res.State == refusedState:
		refused = true
		limited(w, wait, reason)
		return
	case res.State == "busy":
		busy(w)
		return
	}
	server = netip.AddrPortFrom(addr, uint16(port))
	res.IP = ip.String()
	res.SRV = srv
	writeJSON(w, res)
}

// busy answers that all in-flight slots are taken.
func busy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	httpError(w, http.StatusServiceUnavailable, "checker busy, try again shortly")
}

var limitMessages = map[string]string{
	"systems": fmt.Sprintf("More than %d systems within %d seconds", systemsMax, int(systemsWindow.Seconds())),
	"health":  fmt.Sprintf("More than %d health requests within %d seconds, cooling down", healthMax, int(healthInterval.Seconds())),
	"rate":    "Too many requests, slow down",
	"target":  fmt.Sprintf("More than %d new checks of this server address within %d seconds", targetProbes, int(targetWindow.Seconds())),
	"server":  "Server address busy with checks by others, try again shortly",
}

// limited answers 429 when the client is over a limit.
func limited(w http.ResponseWriter, wait int, reason string) bool {
	if wait == 0 {
		return false
	}
	w.Header().Set("Retry-After", strconv.Itoa(wait))
	httpError(w, http.StatusTooManyRequests, limitMessages[reason])
	return true
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	if wait, reason := limits.admitHealth(clientKey(r)); limited(w, wait, reason) {
		return
	}
	writeJSON(w, map[string]any{"ok": true, "version": version, "ipv6": ipv6Egress.Load()})
}

// healthCheck asks the instance on port for /health. A 429 counts as an
// answer too: the instance runs, only its health limit was reached.
func healthCheck(port string) int {
	c := http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://127.0.0.1:" + port + "/health")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer resp.Body.Close()
	var h struct {
		OK bool `json:"ok"`
	}
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return 0
	case resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&h) != nil || !h.OK:
		fmt.Fprintln(os.Stderr, "unhealthy:", resp.Status)
		return 1
	}
	return 0
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func httpError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// readInterfaces stores the addresses of this host's interfaces in
// ownAddrs, and in ipv6Egress whether one of them is a global unicast IPv6
// address. Unique local addresses (fc00::/7) do not count. That is a hint
// only; the real test is a ping against a v6 target.
func readInterfaces() {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		ipv6Egress.Store(false)
		return
	}
	var own []netip.Addr
	v6 := false
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		if ip, ok := netip.AddrFromSlice(ipn.IP); ok {
			own = append(own, ip.Unmap())
		}
		v6 = v6 || ipn.IP.To4() == nil && ipn.IP.IsGlobalUnicast() && !ipn.IP.IsPrivate()
	}
	ownAddrs.Store(&own)
	ipv6Egress.Store(v6)
}

// -- CORS --------------------------------------------------------

// endpoint answers GET and HEAD, everything else with a JSON 405.
func endpoint(allowed []string, next http.HandlerFunc) http.HandlerFunc {
	return withCORS(allowed, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			httpError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		next(w, r)
	})
}

func withCORS(allowed []string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && originAllowed(allowed, origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			// The web interface reads it for its 429 countdown.
			w.Header().Set("Access-Control-Expose-Headers", "Retry-After")
			w.Header().Set("Vary", "Origin")
		}
		next(w, r)
	}
}

func originAllowed(allowed []string, origin string) bool {
	for _, a := range allowed {
		a = strings.TrimSpace(a)
		if a == "*" || strings.EqualFold(a, origin) {
			return true
		}
	}
	return false
}

// clientKey is the address a client is charged for: the first
// X-Forwarded-For entry, or the peer address when that is no address.
// Caddy accepts forwarded headers from the web host only, so clients cannot
// forge the entry. IPv6 clients are keyed by their /64, since one host
// usually holds a whole /64.
func clientKey(r *http.Request) string {
	first, _, _ := strings.Cut(r.Header.Get("X-Forwarded-For"), ",")
	a, err := netip.ParseAddr(strings.TrimSpace(first))
	if err != nil {
		ap, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil {
			return r.RemoteAddr
		}
		a = ap.Addr()
	}
	a = a.Unmap().WithZone("")
	if a.Is6() {
		p, _ := a.Prefix(64)
		return p.String()
	}
	return a.String()
}
