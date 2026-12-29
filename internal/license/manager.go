package license

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"slices"
	"sync"
	"time"
)

const reloadInterval = time.Minute

// Manager holds the current license and follows changes to its file. A
// missing, expired or invalid license is a status, never a startup error.
// It is safe for concurrent use.
type Manager struct {
	path string
	keys map[string]ed25519.PublicKey
	log  *slog.Logger
	now  func() time.Time

	mu      sync.RWMutex
	license *License
	problem string
	logged  State
}

// Open reads the license file. An empty path means there is no license.
func Open(path string, log *slog.Logger) *Manager { return open(path, publicKeys, time.Now, log) }

func open(path string, keys map[string]ed25519.PublicKey, now func() time.Time, log *slog.Logger) *Manager {
	if log == nil {
		log = slog.Default()
	}
	m := &Manager{path: path, keys: keys, now: now, log: log, logged: StateNone}
	m.Reload()
	return m
}

// Has reports whether a paid feature may be used now.
func (m *Manager) Has(f Feature) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.license == nil {
		return false
	}
	s := m.license.state(m.now())
	return (s == StateValid || s == StateGrace) && slices.Contains(m.license.Features, f)
}

// Reload reads the file again. If the new content cannot be used, the
// previous license stays until it runs out by itself.
func (m *Manager) Reload() {
	if m.path == "" {
		return
	}
	l, err := m.read()
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		if p := err.Error(); p != m.problem {
			m.problem = p
			m.log.Warn("cannot use the license file", "path", m.path, "reason", p, "previous_license_kept", m.license != nil)
		}
	} else {
		if m.license != nil && m.license.ID != l.ID {
			m.log.Info("license replaced", "license", l.ID)
		}
		m.license, m.problem = l, ""
	}
	if m.license == nil {
		return
	}
	if s := m.license.state(m.now()); s != m.logged {
		m.logged = s
		level := slog.LevelInfo
		if s != StateValid {
			level = slog.LevelWarn
		}
		m.log.Log(context.Background(), level, "license state", "state", s, "license", m.license.ID, "expires", m.license.ExpiresAt.UTC().Format(time.DateOnly))
	}
}

func (m *Manager) read() (*License, error) {
	f, err := os.Open(m.path)
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return nil, fmt.Errorf("cannot read the file: %w", err)
	}
	defer f.Close()
	// Leave room for surrounding white space; parse enforces the real limit.
	raw, err := io.ReadAll(io.LimitReader(f, maxToken+1024))
	if err != nil {
		return nil, errors.New("cannot read the file")
	}
	return parse(string(raw), m.keys)
}

// Run follows the file until ctx ends. It polls because Kubernetes replaces
// mounted Secrets through symlinks, which file watchers miss.
func (m *Manager) Run(ctx context.Context) {
	if m.path == "" {
		return
	}
	t := time.NewTicker(reloadInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Reload()
		}
	}
}

// Status describes the license now.
func (m *Manager) Status() Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	st := Status{State: StateNone, License: m.license, Problem: m.problem}
	if m.license == nil {
		if m.problem != "" {
			st.State = StateInvalid
		}
		return st
	}
	now, end := m.now(), m.license.ExpiresAt
	st.State = m.license.state(now)
	switch st.State {
	case StateNotYetValid:
		st.Notice = "The license starts on " + day(m.license.NotBefore) + "."
	case StateValid:
		if left := end.Sub(now); left <= renewNotice {
			st.Notice = fmt.Sprintf("The license expires in %d day(s). Renew it to keep enterprise features.", DaysLeft(end, now))
		}
	case StateGrace:
		st.Notice = "The license has expired. Enterprise features stop on " + day(end.Add(GracePeriod)) + "."
	case StateExpired:
		st.Notice = "The license has expired and enterprise features are off. Install a renewed license file to turn them on again."
	}
	return st
}

// DaysLeft counts the days until end, rounded up.
func DaysLeft(end, now time.Time) int { return int(math.Ceil(end.Sub(now).Hours() / 24)) }

func day(t time.Time) string { return t.UTC().Format(time.DateOnly) }
