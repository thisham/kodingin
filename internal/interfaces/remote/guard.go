package remote

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// Guard protects a server that is reachable from the internet through a
// reverse proxy: an optional client IP allowlist and a lockout after repeated
// failed authentication. A nil *Guard allows everything (tests, loopback use).
type Guard struct {
	// Allow, when non-empty, is the only client networks served.
	Allow []netip.Prefix
	// TrustProxy takes the client IP from X-Forwarded-For, but only when the
	// direct peer is a loopback address (the reverse proxy on this host).
	TrustProxy bool
	// MaxFailures within Window locks an IP out for Lockout.
	MaxFailures int
	Window      time.Duration
	Lockout     time.Duration

	mu    sync.Mutex
	fails map[netip.Addr]*failState
	now   func() time.Time
}

type failState struct {
	first   time.Time
	count   int
	blocked time.Time // zero when not locked out
}

// maxTrackedIPs bounds the failure table so a spray of addresses cannot grow
// memory without limit; when full, the oldest windows are dropped.
const maxTrackedIPs = 10_000

// NewGuard returns a guard with the defaults used by kodingin-serve:
// 10 failures in 10 minutes lock an address out for 15 minutes.
func NewGuard(allow []netip.Prefix, trustProxy bool) *Guard {
	return &Guard{
		Allow: allow, TrustProxy: trustProxy,
		MaxFailures: 10, Window: 10 * time.Minute, Lockout: 15 * time.Minute,
	}
}

func (g *Guard) clock() time.Time {
	if g.now != nil {
		return g.now()
	}
	return time.Now()
}

// ClientIP is the address the guard rules apply to.
func (g *Guard) ClientIP(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	peer = peer.Unmap()
	if g == nil || !g.TrustProxy || !peer.IsLoopback() {
		return peer
	}
	// The proxy appends the address it saw; take the right-most entry, which
	// the client cannot forge.
	xff := r.Header.Values("X-Forwarded-For")
	if len(xff) == 0 {
		return peer
	}
	parts := strings.Split(xff[len(xff)-1], ",")
	if ip, err := netip.ParseAddr(strings.TrimSpace(parts[len(parts)-1])); err == nil {
		return ip.Unmap()
	}
	return peer
}

// Permit reports whether ip may be served at all: allowlisted and not locked out.
func (g *Guard) Permit(ip netip.Addr) (ok bool, retryAfter time.Duration) {
	if g == nil {
		return true, 0
	}
	if len(g.Allow) > 0 {
		in := false
		for _, p := range g.Allow {
			if ip.IsValid() && p.Contains(ip) {
				in = true
				break
			}
		}
		if !in {
			return false, 0
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if st := g.fails[ip]; st != nil && !st.blocked.IsZero() {
		if left := st.blocked.Sub(g.clock()); left > 0 {
			return false, left
		}
		delete(g.fails, ip)
	}
	return true, 0
}

// Fail records one failed authentication from ip.
func (g *Guard) Fail(ip netip.Addr) {
	if g == nil || g.MaxFailures <= 0 {
		return
	}
	now := g.clock()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fails == nil {
		g.fails = make(map[netip.Addr]*failState)
	}
	st := g.fails[ip]
	if st == nil || now.Sub(st.first) > g.Window {
		if st == nil && len(g.fails) >= maxTrackedIPs {
			g.evictLocked(now)
		}
		st = &failState{first: now}
		g.fails[ip] = st
	}
	st.count++
	if st.count >= g.MaxFailures {
		st.blocked = now.Add(g.Lockout)
	}
}

// Succeed clears the failure count of ip after a good authentication.
func (g *Guard) Succeed(ip netip.Addr) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if st := g.fails[ip]; st != nil && st.blocked.IsZero() {
		delete(g.fails, ip)
	}
}

func (g *Guard) evictLocked(now time.Time) {
	for ip, st := range g.fails {
		if st.blocked.IsZero() && now.Sub(st.first) > g.Window || !st.blocked.IsZero() && now.After(st.blocked) {
			delete(g.fails, ip)
		}
	}
	if len(g.fails) < maxTrackedIPs {
		return
	}
	var oldest netip.Addr
	var at time.Time
	for ip, st := range g.fails {
		if at.IsZero() || st.first.Before(at) {
			oldest, at = ip, st.first
		}
	}
	delete(g.fails, oldest)
}

// ParseAllowList parses a comma-separated list of CIDRs or single addresses.
func ParseAllowList(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if !strings.Contains(f, "/") {
			a, err := netip.ParseAddr(f)
			if err != nil {
				return nil, err
			}
			out = append(out, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(f)
		if err != nil {
			return nil, err
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// setSecurityHeaders applies to every response; the UI and preview routes add
// their own Content-Security-Policy.
func setSecurityHeaders(h http.Header) {
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
}
