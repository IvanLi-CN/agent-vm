package lifecycle

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/state"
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

// countBacklogRows reads the durable file directly: one query instead of one
// GetOperation per seeded row.
func countBacklogRows(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM operations WHERE operation_id LIKE 'backlog-%'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// seedBacklogOperations writes the whole backlog in one statement. Recording
// each row through RecordOperation would cost one fsync per row, which says
// nothing about the sweep and makes the test time-bound rather than
// behavior-bound.
func seedBacklogOperations(t *testing.T, f *scopedFixture, count int) {
	t.Helper()
	db, err := sql.Open("sqlite", f.store.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	response, err := json.Marshal(map[string]any{"outcome": "success"})
	if err != nil {
		t.Fatal(err)
	}
	createdAt := nowString(f.now.Add(-60 * 24 * time.Hour))
	values := make([]string, 0, count)
	args := make([]any, 0, count*5)
	for index := range count {
		values = append(values, "(?, 'release', ?, 5, ?, ?)")
		args = append(args, fmt.Sprintf("backlog-%04d", index), "backlog-session", string(response), createdAt)
	}
	statement := "INSERT INTO operations(operation_id, action, session_id, generation, response_json, created_at) VALUES " + strings.Join(values, ", ")
	if _, err := db.ExecContext(context.Background(), statement, args...); err != nil {
		t.Fatal(err)
	}
}

// TestAgeGCMaintenanceDrainsBacklogAcrossBoundedPasses proves the retention
// sweep keeps working through a backlog, not that it finishes inside one
// maintenance budget. A single pass is bounded by the page budget and by the
// maintenance deadline, so on a slow host it legitimately stops early; what
// must hold is that each pass deletes at most the bound, makes progress, and
// that the persisted cursor lets later passes finish the job.
func TestAgeGCMaintenanceDrainsBacklogAcrossBoundedPasses(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	// More than one pass bound, so the cursor-driven multi-pass path is the
	// path under test on every host, not only on a slow one.
	const backlog = historyRecyclePages*state.HistoryRecyclePageSize + 500
	const perPassBound = historyRecyclePages * state.HistoryRecyclePageSize
	seedBacklogOperations(t, f, backlog)
	if got := countBacklogRows(t, f.store.Path()); got != backlog {
		t.Fatalf("seeded %d backlog rows, want %d", got, backlog)
	}

	remaining := backlog
	for pass := 1; pass <= 40 && remaining > 0; pass++ {
		before := remaining
		// A sweep runs at most once an hour, so each simulated pass advances
		// the clock past the throttle window.
		f.now = f.now.Add(time.Hour + time.Second)
		if err := f.service.RunMaintenance(ctx, maintenanceAgeGCLane); err != nil {
			t.Fatal(err)
		}
		remaining = countBacklogRows(t, f.store.Path())
		if deleted := before - remaining; deleted > perPassBound {
			t.Fatalf("pass %d deleted %d rows, over the %d-row pass bound", pass, deleted, perPassBound)
		}
		if remaining == before {
			t.Fatalf("pass %d made no progress with %d rows left; the cursor did not advance", pass, remaining)
		}
	}
	if remaining != 0 {
		t.Fatalf("%d of %d backlog rows survived the bounded passes", remaining, backlog)
	}
}
