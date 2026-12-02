package policy

import (
	"context"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// ManagerOptions configures a policy hot-reload manager.
type ManagerOptions struct {
	// Path is the policy file. An empty path leaves the built-in default
	// policy active and disables reloading.
	Path string
	// Interval is the polling interval for file changes. Defaults to 2s.
	Interval time.Duration
	Logger   *slog.Logger
}

// Manager keeps the current policy snapshot and reloads it when the file
// changes. Readers call Current once per request and use that immutable
// snapshot for the whole request.
type Manager struct {
	path     string
	interval time.Duration
	logger   *slog.Logger
	current  atomic.Pointer[Snapshot]

	mu      sync.Mutex
	modTime time.Time
	size    int64
}

// NewManager loads the policy file, failing when it is invalid or unreadable.
func NewManager(opts ManagerOptions) (*Manager, error) {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	interval := opts.Interval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	manager := &Manager{path: opts.Path, interval: interval, logger: logger}
	if opts.Path == "" {
		manager.current.Store(Default())
		return manager, nil
	}
	snapshot, err := LoadFile(opts.Path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(opts.Path)
	if err != nil {
		return nil, err
	}
	manager.current.Store(snapshot)
	manager.modTime = info.ModTime()
	manager.size = info.Size()
	return manager, nil
}

// NewStatic returns a manager that never reloads. It is used by tests and by
// callers that already hold a parsed snapshot.
func NewStatic(snapshot *Snapshot) *Manager {
	if snapshot == nil {
		snapshot = Default()
	}
	manager := &Manager{logger: slog.Default(), interval: time.Second}
	manager.current.Store(snapshot)
	return manager
}

// Current returns the active snapshot. It is never nil.
func (m *Manager) Current() *Snapshot {
	if m == nil {
		return Default()
	}
	if snapshot := m.current.Load(); snapshot != nil {
		return snapshot
	}
	return Default()
}

// Run polls the policy file until ctx is canceled. A failed reload keeps the
// previous snapshot active and logs the error.
func (m *Manager) Run(ctx context.Context) {
	if m == nil || m.path == "" {
		return
	}
	ticker := time.NewTicker(m.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.reloadIfChanged()
		}
	}
}

// Reload forces a reload regardless of the file modification time. SIGHUP uses
// it for the kill switch.
func (m *Manager) Reload() error {
	if m == nil || m.path == "" {
		return nil
	}
	snapshot, err := LoadFile(m.path)
	if err != nil {
		return err
	}
	info, err := os.Stat(m.path)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.current.Store(snapshot)
	m.modTime = info.ModTime()
	m.size = info.Size()
	m.mu.Unlock()
	return nil
}

func (m *Manager) reloadIfChanged() {
	info, err := os.Stat(m.path)
	if err != nil {
		m.logger.Warn("policy file is not readable; keeping the previous policy", "path", m.path, "error", err)
		return
	}

	m.mu.Lock()
	changed := !info.ModTime().Equal(m.modTime) || info.Size() != m.size
	if changed {
		// Record the new fingerprint even if parsing fails, so an invalid file
		// is not reparsed on every tick.
		m.modTime = info.ModTime()
		m.size = info.Size()
	}
	m.mu.Unlock()
	if !changed {
		return
	}

	if err := m.Reload(); err != nil {
		m.logger.Error("policy reload failed; keeping the previous policy", "path", m.path, "error", err)
		return
	}
	m.logger.Info("policy reloaded", "snapshot", m.Current().Describe())
}
