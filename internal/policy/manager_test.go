package policy

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writePolicy(t *testing.T, path, document string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(document), 0o600); err != nil {
		t.Fatalf("write policy: %v", err)
	}
	// Ensure a subsequent write changes the modification time even on
	// filesystems with coarse timestamps.
	future := time.Now().Add(time.Duration(len(document)) * time.Millisecond)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatalf("touch policy: %v", err)
	}
}

func TestManagerReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.yaml")
	writePolicy(t, path, "read_only: false\n")
	manager, err := NewManager(ManagerOptions{Path: path, Logger: silentLogger()})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if manager.Current().ReadOnly {
		t.Fatal("policy should start writable")
	}

	writePolicy(t, path, "read_only: true\n")
	if err := manager.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if !manager.Current().ReadOnly {
		t.Fatal("policy reload did not apply the kill switch")
	}
}

func TestManagerReloadKeepsPreviousOnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.yaml")
	writePolicy(t, path, "read_only: true\n")
	manager, err := NewManager(ManagerOptions{Path: path, Logger: silentLogger()})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := os.WriteFile(path, []byte("bogus: true\n"), 0o600); err != nil {
		t.Fatalf("write invalid policy: %v", err)
	}
	if err := manager.Reload(); err == nil {
		t.Fatal("Reload should reject an invalid policy")
	}
	if !manager.Current().ReadOnly {
		t.Fatal("invalid reload replaced the previous policy")
	}
}

func TestManagerRunPicksUpChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.yaml")
	writePolicy(t, path, "read_only: false\n")
	manager, err := NewManager(ManagerOptions{Path: path, Interval: 10 * time.Millisecond, Logger: silentLogger()})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go manager.Run(ctx)

	writePolicy(t, path, "read_only: true\n")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if manager.Current().ReadOnly {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("manager did not reload the policy")
}

func TestNewManagerMissingFile(t *testing.T) {
	if _, err := NewManager(ManagerOptions{Path: filepath.Join(t.TempDir(), "missing.yaml")}); err == nil {
		t.Fatal("NewManager should fail for a missing policy file")
	}
}

func TestNewManagerWithoutPathUsesDefault(t *testing.T) {
	manager, err := NewManager(ManagerOptions{})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if manager.Current().Defaults.Send != ActionDeny {
		t.Fatalf("default send = %q", manager.Current().Defaults.Send)
	}
}

func silentLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
