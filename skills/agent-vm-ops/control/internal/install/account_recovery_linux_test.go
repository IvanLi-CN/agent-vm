package install

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The handoff moves only material a transaction will read: rqlite recovery
// points and migration snapshots. Parked backups beside them belong to no
// transaction, so they keep their owner and must not block the transfer
// (PR #144). Linked entries inside that scope stay fatal, and the refusal
// happens before any ownership changes.
func TestRecoveryOwnershipHandoffPreservesMaterial(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root in an isolated Linux environment")
	}
	parent, err := os.MkdirTemp("/run", "agent-vm-recovery-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(parent) })
	root := filepath.Join(parent, "migration")
	point := filepath.Join(root, "rqlite-recovery", "point-example")
	if err := os.MkdirAll(point, 0700); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(point, "snapshot.sqlite3")
	if err := os.WriteFile(snapshot, []byte("existing snapshot"), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	const uid, gid = 65534, 65534
	assertOwner := func(path string, want uint32) {
		t.Helper()
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Sys().(*syscall.Stat_t).Uid; got != want {
			t.Fatalf("owner of %s is %d, want %d", path, got, want)
		}
	}
	for _, link := range []struct {
		kind string
		link func(string, string) error
	}{{"symlink", os.Symlink}, {"hardlink", os.Link}} {
		bad := filepath.Join(point, "unexpected-"+link.kind)
		if err := link.link(snapshot, bad); err != nil {
			t.Fatal(err)
		}
		if err := transferRecoveryOwnership(t.Context(), root, uid, gid); err == nil {
			t.Fatalf("accepted an in-scope %s recovery file", link.kind)
		}
		assertOwner(root, 0)
		assertOwner(snapshot, 0)
		if err := os.Remove(bad); err != nil {
			t.Fatal(err)
		}
	}
	parked := filepath.Join(root, "bridge-1.9.5")
	if err := os.Mkdir(parked, 0700); err != nil {
		t.Fatal(err)
	}
	parkedBinary := filepath.Join(parked, "agent-vm-server")
	if err := os.WriteFile(parkedBinary, []byte("previous binary"), 0700); err != nil {
		t.Fatal(err)
	}
	stray := filepath.Join(root, "deployd.json.backup")
	if err := os.WriteFile(stray, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := transferRecoveryOwnership(t.Context(), root, uid, gid); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{root, filepath.Dir(point), point, snapshot} {
		assertOwner(path, uid)
	}
	for _, path := range []string{parked, parkedBinary, stray} {
		assertOwner(path, 0)
	}
	after, err := os.Stat(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(snapshot)
	if err != nil || string(content) != "existing snapshot" || !os.SameFile(before, after) ||
		!before.ModTime().Equal(after.ModTime()) || after.Mode() != before.Mode() {
		t.Fatalf("existing recovery material changed: %v", err)
	}
}
