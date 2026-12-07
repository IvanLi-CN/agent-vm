package state

import (
	"context"
	"database/sql"
	"testing"
)

// The migration gate must read the reconciled marker the same way history
// recycling does: an operator-marked unknown row no longer blocks a SQLite
// migration, while an unmarked one still does.
func TestMigrationGateHonoursReconciledUnknownOperations(t *testing.T) {
	store := openRetentionStore(t)
	createdAt := "2026-12-07T00:00:00Z"
	unknown := func(extra map[string]any) map[string]any {
		response := map[string]any{"outcome": "error", "error": map[string]any{"code": "operation_outcome_unknown"}}
		for key, value := range extra {
			response[key] = value
		}
		return response
	}
	seedOperation(t, store, "unknown-unreconciled", "session-1", createdAt, unknown(nil))
	seedOperation(t, store, "unknown-reconciled", "session-1", createdAt, unknown(map[string]any{
		"_historical_reconciled": map[string]any{"status": "reconciled", "basis": "operator-authorized-native-quiescence"},
	}))
	seedOperation(t, store, "other-error", "session-1", createdAt, map[string]any{"outcome": "error", "error": map[string]any{"code": "lease_released"}})
	seedOperation(t, store, "still-pending", "session-1", createdAt, map[string]any{"outcome": "pending"})
	seedOperation(t, store, "finished", "session-1", createdAt, map[string]any{"outcome": "success"})

	db, err := sql.Open("sqlite", store.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	blocking, err := countMigrationBlockingOperations(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if blocking != 2 {
		t.Fatalf("migration blocking operations = %d, want 2 (one unreconciled unknown and one pending)", blocking)
	}
}
