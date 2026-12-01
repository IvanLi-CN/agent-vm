package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// historyRecycleCursorKey stores the keyset position of each recycled history
// table. The position advances with the scan even when every row on the page
// is protected, so protected rows cannot starve the rows behind them, and a
// restart resumes the same walk instead of restarting from the oldest row.
const historyRecycleCursorKey = "history_recycle_cursor"

const (
	// HistoryRecyclePageSize bounds how many rows of each history table one
	// recycling transaction examines. The bound matters because every write
	// transaction snapshots the whole mirror and the statement batch scales
	// with the number of changed rows.
	HistoryRecyclePageSize = 128
	historyRecycleMaxPage  = 1024
)

// managementRetainedStates are the management statuses whose rows are never
// recycled. `outcome_unknown` is retained because it is the only durable proof
// that a native effect may have happened: the SQLite→rqlite migration gate
// counts it as a blocker, and no code path resolves it, so deleting it by age
// would silently admit a migration nobody verified. Its audit events are kept
// with the row.
const managementRetainedStates = `('awaiting_upload', 'queued', 'running', 'reconciling', 'outcome_unknown')`

// historyRecycleCursor is one rowid per table. Zero restarts that table from
// its first row on the next run.
type historyRecycleCursor struct {
	Operations           int64 `json:"operations,omitempty"`
	Audit                int64 `json:"audit,omitempty"`
	ManagementOperations int64 `json:"management_operations,omitempty"`
	ManagementAudit      int64 `json:"management_audit,omitempty"`
}

// HistoryRecycled reports how many finished history rows a recycling call
// removed from each table. More reports that at least one table still has rows
// past the page boundary, so a caller with spare budget can keep draining
// without waiting for the next scheduled pass.
type HistoryRecycled struct {
	Operations           int64 `json:"operations"`
	Audit                int64 `json:"audit"`
	ManagementOperations int64 `json:"management_operations"`
	ManagementAudit      int64 `json:"management_audit"`
	More                 bool  `json:"more"`
}

func (r HistoryRecycled) Total() int64 {
	return r.Operations + r.Audit + r.ManagementOperations + r.ManagementAudit
}

// RecycleFinishedHistory removes finished history rows older than the
// retention boundary from operations, audit, management_operations and
// management_audit. Work stays bounded: each call examines at most limit rows
// per table, and the keyset cursor is persisted in the same transaction, so no
// run holds a write transaction proportional to the history size.
//
// Deletability is decided per row, not by age alone:
//   - operations rows must be finalized: success, or error that is not an
//     unreconciled operation_outcome_unknown. Those unknown rows stay until
//     admin-reconcile-history marks them, because admission, the SQLite
//     migration gate and deployd quiescence all read them.
//   - a successful operations row may still be the later witness that fences a
//     pending intent in the same session, and is kept while that intent exists.
//   - audit rows may not describe a pending or unreconciled operation.
//   - management_operations rows must be in a terminal status.
//   - management_audit rows may not describe a live management operation.
func (s *Store) RecycleFinishedHistory(ctx context.Context, now time.Time, retention time.Duration, limit int) (HistoryRecycled, error) {
	if now.IsZero() || retention <= 0 {
		return HistoryRecycled{}, errors.New("history retention boundary is required")
	}
	if limit <= 0 || limit > historyRecycleMaxPage {
		limit = HistoryRecyclePageSize
	}
	cutoff := now.UTC().Add(-retention)
	var result HistoryRecycled
	err := s.withWrite(ctx, func(tx *Tx) error {
		// A remote epoch conflict replays this callback, so every counter and
		// cursor decision restarts with the transaction.
		result = HistoryRecycled{}
		cursor, err := readHistoryRecycleCursor(ctx, tx)
		if err != nil {
			return err
		}
		next := cursor
		if more, err := recycleOperationHistory(ctx, tx, cutoff, limit, &next, &result); err != nil {
			return err
		} else {
			result.More = result.More || more
		}
		if more, err := recycleAuditHistory(ctx, tx, cutoff, limit, &next, &result); err != nil {
			return err
		} else {
			result.More = result.More || more
		}
		if more, err := recycleManagementHistory(ctx, tx, cutoff, limit, &next, &result); err != nil {
			return err
		} else {
			result.More = result.More || more
		}
		if next == cursor {
			return nil
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return err
		}
		// The cursor is scheduler bookkeeping, not business state: a round that
		// only moved the scan window must not advance state_epoch, or every
		// observation spanning that round would report a concurrent change.
		_, err = tx.execBookkeeping("INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", historyRecycleCursorKey, string(raw))
		return err
	})
	if err != nil {
		return result, err
	}
	// Recycling audit rows changes the summary the lifecycle status reports.
	// Drop the process-local cache so the next reader recomputes it.
	s.auditSummaryMu.Lock()
	s.auditSummaryReady = false
	s.auditSummaryMu.Unlock()
	return result, nil
}

func readHistoryRecycleCursor(ctx context.Context, tx *Tx) (historyRecycleCursor, error) {
	var cursor historyRecycleCursor
	var raw string
	err := tx.conn.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = ?", historyRecycleCursorKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return cursor, nil
	}
	if err != nil {
		return cursor, err
	}
	if err := json.Unmarshal([]byte(raw), &cursor); err != nil {
		// A corrupt cursor must not wedge the sweep: restarting the scan from
		// the first row is always correct, only slower.
		return historyRecycleCursor{}, nil
	}
	if cursor.Operations < 0 || cursor.Audit < 0 || cursor.ManagementOperations < 0 || cursor.ManagementAudit < 0 {
		return historyRecycleCursor{}, nil
	}
	return cursor, nil
}

type operationHistoryRow struct {
	rowID      int64
	sessionID  string
	createdAt  time.Time
	outcome    string
	code       string
	reconciled bool
}

// finished reports whether the journal row can never change again on its own.
func (row operationHistoryRow) finished() bool {
	switch row.outcome {
	case "success":
		return true
	case "error":
		// An unreconciled unknown outcome is still a recovery input for
		// admission, the migration gate and deployd quiescence.
		return row.code != "operation_outcome_unknown" || row.reconciled
	default:
		return false
	}
}

func recycleOperationHistory(ctx context.Context, tx *Tx, cutoff time.Time, limit int, cursor *historyRecycleCursor, result *HistoryRecycled) (bool, error) {
	rows, err := tx.conn.QueryContext(ctx, `SELECT rowid, COALESCE(session_id, ''), created_at,
COALESCE(json_extract(response_json, '$.outcome'), ''),
COALESCE(json_extract(response_json, '$.error.code'), ''),
json_extract(response_json, '$._historical_reconciled') IS NOT NULL
FROM operations WHERE rowid > ? ORDER BY rowid LIMIT ?`, cursor.Operations, limit+1)
	if err != nil {
		return false, err
	}
	candidates := make([]operationHistoryRow, 0, limit+1)
	for rows.Next() {
		var row operationHistoryRow
		var created string
		if err := rows.Scan(&row.rowID, &row.sessionID, &created, &row.outcome, &row.code, &row.reconciled); err != nil {
			_ = rows.Close()
			return false, err
		}
		if parsed, parseErr := time.Parse(time.RFC3339Nano, created); parseErr == nil {
			row.createdAt = parsed.UTC()
		}
		candidates = append(candidates, row)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return false, err
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	more := len(candidates) > limit
	if more {
		candidates = candidates[:limit]
	}
	// A pending intent may be fenced by a later successful operation in the
	// same session. Losing that witness would strand the intent, so the
	// earliest pending rowid per session bounds what may be recycled.
	pendingFloor, err := pendingSessionFloor(ctx, tx)
	if err != nil {
		return false, err
	}
	for _, row := range candidates {
		if !row.finished() || row.createdAt.IsZero() || !row.createdAt.Before(cutoff) {
			continue
		}
		if floor, pending := pendingFloor[row.sessionID]; pending && row.outcome == "success" && row.rowID > floor {
			continue
		}
		if _, err := tx.exec("DELETE FROM operations WHERE rowid = ?", row.rowID); err != nil {
			return false, err
		}
		result.Operations++
	}
	cursor.Operations = 0
	if more {
		cursor.Operations = candidates[len(candidates)-1].rowID
	}
	return more, nil
}

func pendingSessionFloor(ctx context.Context, tx *Tx) (map[string]int64, error) {
	rows, err := tx.conn.QueryContext(ctx, `SELECT session_id, MIN(rowid) FROM operations
WHERE session_id IS NOT NULL AND json_extract(response_json, '$.outcome') = 'pending' GROUP BY session_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	floors := map[string]int64{}
	for rows.Next() {
		var session string
		var rowID int64
		if err := rows.Scan(&session, &rowID); err != nil {
			return nil, err
		}
		floors[session] = rowID
	}
	return floors, rows.Err()
}

func recycleAuditHistory(ctx context.Context, tx *Tx, cutoff time.Time, limit int, cursor *historyRecycleCursor, result *HistoryRecycled) (bool, error) {
	rows, err := tx.conn.QueryContext(ctx, `SELECT id,
COALESCE(json_extract(detail_json, '$.operation_id'), json_extract(detail_json, '$.detail.operation_id'), ''),
created_at
FROM audit WHERE id > ? ORDER BY id LIMIT ?`, cursor.Audit, limit+1)
	if err != nil {
		return false, err
	}
	type auditRow struct {
		id        int64
		operation string
		createdAt time.Time
	}
	candidates := make([]auditRow, 0, limit+1)
	for rows.Next() {
		var row auditRow
		var created string
		if err := rows.Scan(&row.id, &row.operation, &created); err != nil {
			_ = rows.Close()
			return false, err
		}
		if parsed, parseErr := time.Parse(time.RFC3339Nano, created); parseErr == nil {
			row.createdAt = parsed.UTC()
		}
		candidates = append(candidates, row)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return false, err
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	more := len(candidates) > limit
	if more {
		candidates = candidates[:limit]
	}
	protected, err := unfinishedOperationIDs(ctx, tx)
	if err != nil {
		return false, err
	}
	for _, row := range candidates {
		if row.createdAt.IsZero() || !row.createdAt.Before(cutoff) {
			continue
		}
		if row.operation != "" && protected[row.operation] {
			continue
		}
		if _, err := tx.exec("DELETE FROM audit WHERE id = ?", row.id); err != nil {
			return false, err
		}
		result.Audit++
	}
	cursor.Audit = 0
	if more {
		cursor.Audit = candidates[len(candidates)-1].id
	}
	return more, nil
}

// unfinishedOperationIDs lists the journal rows that recovery still reads: a
// pending intent, or an unknown outcome no operator has reconciled.
func unfinishedOperationIDs(ctx context.Context, tx *Tx) (map[string]bool, error) {
	rows, err := tx.conn.QueryContext(ctx, `SELECT operation_id FROM operations
WHERE json_extract(response_json, '$.outcome') = 'pending'
   OR (json_extract(response_json, '$.outcome') = 'error'
       AND json_extract(response_json, '$.error.code') = 'operation_outcome_unknown'
       AND json_extract(response_json, '$._historical_reconciled') IS NULL)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := map[string]bool{}
	for rows.Next() {
		var operationID string
		if err := rows.Scan(&operationID); err != nil {
			return nil, err
		}
		values[operationID] = true
	}
	return values, rows.Err()
}

func recycleManagementHistory(ctx context.Context, tx *Tx, cutoff time.Time, limit int, cursor *historyRecycleCursor, result *HistoryRecycled) (bool, error) {
	var table string
	err := tx.conn.QueryRowContext(ctx, "SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'management_operations'").Scan(&table)
	if errors.Is(err, sql.ErrNoRows) {
		// A legacy state database opens before the management schema exists.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	operationsMore, err := recycleManagementOperations(ctx, tx, cutoff, limit, cursor, result)
	if err != nil {
		return false, err
	}
	auditMore, err := recycleManagementAudit(ctx, tx, cutoff, limit, cursor, result)
	if err != nil {
		return false, err
	}
	return operationsMore || auditMore, nil
}

func recycleManagementOperations(ctx context.Context, tx *Tx, cutoff time.Time, limit int, cursor *historyRecycleCursor, result *HistoryRecycled) (bool, error) {
	rows, err := tx.conn.QueryContext(ctx, `SELECT rowid, operation_id, status, updated_at FROM management_operations
WHERE rowid > ? ORDER BY rowid LIMIT ?`, cursor.ManagementOperations, limit+1)
	if err != nil {
		return false, err
	}
	type managementRow struct {
		rowID     int64
		operation string
		status    string
		updatedAt time.Time
	}
	candidates := make([]managementRow, 0, limit+1)
	for rows.Next() {
		var row managementRow
		var updated string
		if err := rows.Scan(&row.rowID, &row.operation, &row.status, &updated); err != nil {
			_ = rows.Close()
			return false, err
		}
		if parsed, parseErr := time.Parse(time.RFC3339Nano, updated); parseErr == nil {
			row.updatedAt = parsed.UTC()
		}
		candidates = append(candidates, row)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return false, err
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	more := len(candidates) > limit
	if more {
		candidates = candidates[:limit]
	}
	for _, row := range candidates {
		if !managementRecyclable(row.status) || row.updatedAt.IsZero() || !row.updatedAt.Before(cutoff) {
			continue
		}
		if _, err := tx.exec("DELETE FROM management_operations WHERE operation_id = ?", row.operation); err != nil {
			return false, err
		}
		result.ManagementOperations++
	}
	cursor.ManagementOperations = 0
	if more {
		cursor.ManagementOperations = candidates[len(candidates)-1].rowID
	}
	return more, nil
}

// managementRecyclable reports whether a finished management operation is safe
// to delete. `outcome_unknown` is finalized — UpdateManagementOperation and
// FinishManagementOperation both refuse it — but it is deliberately excluded:
// it asserts that a native effect may have occurred and is an input to the
// migration gate, so it stays until an operator reconciles it.
func managementRecyclable(status string) bool {
	switch status {
	case "succeeded", "failed":
		return true
	default:
		return false
	}
}

func recycleManagementAudit(ctx context.Context, tx *Tx, cutoff time.Time, limit int, cursor *historyRecycleCursor, result *HistoryRecycled) (bool, error) {
	rows, err := tx.conn.QueryContext(ctx, `SELECT rowid, event_id, action, COALESCE(operation_id, ''), occurred_at FROM management_audit
WHERE rowid > ? ORDER BY rowid LIMIT ?`, cursor.ManagementAudit, limit+1)
	if err != nil {
		return false, err
	}
	type auditRow struct {
		rowID      int64
		eventID    string
		action     string
		operation  string
		occurredAt time.Time
	}
	candidates := make([]auditRow, 0, limit+1)
	for rows.Next() {
		var row auditRow
		var occurred string
		if err := rows.Scan(&row.rowID, &row.eventID, &row.action, &row.operation, &occurred); err != nil {
			_ = rows.Close()
			return false, err
		}
		if parsed, parseErr := time.Parse(time.RFC3339Nano, occurred); parseErr == nil {
			row.occurredAt = parsed.UTC()
		}
		candidates = append(candidates, row)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return false, err
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	more := len(candidates) > limit
	if more {
		candidates = candidates[:limit]
	}
	retained, err := retainedManagementOperationIDs(ctx, tx)
	if err != nil {
		return false, err
	}
	for _, row := range candidates {
		if row.occurredAt.IsZero() || !row.occurredAt.Before(cutoff) {
			continue
		}
		if row.operation != "" && retained[row.operation] {
			continue
		}
		// The revocation audit is the durable proof behind agent_tokens.
		// revoked_at, which is never recycled, so the proof stays with it.
		if row.action == "token_revoke" {
			continue
		}
		if _, err := tx.exec("DELETE FROM management_audit WHERE event_id = ?", row.eventID); err != nil {
			return false, err
		}
		result.ManagementAudit++
	}
	cursor.ManagementAudit = 0
	if more {
		cursor.ManagementAudit = candidates[len(candidates)-1].rowID
	}
	return more, nil
}

func retainedManagementOperationIDs(ctx context.Context, tx *Tx) (map[string]bool, error) {
	rows, err := tx.conn.QueryContext(ctx, "SELECT operation_id FROM management_operations WHERE status IN "+managementRetainedStates)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := map[string]bool{}
	for rows.Next() {
		var operationID string
		if err := rows.Scan(&operationID); err != nil {
			return nil, err
		}
		values[operationID] = true
	}
	return values, rows.Err()
}
