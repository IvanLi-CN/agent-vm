package state

import (
	"context"
	"database/sql"
	"testing"
)

// The migration gate must read the reconciled marker the same way history
// recycling does: an operator-marked unknown row no longer blocks a SQLite
// migration, while an unmarked one still does. Each scenario seeds exactly one
// row, so the count names the branch that produced it; an aggregate over mixed
// rows would also pass with the predicate inverted or with the wrong error
// class counted.
func TestMigrationGateHonoursReconciledUnknownOperations(t *testing.T) {
	unknown := func() map[string]any {
		return map[string]any{"outcome": "error", "error": map[string]any{"code": "operation_outcome_unknown"}}
	}
	withMarker := func(marker any) map[string]any {
		response := unknown()
		response["_historical_reconciled"] = marker
		return response
	}
	for _, testCase := range []struct {
		name     string
		response map[string]any
		blocking int
	}{
		{
			name:     "an unmarked unknown blocks migration",
			response: unknown(),
			blocking: 1,
		},
		{
			name:     "a reconciled unknown is settled",
			response: withMarker(map[string]any{"status": "reconciled", "basis": "operator-authorized-native-quiescence"}),
			blocking: 0,
		},
		{
			name:     "a null marker is not a reconciliation",
			response: withMarker(nil),
			blocking: 1,
		},
		{
			name:     "another error class does not block",
			response: map[string]any{"outcome": "error", "error": map[string]any{"code": "lease_released"}},
			blocking: 0,
		},
		{
			name:     "a pending operation blocks migration",
			response: map[string]any{"outcome": "pending"},
			blocking: 1,
		},
		{
			name:     "a success does not block",
			response: map[string]any{"outcome": "success"},
			blocking: 0,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			store := openRetentionStore(t)
			seedOperation(t, store, "operation", "session-1", "2026-12-07T00:00:00Z", testCase.response)
			db, err := sql.Open("sqlite", store.Path())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			blocking, err := countMigrationBlockingOperations(context.Background(), db)
			if err != nil {
				t.Fatal(err)
			}
			if blocking != testCase.blocking {
				t.Fatalf("migration blocking operations = %d, want %d for %s", blocking, testCase.blocking, testCase.name)
			}
		})
	}
}
