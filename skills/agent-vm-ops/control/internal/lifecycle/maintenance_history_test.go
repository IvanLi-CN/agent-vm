package lifecycle

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"
)

// backdateHistory moves seeded history rows behind the retention boundary.
// The store only writes current timestamps, so a test that needs an old row
// adjusts it directly in the durable file.
func backdateHistory(t *testing.T, path, statement string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(context.Background(), statement, args...); err != nil {
		t.Fatal(err)
	}
}

func seedFinishedHistory(t *testing.T, f *scopedFixture) string {
	t.Helper()
	ctx := context.Background()
	session := "history-session"
	generation := int64(3)
	if err := f.store.RecordOperation(ctx, "history-finished", "release", &session, &generation, map[string]any{"outcome": "success"}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Audit(ctx, "release", "history-task", session, "success", &generation, map[string]any{"phase": "dispatch"}); err != nil {
		t.Fatal(err)
	}
	old := nowString(f.now.Add(-60 * 24 * time.Hour))
	backdateHistory(t, f.store.Path(), "UPDATE operations SET created_at = ? WHERE operation_id = 'history-finished'", old)
	backdateHistory(t, f.store.Path(), "UPDATE audit SET created_at = ? WHERE task_id = 'history-task'", old)
	return old
}

func TestAgeGCMaintenanceRecyclesFinishedHistoryUnderControllerLease(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	seedFinishedHistory(t, f)
	before, err := f.store.AuditSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if before.Operations["release|success|dispatch"] != 1 {
		t.Fatalf("seeded audit summary = %#v", before.Operations)
	}

	if err := f.service.RunMaintenance(ctx, maintenanceAgeGCLane); err != nil {
		t.Fatal(err)
	}
	operation, err := f.store.GetOperation(ctx, "history-finished")
	if err != nil {
		t.Fatal(err)
	}
	if operation != nil {
		t.Fatalf("finished journal row survived the age-GC retention sweep: %#v", operation)
	}
	after, err := f.store.AuditSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.Operations["release|success|dispatch"] != 0 {
		t.Fatalf("finished audit row survived the age-GC retention sweep: %#v", after.Operations)
	}
}

func TestAgeGCMaintenanceSkipsHistoryRecyclingWithoutControllerLease(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	seedFinishedHistory(t, f)
	f.service.SetMutationGate(func() bool { return false })

	if err := f.service.RunMaintenance(ctx, maintenanceAgeGCLane); err == nil {
		t.Fatal("maintenance ran without a controller lease")
	}
	operation, err := f.store.GetOperation(ctx, "history-finished")
	if err != nil {
		t.Fatal(err)
	}
	if operation == nil {
		t.Fatal("history was recycled by a slot that does not own the controller lease")
	}
}

func TestAgeGCMaintenanceKeepsUnreconciledUnknownHistory(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	session := "unknown-session"
	generation := int64(4)
	if err := f.store.RecordOperation(ctx, "history-unknown", "acquire", &session, &generation, map[string]any{
		"outcome": "error", "error": map[string]any{"code": "operation_outcome_unknown"},
	}); err != nil {
		t.Fatal(err)
	}
	backdateHistory(t, f.store.Path(), "UPDATE operations SET created_at = ? WHERE operation_id = 'history-unknown'", nowString(f.now.Add(-60*24*time.Hour)))

	if err := f.service.RunMaintenance(ctx, maintenanceAgeGCLane); err != nil {
		t.Fatal(err)
	}
	operation, err := f.store.GetOperation(ctx, "history-unknown")
	if err != nil || operation == nil {
		t.Fatalf("unreconciled unknown journal row was recycled: %#v %v", operation, err)
	}
	control, _ := operation.Response["error"].(map[string]any)
	if code, _ := control["code"].(string); code != "operation_outcome_unknown" {
		t.Fatalf("unknown journal row lost its recovery evidence: %#v", operation.Response)
	}
}

func TestAgeGCMaintenanceDrainsBacklogLargerThanOnePage(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	session := "backlog-session"
	generation := int64(5)
	const backlog = 1000
	old := nowString(f.now.Add(-60 * 24 * time.Hour))
	for index := range backlog {
		id := fmt.Sprintf("backlog-%04d", index)
		if err := f.store.RecordOperation(ctx, id, "release", &session, &generation, map[string]any{"outcome": "success"}); err != nil {
			t.Fatal(err)
		}
	}
	backdateHistory(t, f.store.Path(), "UPDATE operations SET created_at = ? WHERE operation_id LIKE 'backlog-%'", old)

	if err := f.service.RunMaintenance(ctx, maintenanceAgeGCLane); err != nil {
		t.Fatal(err)
	}
	remaining := 0
	for index := range backlog {
		operation, err := f.store.GetOperation(ctx, fmt.Sprintf("backlog-%04d", index))
		if err != nil {
			t.Fatal(err)
		}
		if operation != nil {
			remaining++
		}
	}
	if remaining != 0 {
		t.Fatalf("%d of %d backlog rows survived one sweep", remaining, backlog)
	}
}
