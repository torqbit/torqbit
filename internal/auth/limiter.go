package auth

import (
	"fmt"
	"net/netip"
	"sync"
	"time"
)

const (
	maxFailures   = 10
	failureWindow = 15 * time.Minute
	maxClients    = 10_000
)

// TooManyAttempts is returned after too many failed logins.
type TooManyAttempts struct{ RetryAfter time.Duration }

func (e TooManyAttempts) Error() string {
	return fmt.Sprintf("too many failed attempts; try again in %d minutes", int(e.RetryAfter/time.Minute)+1)
}

// limiter allows maxFailures failed logins per client and window.
type limiter struct {
	mu      sync.Mutex
	clients map[string]*window
}

type window struct {
	n     int
	until time.Time
}

// take counts an attempt, or returns how long the client has to wait.
func (l *limiter) take(client string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.clients[client]
	if w == nil || !now.Before(w.until) {
		if len(l.clients) >= maxClients {
			for k, w := range l.clients {
				if !now.Before(w.until) {
					delete(l.clients, k)
				}
			}
			if len(l.clients) >= maxClients {
				return failureWindow // under attack; do not grow without limit
			}
		}
		if l.clients == nil {
			l.clients = map[string]*window{}
		}
		w = &window{until: now.Add(failureWindow)}
		l.clients[client] = w
	}
	if w.n >= maxFailures {
		return w.until.Sub(now)
	}
	w.n++
	return 0
}

func (l *limiter) reset(client string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.clients, client)
}

// clientKey groups IPv6 addresses by /64, which one client usually controls.
func clientKey(remoteAddr string) string {
	ap, err := netip.ParseAddrPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	a := ap.Addr().Unmap().WithZone("")
	if a.Is6() {
		if p, err := a.Prefix(64); err == nil {
			return p.String()
		}
	}
	return a.String()
}
