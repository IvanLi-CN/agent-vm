package lifecycle

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/config"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/state"
)

// An idle maintenance round must not touch the state authority: the scheduler
// runs every second, and a write per round advanced state_epoch often enough
// that any observation spanning a round reported itself as inconsistent.
func TestIdleMaintenanceRoundDoesNotAdvanceTheStateEpoch(t *testing.T) {
	store, err := state.OpenForTest(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	clock := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	service := New(store, config.Defaults(), Options{Clock: func() time.Time { return clock }})

	// The first round has to establish the cursor.
	if err := service.RunMaintenance(ctx, maintenanceReconcileLane); err != nil {
		t.Fatal(err)
	}
	established, err := store.StateEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settled, err := store.MaintenanceCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		clock = clock.Add(time.Second)
		if err := service.RunMaintenance(ctx, maintenanceReconcileLane); err != nil {
			t.Fatal(err)
		}
	}
	current, err := store.StateEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if current != established {
		t.Fatalf("idle maintenance rounds advanced the state epoch: %q -> %q", established, current)
	}
	reloaded, err := store.MaintenanceCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Reconcile.UpdatedAt != settled.Reconcile.UpdatedAt {
		t.Fatalf("idle rounds rewrote the stored cursor: %q -> %q", settled.Reconcile.UpdatedAt, reloaded.Reconcile.UpdatedAt)
	}
}

// A round that really advanced the scan cursor must still be persisted.
func TestAdvancingMaintenanceRoundPersistsTheCursor(t *testing.T) {
	store, err := state.OpenForTest(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	// More tasks than one maintenance page, so the second round scans further.
	for index := range 17 {
		id := fmt.Sprintf("task-%02d", index)
		if err := store.InsertTask(ctx, state.Task{TaskID: id, SessionID: "session-" + id, Generation: 1, State: "active", InstanceName: "instance-" + id, ResourcesJSON: `{}`, ResourceReservationJSON: `{}`}); err != nil {
			t.Fatal(err)
		}
	}
	service := New(store, config.Defaults(), Options{Clock: func() time.Time { return now }})
	if err := service.RunMaintenance(ctx, maintenanceReconcileLane); err != nil {
		t.Fatal(err)
	}
	first, err := store.MaintenanceCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := store.StateEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.RunMaintenance(ctx, maintenanceReconcileLane); err != nil {
		t.Fatal(err)
	}
	next, err := store.MaintenanceCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if next.Reconcile.ScanAfterTaskID == first.Reconcile.ScanAfterTaskID {
		t.Fatalf("the scan cursor did not move to the next page: %#v", next.Reconcile)
	}
	after, err := store.StateEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after == epoch {
		t.Fatal("a real cursor advance was not persisted")
	}
}
