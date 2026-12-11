package gateway

import (
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	authWindow      = 5 * time.Minute
	authMaxFailures = 10
	authBlockFor    = 15 * time.Minute
	authMaxEntries  = 4096
)

// authLimiter blocks a client IP for a while after it repeats bad API keys.
// The window slides: only failures inside authWindow count, and a blocked IP
// leaves the block alone for authBlockFor. The map is bounded so a caller
// with many source addresses cannot grow it without limit.
type authLimiter struct {
	mu          sync.Mutex
	now         func() time.Time
	failures    map[string]*authFailures
	window      time.Duration
	maxFailures int
	blockFor    time.Duration
	maxEntries  int
}

type authFailures struct {
	times        []time.Time
	lastSeen     time.Time
	blockedUntil time.Time
}

func newAuthLimiter(now func() time.Time) *authLimiter {
	if now == nil {
		now = time.Now
	}
	return &authLimiter{
		now:         now,
		failures:    make(map[string]*authFailures),
		window:      authWindow,
		maxFailures: authMaxFailures,
		blockFor:    authBlockFor,
		maxEntries:  authMaxEntries,
	}
}

// isLoopbackIP reports whether ip is a direct loopback address. Local
// processes (TUI, CLI, local browser) share 127.0.0.1/::1 and should not lock
// each other out; proxied remote clients carry CF-Connecting-IP or
// X-Forwarded-For and resolve to their non-loopback IP in clientIP.
func isLoopbackIP(ip string) bool {
	parsed := net.ParseIP(strings.TrimSpace(ip))
	return parsed != nil && parsed.IsLoopback()
}

// block reports how long the IP must wait and whether it is blocked.
func (l *authLimiter) block(ip string) (time.Duration, bool) {
	if isLoopbackIP(ip) {
		return 0, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	f, ok := l.failures[ip]
	if !ok {
		return 0, false
	}
	now := l.now()
	if !f.blockedUntil.IsZero() {
		if now.Before(f.blockedUntil) {
			return f.blockedUntil.Sub(now), true
		}
		f.blockedUntil = time.Time{}
	}
	return 0, false
}

// recordFailure counts one bad key for the IP and starts a block once it
// reaches the limit inside the window.
func (l *authLimiter) recordFailure(ip string) {
	if isLoopbackIP(ip) {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	f, ok := l.failures[ip]
	if !ok {
		l.makeRoom(now)
		f = &authFailures{}
		l.failures[ip] = f
	}
	f.lastSeen = now
	f.blockedUntil = time.Time{}
	f.times = append(f.times, now)
	cutoff := now.Add(-l.window)
	kept := f.times[:0]
	for _, ts := range f.times {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	f.times = kept
	if len(f.times) >= l.maxFailures {
		f.blockedUntil = now.Add(l.blockFor)
		f.times = nil
	}
}

// clear forgets an IP's failures after a request authenticates.
func (l *authLimiter) clear(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, ip)
}

// makeRoom drops expired entries, then the least recently seen, so the map
// cannot grow past maxEntries. The caller holds the lock.
func (l *authLimiter) makeRoom(now time.Time) {
	if len(l.failures) < l.maxEntries {
		return
	}
	cutoff := now.Add(-l.window)
	for ip, f := range l.failures {
		expired := f.blockedUntil.IsZero() || !now.Before(f.blockedUntil)
		if expired && f.lastSeen.Before(cutoff) {
			delete(l.failures, ip)
		}
	}
	for len(l.failures) >= l.maxEntries {
		var oldestIP string
		var oldest time.Time
		for ip, f := range l.failures {
			if oldestIP == "" || f.lastSeen.Before(oldest) {
				oldestIP, oldest = ip, f.lastSeen
			}
		}
		delete(l.failures, oldestIP)
	}
}

// isForwardableClientIP reports whether ip is a valid, non-loopback,
// non-private client address that a local reverse proxy may forward.
// Rejecting loopback, private, link-local, and unspecified addresses prevents
// spoofed headers from downgrading a request to loopback or picking an internal
// proxy hop out of an X-Forwarded-For chain.
func isForwardableClientIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	return !ip.IsLoopback() &&
		!ip.IsPrivate() &&
		!ip.IsLinkLocalUnicast() &&
		!ip.IsLinkLocalMulticast() &&
		!ip.IsUnspecified()
}

// clientIP returns the address a request came from. A loopback peer may be a
// local reverse proxy (cloudflared, Tailscale, nginx), so its forwarded
// headers are inspected for a non-loopback, non-private client IP:
// CF-Connecting-IP first, then the rightmost eligible entry across
// X-Forwarded-For headers (so client-supplied leftmost entries cannot spoof
// loopback or rotate IPs). If no forwarded header yields a usable client IP,
// clientIP falls back to the peer address. Any non-loopback peer is the client
// itself and its forwarded headers are always ignored.
func clientIP(r *http.Request) string {
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(strings.TrimSpace(host))
	if ip == nil {
		return strings.TrimSpace(host)
	}
	if !ip.IsLoopback() {
		return ip.String()
	}
	if v := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); v != "" {
		if pip := net.ParseIP(v); isForwardableClientIP(pip) {
			return pip.String()
		}
	}
	if xffs := r.Header.Values("X-Forwarded-For"); len(xffs) > 0 {
		for j := len(xffs) - 1; j >= 0; j-- {
			parts := strings.Split(xffs[j], ",")
			for i := len(parts) - 1; i >= 0; i-- {
				if pip := net.ParseIP(strings.TrimSpace(parts[i])); isForwardableClientIP(pip) {
					return pip.String()
				}
			}
		}
	}
	return ip.String()
}

// blockedResponse rejects a request from a blocked IP with 429.
func (s *Server) blockedResponse(w http.ResponseWriter, r *http.Request, wait time.Duration) {
	secs := max(int(wait.Seconds()), 1)
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	msg := fmt.Sprintf("Too many failed API key attempts. Try again in %d seconds.", secs)
	if r.URL.Path == "/v1/messages" {
		writeAnthropicError(w, http.StatusTooManyRequests, "rate_limit_error", msg)
		return
	}
	writeOpenAIError(w, http.StatusTooManyRequests, "rate_limit_exceeded", msg)
}
