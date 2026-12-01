package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func openRetentionStore(t *testing.T) *Store {
	t.Helper()
	store, err := OpenForTest(filepath.Join(t.TempDir(), "retention.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func seedOperation(t *testing.T, store *Store, id, session, createdAt string, response map[string]any) {
	t.Helper()
	raw, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	var sessionArg any
	if session != "" {
		sessionArg = session
	}
	if err := store.withWrite(context.Background(), func(tx *Tx) error {
		_, err := tx.exec("INSERT INTO operations(operation_id, action, session_id, generation, response_json, created_at) VALUES(?, 'acquire', ?, 1, ?, ?)", id, sessionArg, string(raw), createdAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func seedAudit(t *testing.T, store *Store, createdAt string, detail map[string]any) {
	t.Helper()
	raw, err := json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.withWrite(context.Background(), func(tx *Tx) error {
		_, err := tx.exec("INSERT INTO audit(action, task_id, session_id, generation, outcome, detail_json, created_at) VALUES('acquire', NULL, NULL, 1, 'success', ?, ?)", string(raw), createdAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func seedManagementOperation(t *testing.T, store *Store, id, status, updatedAt string) {
	t.Helper()
	if err := store.withWrite(context.Background(), func(tx *Tx) error {
		_, err := tx.exec(`INSERT INTO management_operations(operation_id, action, target_kind, target_id, actor, reason, phase, status, request_json, result_json, error_json, created_at, updated_at)
VALUES(?, 'vm_action', 'vm', 'target', 'operator', 'reason', 'completed', ?, '{}', NULL, NULL, ?, ?)`, id, status, updatedAt, updatedAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func seedManagementAudit(t *testing.T, store *Store, id, operationID, occurredAt string) {
	t.Helper()
	seedManagementAuditAction(t, store, id, operationID, "vm_action", occurredAt)
}

func seedManagementAuditAction(t *testing.T, store *Store, id, operationID, action, occurredAt string) {
	t.Helper()
	var operationArg any
	if operationID != "" {
		operationArg = operationID
	}
	if err := store.withWrite(context.Background(), func(tx *Tx) error {
		_, err := tx.exec(`INSERT INTO management_audit(event_id, operation_id, action, actor, reason, target_json, outcome, phase, detail_json, occurred_at)
VALUES(?, ?, ?, 'operator', 'reason', '{}', 'succeeded', 'completed', NULL, ?)`, id, operationArg, action, occurredAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func historyCounts(t *testing.T, store *Store) HistoryRecycled {
	t.Helper()
	ctx := context.Background()
	var counts HistoryRecycled
	err := store.withRead(ctx, func(conn *sql.Conn) error {
		for _, entry := range []struct {
			query  string
			target *int64
		}{
			{"SELECT COUNT(*) FROM operations", &counts.Operations},
			{"SELECT COUNT(*) FROM audit", &counts.Audit},
			{"SELECT COUNT(*) FROM management_operations", &counts.ManagementOperations},
			{"SELECT COUNT(*) FROM management_audit", &counts.ManagementAudit},
		} {
			if err := conn.QueryRowContext(ctx, entry.query).Scan(entry.target); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return counts
}

func TestRecycleFinishedHistoryRespectsRetentionBoundary(t *testing.T) {
	store := openRetentionStore(t)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	retention := 30 * 24 * time.Hour
	cutoff := now.Add(-retention)
	seedOperation(t, store, "old", "s-old", cutoff.Add(-time.Nanosecond).Format(time.RFC3339Nano), map[string]any{"outcome": "success"})
	seedOperation(t, store, "boundary", "s-boundary", cutoff.Format(time.RFC3339Nano), map[string]any{"outcome": "success"})
	seedOperation(t, store, "fresh", "s-fresh", cutoff.Add(time.Hour).Format(time.RFC3339Nano), map[string]any{"outcome": "success"})

	recycled, err := store.RecycleFinishedHistory(context.Background(), now, retention, 0)
	if err != nil {
		t.Fatal(err)
	}
	if recycled.Operations != 1 {
		t.Fatalf("recycled operations = %d, want 1", recycled.Operations)
	}
	for id, wantPresent := range map[string]bool{"old": false, "boundary": true, "fresh": true} {
		operation, err := store.GetOperation(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if (operation != nil) != wantPresent {
			t.Fatalf("operation %s present=%t, want %t", id, operation != nil, wantPresent)
		}
	}
}

func TestRecycleFinishedHistoryKeepsPendingAndUnreconciledUnknown(t *testing.T) {
	store := openRetentionStore(t)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	retention := 30 * 24 * time.Hour
	old := now.Add(-60 * 24 * time.Hour).Format(time.RFC3339Nano)
	unknown := map[string]any{"outcome": "error", "error": map[string]any{"code": "operation_outcome_unknown"}}
	reconciled := map[string]any{"outcome": "error", "error": map[string]any{"code": "operation_outcome_unknown"}, "_historical_reconciled": map[string]any{"status": "reconciled"}}
	seedOperation(t, store, "pending", "s-pending", old, map[string]any{"outcome": "pending"})
	seedOperation(t, store, "unknown", "s-unknown", old, unknown)
	seedOperation(t, store, "unknown-reconciled", "s-unknown-reconciled", old, reconciled)
	seedOperation(t, store, "failed", "s-failed", old, map[string]any{"outcome": "error", "error": map[string]any{"code": "native_failed"}})

	recycled, err := store.RecycleFinishedHistory(context.Background(), now, retention, 0)
	if err != nil {
		t.Fatal(err)
	}
	if recycled.Operations != 2 {
		t.Fatalf("recycled operations = %d, want 2", recycled.Operations)
	}
	for id, wantPresent := range map[string]bool{
		"pending": true, "unknown": true, "unknown-reconciled": false, "failed": false,
	} {
		operation, err := store.GetOperation(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if (operation != nil) != wantPresent {
			t.Fatalf("operation %s present=%t, want %t", id, operation != nil, wantPresent)
		}
	}
}

func TestRecycleFinishedHistoryKeepsWitnessForPendingSession(t *testing.T) {
	store := openRetentionStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	retention := 30 * 24 * time.Hour
	old := now.Add(-60 * 24 * time.Hour).Format(time.RFC3339Nano)
	seedOperation(t, store, "pending", "shared", old, map[string]any{"outcome": "pending"})
	seedOperation(t, store, "witness", "shared", old, map[string]any{"outcome": "success"})

	if _, err := store.RecycleFinishedHistory(ctx, now, retention, 0); err != nil {
		t.Fatal(err)
	}
	witness, err := store.GetOperation(ctx, "witness")
	if err != nil || witness == nil {
		t.Fatalf("later successful witness was recycled while a pending intent still needs it: %v", err)
	}
	later, err := store.HasLaterSuccessfulSessionOperation(ctx, "pending")
	if err != nil || !later {
		t.Fatalf("witness lookup broke after recycling: %t %v", later, err)
	}

	if err := store.RecordOperation(ctx, "pending", "acquire", new("shared"), new(int64(1)), map[string]any{"outcome": "success"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecycleFinishedHistory(ctx, now, retention, 0); err != nil {
		t.Fatal(err)
	}
	witness, err = store.GetOperation(ctx, "witness")
	if err != nil || witness != nil {
		t.Fatalf("witness survived after the pending intent was resolved: %#v %v", witness, err)
	}
}

func TestRecycleFinishedHistoryBatchesBounded(t *testing.T) {
	store := openRetentionStore(t)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	retention := 30 * 24 * time.Hour
	old := now.Add(-60 * 24 * time.Hour).Format(time.RFC3339Nano)
	const seeded = 12
	for index := range seeded {
		suffix := fmt.Sprintf("%02d", index)
		seedOperation(t, store, "op-"+suffix, "session-"+suffix, old, map[string]any{"outcome": "success"})
	}
	var total int64
	for round := range seeded {
		recycled, err := store.RecycleFinishedHistory(context.Background(), now, retention, 5)
		if err != nil {
			t.Fatal(err)
		}
		if recycled.Operations > 5 {
			t.Fatalf("round %d deleted %d rows, want at most 5", round, recycled.Operations)
		}
		total += recycled.Operations
		if total == seeded {
			break
		}
	}
	if total != seeded {
		t.Fatalf("bounded rounds deleted %d of %d rows", total, seeded)
	}
	if counts := historyCounts(t, store); counts.Operations != 0 {
		t.Fatalf("operations remaining = %d, want 0", counts.Operations)
	}
}

func TestRecycleFinishedHistoryRecyclesTerminalManagementRows(t *testing.T) {
	store := openRetentionStore(t)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	retention := 30 * 24 * time.Hour
	old := now.Add(-60 * 24 * time.Hour).Format(time.RFC3339Nano)
	for _, status := range []string{"succeeded", "failed"} {
		seedManagementOperation(t, store, "terminal-"+status, status, old)
		seedManagementAudit(t, store, "audit-"+status, "terminal-"+status, old)
	}
	// A finalized-but-unreconciled native effect is an input to the migration
	// gate, so it and its audit trail are retained rather than aged out.
	seedManagementOperation(t, store, "terminal-outcome_unknown", "outcome_unknown", old)
	seedManagementAudit(t, store, "audit-outcome_unknown", "terminal-outcome_unknown", old)
	for _, status := range []string{"awaiting_upload", "queued", "running", "reconciling"} {
		seedManagementOperation(t, store, "live-"+status, status, old)
		seedManagementAudit(t, store, "audit-"+status, "live-"+status, old)
	}
	seedOperation(t, store, "unknown-pending", "s-unknown-pending", old, map[string]any{"outcome": "pending"})
	seedAudit(t, store, old, map[string]any{"phase": "dispatch"})
	seedAudit(t, store, old, map[string]any{"phase": "native-worker-quiescence", "operation_id": "unknown-pending"})
	// The revocation proof behind agent_tokens.revoked_at lives in this table
	// and must outlive every retention window.
	seedManagementAuditAction(t, store, "audit-token-revoke", "terminal-succeeded", "token_revoke", old)
	// Rows inside the window must survive whatever the table is.
	fresh := now.Add(-time.Hour).Format(time.RFC3339Nano)
	seedAudit(t, store, fresh, map[string]any{"phase": "dispatch", "run": "fresh"})
	seedManagementOperation(t, store, "fresh-succeeded", "succeeded", fresh)
	seedManagementAudit(t, store, "audit-fresh", "fresh-succeeded", fresh)

	recycled, err := store.RecycleFinishedHistory(context.Background(), now, retention, 0)
	if err != nil {
		t.Fatal(err)
	}
	if recycled.ManagementOperations != 2 || recycled.ManagementAudit != 2 {
		t.Fatalf("recycled management rows = %+v, want 2 operations and 2 audit events", recycled)
	}
	if recycled.Audit != 1 {
		t.Fatalf("recycled audit rows = %d, want 1; recovery evidence for a pending operation must survive", recycled.Audit)
	}
	if operation, err := store.GetManagementOperation(context.Background(), "fresh-succeeded"); err != nil || operation == nil {
		t.Fatalf("terminal management operation inside the window was recycled: %#v %v", operation, err)
	}
	var revocations, freshAudit int
	if err := store.withRead(context.Background(), func(conn *sql.Conn) error {
		if err := conn.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM management_audit WHERE event_id = 'audit-token-revoke'").Scan(&revocations); err != nil {
			return err
		}
		return conn.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM management_audit WHERE event_id = 'audit-fresh'").Scan(&freshAudit)
	}); err != nil {
		t.Fatal(err)
	}
	if revocations != 1 {
		t.Fatal("token_revoke evidence was recycled; agent_tokens.revoked_at loses its durable proof")
	}
	if operation, err := store.GetManagementOperation(context.Background(), "terminal-outcome_unknown"); err != nil || operation == nil {
		t.Fatalf("unreconciled native effect was aged out, clearing the migration blocker: %#v %v", operation, err)
	}
	var unknownAudit int
	if err := store.withRead(context.Background(), func(conn *sql.Conn) error {
		return conn.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM management_audit WHERE event_id = 'audit-outcome_unknown'").Scan(&unknownAudit)
	}); err != nil {
		t.Fatal(err)
	}
	if unknownAudit != 1 {
		t.Fatal("audit trail of an unreconciled native effect was recycled")
	}
	if freshAudit != 1 {
		t.Fatal("management audit inside the retention window was recycled")
	}
	for _, status := range []string{"awaiting_upload", "queued", "running", "reconciling"} {
		operation, err := store.GetManagementOperation(context.Background(), "live-"+status)
		if err != nil || operation == nil {
			t.Fatalf("live management operation %s was recycled: %v", status, err)
		}
	}
	for _, status := range []string{"succeeded", "failed"} {
		operation, err := store.GetManagementOperation(context.Background(), "terminal-"+status)
		if err != nil || operation != nil {
			t.Fatalf("terminal management operation %s survived: %#v %v", status, operation, err)
		}
	}
}

func TestRecycleFinishedHistoryRejectsMissingBoundary(t *testing.T) {
	store := openRetentionStore(t)
	if _, err := store.RecycleFinishedHistory(context.Background(), time.Time{}, time.Hour, 0); err == nil {
		t.Fatal("zero retention boundary was accepted")
	}
	if _, err := store.RecycleFinishedHistory(context.Background(), time.Now(), 0, 0); err == nil {
		t.Fatal("zero retention window was accepted")
	}
}

// TestRecycleFinishedHistoryAdvancesPastProtectedPages pins the reason the
// cursor exists. A page made entirely of protected rows deletes nothing, so a
// scan that restarts from the first row every call would never reach the
// recyclable rows behind it.
func TestRecycleFinishedHistoryAdvancesPastProtectedPages(t *testing.T) {
	store := openRetentionStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	retention := 30 * 24 * time.Hour
	old := now.Add(-60 * 24 * time.Hour).Format(time.RFC3339Nano)
	const protectedRows = 300
	const recyclableRows = 100
	for index := range protectedRows {
		suffix := fmt.Sprintf("%04d", index)
		seedOperation(t, store, "protected-"+suffix, "protected-session-"+suffix, old, map[string]any{"outcome": "pending"})
	}
	for index := range recyclableRows {
		suffix := fmt.Sprintf("%04d", index)
		seedOperation(t, store, "finished-"+suffix, "finished-session-"+suffix, old, map[string]any{"outcome": "success"})
	}

	drained := 0
	for round := 0; round < 20 && drained < recyclableRows; round++ {
		recycled, err := store.RecycleFinishedHistory(ctx, now, retention, 0)
		if err != nil {
			t.Fatal(err)
		}
		drained += int(recycled.Operations)
		if recycled.Total() == 0 && !recycled.More {
			break
		}
	}
	if drained != recyclableRows {
		t.Fatalf("drained %d of %d rows behind %d protected rows; the cursor did not advance past a fully protected page", drained, recyclableRows, protectedRows)
	}
	counts := historyCounts(t, store)
	if counts.Operations != protectedRows {
		t.Fatalf("operations remaining = %d, want the %d pending rows", counts.Operations, protectedRows)
	}
}

// TestRecycleFinishedHistoryKeepsCursorOutOfStateEpoch pins the difference
// between business state and scheduler bookkeeping: advancing the scan window
// over protected rows must not look like a concurrent durable change, while a
// page that deletes rows must.
func TestRecycleFinishedHistoryKeepsCursorOutOfStateEpoch(t *testing.T) {
	store := openRetentionStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	retention := 30 * 24 * time.Hour
	old := now.Add(-60 * 24 * time.Hour).Format(time.RFC3339Nano)
	// One full page of protected rows: the scan advances, nothing is deleted.
	for index := range 200 {
		suffix := fmt.Sprintf("%04d", index)
		seedOperation(t, store, "protected-"+suffix, "protected-session-"+suffix, old, map[string]any{"outcome": "pending"})
	}
	before, err := store.StateEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	recycled, err := store.RecycleFinishedHistory(ctx, now, retention, 0)
	if err != nil {
		t.Fatal(err)
	}
	if recycled.Operations != 0 || !recycled.More {
		t.Fatalf("expected a cursor-only page, got %+v", recycled)
	}
	after, err := store.StateEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("a scan that deleted nothing advanced state_epoch: %q -> %q", before, after)
	}

	// A page that deletes rows is a durable business change.
	seedOperation(t, store, "finished", "finished-session", old, map[string]any{"outcome": "success"})
	if _, err := store.RecycleFinishedHistory(ctx, now, retention, 0); err != nil {
		t.Fatal(err)
	}
	deleted, err := store.StateEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if deleted == after {
		t.Fatal("a page that deleted a finished operation left state_epoch unchanged")
	}
}
