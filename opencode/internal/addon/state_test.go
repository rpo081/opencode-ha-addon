package addon

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStoreLifecycle(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	store, err := NewStore(path)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if got := store.Snapshot(); got != nil {
		t.Fatalf("fresh store snapshot = %+v, want nil", got)
	}

	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	info := ServerInfo{Version: "2.6.7", Hostname: "server", URLs: []string{"http://server:4096"}}
	conn, err := store.SetConnection("http://server:4096", "pair", "super-secret-token", info, now)
	if err != nil {
		t.Fatalf("SetConnection: %v", err)
	}
	if conn.Generation == 0 || conn.Secret != "super-secret-token" || conn.BaseURL != "http://server:4096" {
		t.Fatalf("unexpected connection: %+v", conn)
	}

	stat, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat state: %v", err)
	}
	if perm := stat.Mode().Perm(); perm != 0o600 {
		t.Fatalf("state permissions = %o, want 600", perm)
	}

	// Snapshots must not expose mutable slices to callers.
	snap := store.Snapshot()
	snap.Server.URLs[0] = "mutated"
	snap.Secret = "mutated"
	again := store.Snapshot()
	if again.Secret != "super-secret-token" || again.Server.URLs[0] != "http://server:4096" {
		t.Fatalf("store state was mutated through snapshot: %+v", again)
	}

	// Reload from disk.
	reloaded, err := NewStore(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := reloaded.Snapshot(); got == nil || got.Secret != "super-secret-token" || got.Generation != conn.Generation {
		t.Fatalf("reloaded snapshot = %+v", got)
	}

	// Repair marking only applies to the current generation.
	changed, err := store.MarkRepair(conn.Generation+12345, "rejected")
	if err != nil || changed {
		t.Fatalf("MarkRepair with stale generation = %v, %v; want false, nil", changed, err)
	}
	changed, err = store.MarkRepair(conn.Generation, "rejected")
	if err != nil || !changed {
		t.Fatalf("MarkRepair = %v, %v; want true, nil", changed, err)
	}
	if got := store.Snapshot(); got == nil || !got.NeedsRepair || got.RepairReason != "rejected" {
		t.Fatalf("snapshot after repair = %+v", got)
	}
	changed, err = store.MarkRepair(conn.Generation, "again")
	if err != nil || changed {
		t.Fatalf("second MarkRepair = %v, %v; want false, nil", changed, err)
	}

	// Even with a clock that goes backwards, a new connection gets a strictly
	// larger generation, so stale in-flight responses cannot affect it.
	conn2, err := store.SetConnection("http://other:4096", "password", "pw", ServerInfo{Version: "2.6.8"}, now.Add(-time.Hour))
	if err != nil {
		t.Fatalf("SetConnection 2: %v", err)
	}
	if conn2.Generation <= conn.Generation {
		t.Fatalf("generation did not increase: %d <= %d", conn2.Generation, conn.Generation)
	}
	if conn2.NeedsRepair || conn2.RepairReason != "" {
		t.Fatalf("new connection unexpectedly needs repair: %+v", conn2)
	}

	if err := store.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if got := store.Snapshot(); got != nil {
		t.Fatalf("snapshot after clear = %+v, want nil", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("state file still exists after Clear: %v", err)
	}
	if err := store.Clear(); err != nil {
		t.Fatalf("second Clear: %v", err)
	}

	_, err = store.SetConnection("", "pair", "x", ServerInfo{}, now)
	if err == nil {
		t.Fatal("SetConnection with empty URL unexpectedly succeeded")
	}
}

func TestStoreRejectsCorruptState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(path); err == nil {
		t.Fatal("NewStore accepted corrupt JSON")
	}

	if err := os.WriteFile(path, []byte(`{"version":99,"connection":{"generation":1,"base_url":"http://x","secret":"s","auth_mode":"pair"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(path); err == nil {
		t.Fatal("NewStore accepted an unsupported state version")
	}

	if err := os.WriteFile(path, []byte(`{"version":1,"connection":{"generation":1,"base_url":"http://x","auth_mode":"pair"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(path); err == nil {
		t.Fatal("NewStore accepted an incomplete connection")
	}
}

func TestWriteStateReplacesFileWithOwnerOnlyPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeStateFile(path, persistedState{Version: stateVersion}); err != nil {
		t.Fatalf("writeStateFile: %v", err)
	}
	stat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := stat.Mode().Perm(); perm != 0o600 {
		t.Fatalf("permissions = %o, want 600", perm)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("temporary files left behind: %v", entries)
	}
}
