// Package state owns the durable Agent VM state boundary.
package state

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

const taskHoldSchema = `CREATE TABLE IF NOT EXISTS task_holds (
  task_id TEXT PRIMARY KEY,
  pinned_at TEXT NOT NULL,
  pin_reason TEXT NOT NULL,
  FOREIGN KEY (task_id) REFERENCES tasks(task_id) ON DELETE CASCADE
);`

const schema = `
CREATE TABLE IF NOT EXISTS meta (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS tasks (
  task_id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL UNIQUE,
  generation INTEGER NOT NULL,
  state TEXT NOT NULL,
  instance_name TEXT NOT NULL UNIQUE,
  vm_ip TEXT,
  ssh_host_port INTEGER,
  lease_expires_at TEXT,
  inactive_since TEXT,
  cleanup_after TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  last_error TEXT,
  image_fingerprint TEXT NOT NULL,
  resources_json TEXT NOT NULL DEFAULT '{}',
  reservation_bytes INTEGER NOT NULL DEFAULT 0,
  previous_generation INTEGER,
  resource_reservation_json TEXT NOT NULL DEFAULT '{}'
);
` + taskHoldSchema + `
CREATE TABLE IF NOT EXISTS ports (
  task_id TEXT NOT NULL,
  generation INTEGER NOT NULL,
  port_name TEXT NOT NULL,
  protocol TEXT NOT NULL,
  host_port INTEGER NOT NULL,
  vm_port INTEGER NOT NULL,
  device_name TEXT NOT NULL,
  state TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY (task_id, port_name, protocol),
  UNIQUE (host_port, protocol),
  FOREIGN KEY (task_id) REFERENCES tasks(task_id)
);
CREATE TABLE IF NOT EXISTS operations (
  operation_id TEXT PRIMARY KEY,
  action TEXT NOT NULL,
  session_id TEXT,
  generation INTEGER,
  response_json TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS audit (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  action TEXT NOT NULL,
  task_id TEXT,
  session_id TEXT,
  generation INTEGER,
  outcome TEXT NOT NULL,
  detail_json TEXT,
  created_at TEXT NOT NULL
);`

const missingDBCode = "database_missing"

const managementAuthEpochKey = "management_auth_epoch"

var stateEpochHex = regexp.MustCompile(`^[0-9a-f]{32}$`)

type StateEpochError struct {
	Value  string
	Reason string
}

func (err *StateEpochError) Error() string {
	return fmt.Sprintf("state_unverified: state database epoch %s", err.Reason)
}

func validateStateEpoch(value string) error {
	value = strings.TrimSpace(value)
	if value == "initial" || stateEpochHex.MatchString(value) {
		return nil
	}
	if value == "0" || (value != "" && value[0] != '0') {
		if parsed, parseErr := strconv.ParseUint(value, 10, 63); parseErr == nil && parsed <= uint64(^uint64(0)>>1) {
			return nil
		}
		return &StateEpochError{Value: value, Reason: "is out of range"}
	}
	return &StateEpochError{Value: value, Reason: "is invalid"}
}

// TransactionError preserves the point at which a SQLite mutation failed.
// A nil StateCommitted means that the commit result cannot be established and
// callers must keep the operation pending for reconciliation.
type TransactionError struct {
	Phase          string
	SQLOperation   string
	StateCommitted *bool
	RollbackError  error
	Cause          error
}

func (err *TransactionError) Error() string {
	if err.Cause == nil {
		return fmt.Sprintf("sqlite %s failed", err.Phase)
	}
	return fmt.Sprintf("sqlite %s failed: %v", err.Phase, err.Cause)
}

func (err *TransactionError) Unwrap() error { return err.Cause }

// Uncertain marks a transaction whose commit outcome cannot be established.
// Callers that journal externally visible operations must preserve them for
// reconciliation instead of converting the result into a retryable failure.
func (err *TransactionError) Uncertain() bool {
	return err != nil && err.StateCommitted == nil
}

func committed(value bool) *bool { return &value }

type Task struct {
	TaskID                  string
	SessionID               string
	Generation              int64
	State                   string
	InstanceName            string
	VMIP                    *string
	SSHHostPort             *int64
	LeaseExpiresAt          *string
	InactiveSince           *string
	CleanupAfter            *string
	CreatedAt               string
	UpdatedAt               string
	LastError               *string
	ImageFingerprint        string
	ResourcesJSON           string
	ReservationBytes        int64
	PreviousGeneration      *int64
	ResourceReservationJSON string
	// PinnedAt and PinReason are joined from task_holds for lifecycle and
	// management reads; they are not columns on tasks.
	PinnedAt  *string
	PinReason *string
}

// TaskHold is the current explicit VM hold for one active task.
type TaskHold struct {
	TaskID    string
	PinnedAt  string
	PinReason string
}

// TaskPageFilter describes the bounded, browser-facing task inventory query.
// Lifecycle recovery continues to use ListTasks when it must inspect the
// complete durable set; management reads must use this cursor-bound variant.
type TaskPageFilter struct {
	States           []string
	SessionID        string
	ImageFingerprint string
	Query            string
	LeaseState       string
	Hold             string
	LeaseNow         string
	AfterTaskID      string
	Sort             string
	Order            string
	AfterSortValue   string
	AfterNullRank    int
	Limit            int
}

type Port struct {
	TaskID     string `json:"task_id"`
	Generation int64  `json:"generation"`
	PortName   string `json:"port_name"`
	Protocol   string `json:"protocol"`
	HostPort   int64  `json:"host_port"`
	VMPort     int64  `json:"vm_port"`
	DeviceName string `json:"device_name"`
	State      string `json:"state"`
	CreatedAt  string `json:"created_at"`
}

type Operation struct {
	OperationID string
	Action      string
	SessionID   *string
	Generation  *int64
	Response    map[string]any
	CreatedAt   string
}

const MaintenanceCursorMetaKey = "maintenance_cursor"

type MaintenanceLane struct {
	CycleFailed            bool   `json:"cycle_failed,omitempty"`
	TaskCycleComplete      bool   `json:"task_cycle_complete,omitempty"`
	OperationCycleComplete bool   `json:"operation_cycle_complete,omitempty"`
	NextAttemptAt          string `json:"next_attempt_at"`
	Attempt                int    `json:"attempt"`
	ScanAfterTaskID        string `json:"scan_after_task_id"`
	ScanAfterOperationAt   string `json:"scan_after_operation_at"`
	ScanAfterOperationID   string `json:"scan_after_operation_id"`
	LastErrorCode          string `json:"last_error_code"`
	LastErrorPhase         string `json:"last_error_phase"`
	UpdatedAt              string `json:"updated_at"`
}

type MaintenanceCursor struct {
	Reconcile MaintenanceLane `json:"reconcile"`
	AgeGC     MaintenanceLane `json:"age_gc"`
}

func DefaultMaintenanceCursor(now time.Time) MaintenanceCursor {
	stamp := now.UTC().Format(time.RFC3339Nano)
	lane := MaintenanceLane{NextAttemptAt: stamp, UpdatedAt: stamp}
	return MaintenanceCursor{Reconcile: lane, AgeGC: lane}
}

type AuditSummary struct {
	Operations          map[string]int64
	ImageUnpackFailures map[string]int64
	Warnings            map[string]int64
}

type Store struct {
	path              string
	write             *sql.DB
	reads             [2]*sql.DB
	readIndex         atomic.Uint32
	imageSelectionMu  sync.Mutex
	remote            *remoteBackend
	auditSummaryMu    sync.Mutex
	auditSummary      AuditSummary
	auditSummaryReady bool
}

type Tx struct {
	conn        *sql.Conn
	changed     bool
	authChanged bool
	closed      bool
}

// LockImageSelection serializes default-image changes with lifecycle
// admission so a new task observes one coherent selection revision.
func (s *Store) LockImageSelection() func() {
	s.imageSelectionMu.Lock()
	return s.imageSelectionMu.Unlock
}

// TaskCondition describes the durable facts that must still hold when a
// lifecycle transition is committed. It keeps lease expiry and generation
// decisions inside the same BEGIN IMMEDIATE transaction as the state change.
type TaskCondition struct {
	Generation       *int64
	States           []string
	LeaseActiveAfter *time.Time
	LeaseExpiredAt   *time.Time
	NoHold           bool
}

func Open(path string, allowCreate bool) (*Store, error) {
	if path == "" {
		return nil, fmt.Errorf("%s: empty path", missingDBCode)
	}
	if isRemoteDSN(path) {
		return openRemote(path, allowCreate)
	}
	if info, err := os.Stat(path); err != nil {
		if !allowCreate && errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s: %s", missingDBCode, path)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("database stat: %w", err)
		}
	} else if info.IsDir() {
		return nil, fmt.Errorf("database path is a directory: %s", path)
	}
	if allowCreate {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return nil, fmt.Errorf("database parent: %w", err)
		}
	}
	write, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	write.SetMaxOpenConns(1)
	write.SetMaxIdleConns(1)
	store := &Store{path: path, write: write}
	for index := range store.reads {
		read, openErr := sql.Open("sqlite", path)
		if openErr != nil {
			store.Close()
			return nil, fmt.Errorf("open sqlite read connection: %w", openErr)
		}
		read.SetMaxOpenConns(1)
		read.SetMaxIdleConns(1)
		store.reads[index] = read
	}
	if allowCreate {
		if err := store.initialize(context.Background()); err != nil {
			store.Close()
			return nil, err
		}
	} else if err := store.checkReadable(context.Background()); err != nil {
		store.Close()
		return nil, err
	} else if err := store.ensureStateEpoch(context.Background()); err != nil {
		store.Close()
		return nil, err
	}
	if err := store.EnsureTaskHoldSchema(context.Background()); err != nil {
		store.Close()
		return nil, err
	}
	if err := store.EnsurePublicPressureSchema(context.Background()); err != nil {
		store.Close()
		return nil, err
	}
	return store, nil
}

func OpenForTest(path string) (*Store, error) {
	store, err := Open(path, true)
	if err != nil {
		return nil, err
	}
	if err := store.EnsureManagementSchema(context.Background()); err != nil {
		store.Close()
		return nil, err
	}
	return store, nil
}

func (s *Store) Path() string { return s.path }

func (s *Store) Close() error {
	if s.remote != nil {
		return s.remote.close()
	}
	var first error
	for _, db := range s.reads {
		if db != nil {
			if err := db.Close(); err != nil && first == nil {
				first = err
			}
		}
	}
	if s.write != nil {
		if err := s.write.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (s *Store) initialize(ctx context.Context) error {
	return s.withWrite(ctx, func(tx *Tx) error {
		if _, err := tx.exec(schema); err != nil {
			return fmt.Errorf("create schema: %w", err)
		}
		var value string
		err := tx.conn.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = 'state_epoch'").Scan(&value)
		if errors.Is(err, sql.ErrNoRows) {
			if _, err := tx.exec("INSERT INTO meta(key, value) VALUES('state_epoch', 'initial')"); err != nil {
				return fmt.Errorf("initialize state epoch: %w", err)
			}
		} else if err != nil {
			return fmt.Errorf("read state epoch: %w", err)
		}
		if _, err := tx.exec("INSERT OR IGNORE INTO meta(key, value) VALUES(?, 'initial')", managementAuthEpochKey); err != nil {
			return fmt.Errorf("initialize management auth epoch: %w", err)
		}
		// Schema/bootstrap writes establish the known initial sentinel; the
		// first business mutation receives an opaque token on its commit.
		tx.changed = false
		tx.authChanged = false
		return nil
	})
}

func (s *Store) checkReadable(ctx context.Context) error {
	return s.withRead(ctx, func(conn *sql.Conn) error {
		for _, table := range []string{"meta", "tasks", "ports", "operations", "audit"} {
			var value int
			if err := conn.QueryRowContext(ctx, "SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?", table).Scan(&value); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return fmt.Errorf("database schema missing table %s: %s", table, s.path)
				}
				return fmt.Errorf("database check: %w", err)
			}
		}
		return nil
	})
}

func (s *Store) ensureStateEpoch(ctx context.Context) error {
	return s.withWrite(ctx, func(tx *Tx) error {
		var value string
		err := tx.conn.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = 'state_epoch'").Scan(&value)
		if errors.Is(err, sql.ErrNoRows) {
			if _, err := tx.exec("INSERT INTO meta(key, value) VALUES('state_epoch', 'initial')"); err != nil {
				return fmt.Errorf("initialize legacy state epoch: %w", err)
			}
			// Adding the compatibility sentinel is schema repair, not a business
			// mutation and must not rotate the observation epoch.
			tx.changed = false
			return nil
		}
		return err
	})
}

func configure(conn *sql.Conn, ctx context.Context) error {
	for _, statement := range []string{
		"PRAGMA busy_timeout = 10000",
		"PRAGMA foreign_keys = ON",
		"PRAGMA journal_mode = WAL",
		"PRAGMA synchronous = FULL",
	} {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) withRead(ctx context.Context, fn func(*sql.Conn) error) error {
	if view, ok := ctx.Value(readSnapshotKey{}).(*readSnapshot); ok && view.store == s {
		if !view.active.Load() {
			return errors.New("read snapshot is closed")
		}
		return fn(view.conn)
	}
	if s.remote != nil {
		return s.remote.withRead(ctx, fn)
	}
	db := s.reads[s.readIndex.Add(1)%uint32(len(s.reads))]
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := configure(conn, ctx); err != nil {
		return err
	}
	return fn(conn)
}

func (s *Store) withWrite(ctx context.Context, fn func(*Tx) error) error {
	if view, ok := ctx.Value(readSnapshotKey{}).(*readSnapshot); ok && view.store == s {
		return errors.New("mutation is forbidden in a read snapshot")
	}
	if s.remote != nil {
		return s.remote.withWrite(ctx, fn)
	}
	conn, err := s.write.Conn(ctx)
	if err != nil {
		return &TransactionError{Phase: "connection", SQLOperation: "write", StateCommitted: committed(false), Cause: err}
	}
	tx := &Tx{conn: conn}
	defer conn.Close()
	if err := configure(conn, ctx); err != nil {
		return &TransactionError{Phase: "connection", SQLOperation: "configure", StateCommitted: committed(false), Cause: err}
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return &TransactionError{Phase: "begin", SQLOperation: "write", StateCommitted: committed(false), Cause: err}
	}
	if err := fn(tx); err != nil {
		_, rollbackErr := conn.ExecContext(context.Background(), "ROLLBACK")
		stateCommitted := committed(false)
		if rollbackErr != nil {
			stateCommitted = nil
		}
		return &TransactionError{Phase: "write", SQLOperation: "write", StateCommitted: stateCommitted, RollbackError: rollbackErr, Cause: err}
	}
	if tx.changed {
		if _, err := tx.conn.ExecContext(ctx, "INSERT INTO meta(key, value) VALUES('state_epoch', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", newEpoch()); err != nil {
			_, rollbackErr := conn.ExecContext(context.Background(), "ROLLBACK")
			stateCommitted := committed(false)
			if rollbackErr != nil {
				stateCommitted = nil
			}
			return &TransactionError{Phase: "commit", SQLOperation: "state_epoch", StateCommitted: stateCommitted, RollbackError: rollbackErr, Cause: err}
		}
	}
	if tx.authChanged {
		if _, err := tx.conn.ExecContext(ctx, "INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", managementAuthEpochKey, newEpoch()); err != nil {
			_, rollbackErr := conn.ExecContext(context.Background(), "ROLLBACK")
			stateCommitted := committed(false)
			if rollbackErr != nil {
				stateCommitted = nil
			}
			return &TransactionError{Phase: "commit", SQLOperation: managementAuthEpochKey, StateCommitted: stateCommitted, RollbackError: rollbackErr, Cause: err}
		}
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		_, rollbackErr := conn.ExecContext(context.Background(), "ROLLBACK")
		return &TransactionError{Phase: "commit", SQLOperation: "commit", StateCommitted: nil, RollbackError: rollbackErr, Cause: err}
	}
	tx.closed = true
	return nil
}

func (tx *Tx) exec(query string, args ...any) (sql.Result, error) {
	return tx.execWithEpoch(true, query, args...)
}

// execWithoutEpoch records a durable authorization-row change without
// advancing the shared state epoch. The transaction rotates the separate
// management auth epoch instead, so confirmation latches do not invalidate the
// resource version returned by their own preview.
func (tx *Tx) execWithoutEpoch(query string, args ...any) (sql.Result, error) {
	return tx.execWithEpoch(false, query, args...)
}

// execBookkeeping writes scheduler bookkeeping that is not part of the business
// state contract, so it advances neither epoch. The maintenance cursor is
// rewritten on every round; counting that as a business change made any
// observation spanning a round look inconsistent. The row is still durable and
// still replicated by the remote backend, which diffs the mirror snapshot
// instead of trusting these flags.
func (tx *Tx) execBookkeeping(query string, args ...any) (sql.Result, error) {
	if tx.closed {
		return nil, errors.New("transaction is closed")
	}
	return tx.conn.ExecContext(context.Background(), query, args...)
}

func (tx *Tx) execWithEpoch(advanceEpoch bool, query string, args ...any) (sql.Result, error) {
	if tx.closed {
		return nil, errors.New("transaction is closed")
	}
	result, err := tx.conn.ExecContext(context.Background(), query, args...)
	if err == nil {
		if rows, rowsErr := result.RowsAffected(); rowsErr != nil || rows > 0 {
			if advanceEpoch {
				tx.changed = true
			} else if rowsErr == nil {
				tx.authChanged = true
			}
		}
	}
	return result, err
}

func (s *Store) StateEpoch(ctx context.Context) (string, error) {
	var value string
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		err := conn.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = 'state_epoch'").Scan(&value)
		if errors.Is(err, sql.ErrNoRows) {
			value = "initial"
			return nil
		}
		if err != nil {
			return err
		}
		return validateStateEpoch(value)
	})
	return value, err
}

func (s *Store) Meta(ctx context.Context, key string) (string, bool, error) {
	var value string
	found := false
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		err := conn.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = ?", key).Scan(&value)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err == nil {
			found = true
		}
		return err
	})
	return value, found, err
}

func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	return s.withWrite(ctx, func(tx *Tx) error {
		var current string
		err := tx.conn.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = ?", key).Scan(&current)
		if err == nil && current == value {
			return nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = tx.exec("INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", key, value)
		return err
	})
}

// SetBookkeepingMeta persists scheduler bookkeeping without advancing
// state_epoch. An identical value is not written at all, so a healthy round
// leaves the state authority untouched.
func (s *Store) SetBookkeepingMeta(ctx context.Context, key, value string) error {
	return s.withWrite(ctx, func(tx *Tx) error {
		var current string
		err := tx.conn.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = ?", key).Scan(&current)
		if err == nil && current == value {
			return nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = tx.execBookkeeping("INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", key, value)
		return err
	})
}

// WriteRecoveryMarker binds a recovery point to the current persisted epoch.
func (s *Store) WriteRecoveryMarker(ctx context.Context, id string) error {
	return s.withWrite(ctx, func(tx *Tx) error {
		var epoch string
		if err := tx.conn.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = 'state_epoch'").Scan(&epoch); err != nil {
			return err
		}
		if epoch == "" {
			return errors.New("state epoch unavailable for recovery marker")
		}
		_, err := tx.exec("INSERT INTO meta(key, value) VALUES('deployment_recovery_marker', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", epoch+":"+id)
		return err
	})
}

func (s *Store) MaintenanceCursor(ctx context.Context) (MaintenanceCursor, error) {
	raw, found, err := s.Meta(ctx, MaintenanceCursorMetaKey)
	if err != nil {
		return MaintenanceCursor{}, err
	}
	if !found || strings.TrimSpace(raw) == "" {
		// An absent additive key is due immediately. The cursor is initialized
		// lazily by the first maintenance commit, so older state remains valid.
		return DefaultMaintenanceCursor(time.Unix(0, 0).UTC()), nil
	}
	var cursor MaintenanceCursor
	if err := json.Unmarshal([]byte(raw), &cursor); err != nil {
		return MaintenanceCursor{}, fmt.Errorf("maintenance cursor: %w", err)
	}
	if err := validateMaintenanceLane(cursor.Reconcile); err != nil {
		return MaintenanceCursor{}, fmt.Errorf("maintenance cursor reconcile: %w", err)
	}
	if err := validateMaintenanceLane(cursor.AgeGC); err != nil {
		return MaintenanceCursor{}, fmt.Errorf("maintenance cursor age-gc: %w", err)
	}
	return cursor, nil
}

func validateMaintenanceLane(lane MaintenanceLane) error {
	if lane.Attempt < 0 || lane.Attempt > 6 {
		return errors.New("attempt is outside the bounded retry range")
	}
	for _, value := range []string{lane.NextAttemptAt, lane.UpdatedAt} {
		if _, err := time.Parse(time.RFC3339Nano, value); err != nil {
			return errors.New("timestamp is invalid")
		}
	}
	if len(lane.ScanAfterTaskID) > 128 || len(lane.ScanAfterOperationAt) > 128 || len(lane.ScanAfterOperationID) > 128 || len(lane.LastErrorCode) > 128 || len(lane.LastErrorPhase) > 128 {
		return errors.New("cursor field is too long")
	}
	if lane.ScanAfterOperationAt != "" {
		if _, err := time.Parse(time.RFC3339Nano, lane.ScanAfterOperationAt); err != nil {
			return errors.New("operation cursor timestamp is invalid")
		}
		if lane.ScanAfterOperationID == "" {
			return errors.New("operation cursor ID is missing")
		}
	} else if lane.ScanAfterOperationID != "" {
		return errors.New("operation cursor timestamp is missing")
	}
	return nil
}

func (s *Store) SetMaintenanceCursor(ctx context.Context, cursor MaintenanceCursor) error {
	if err := validateMaintenanceLane(cursor.Reconcile); err != nil {
		return fmt.Errorf("maintenance cursor reconcile: %w", err)
	}
	if err := validateMaintenanceLane(cursor.AgeGC); err != nil {
		return fmt.Errorf("maintenance cursor age-gc: %w", err)
	}
	raw, err := json.Marshal(cursor)
	if err != nil {
		return err
	}
	// The cursor is scheduler bookkeeping, not business state: persisting it must
	// not advance state_epoch, or every observation that spans a maintenance
	// round would look like a concurrent business change.
	return s.SetBookkeepingMeta(ctx, MaintenanceCursorMetaKey, string(raw))
}

func generationMetaKey(sessionID string) string {
	return "generation_tombstone:" + hex.EncodeToString([]byte(sessionID))
}

// HasGeneration reports whether a session has ever allocated a durable generation.
func (s *Store) HasGeneration(ctx context.Context, sessionID string) (bool, error) {
	_, exists, err := s.Meta(ctx, generationMetaKey(sessionID))
	return exists, err
}

// LastGeneration returns the durable generation retained after task deletion.
func (s *Store) LastGeneration(ctx context.Context, sessionID string) (int64, bool, error) {
	raw, exists, err := s.Meta(ctx, generationMetaKey(sessionID))
	if err != nil || !exists {
		return 0, exists, err
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value <= 0 {
		return 0, true, errors.New("invalid generation tombstone")
	}
	return value, true, nil
}

// NextGeneration returns a generation strictly greater than the last durable
// generation for a session, including generations whose task row was deleted.
// The meta row is updated in the same writer transaction that allocates it.
func (s *Store) NextGeneration(ctx context.Context, sessionID string) (int64, error) {
	if sessionID == "" {
		return 0, errors.New("session id is empty")
	}
	key := generationMetaKey(sessionID)
	next := int64(1)
	err := s.withWrite(ctx, func(tx *Tx) error {
		var raw string
		err := tx.conn.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = ?", key).Scan(&raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			current, parseErr := strconv.ParseInt(raw, 10, 64)
			if parseErr != nil || current < 0 {
				return fmt.Errorf("invalid generation tombstone for %s", sessionID)
			}
			if current == int64(^uint64(0)>>1) {
				return errors.New("generation exhausted")
			}
			next = current + 1
		}
		_, err = tx.exec("INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", key, strconv.FormatInt(next, 10))
		return err
	})
	return next, err
}

func (s *Store) GetTask(ctx context.Context, lookup map[string]any) (*Task, error) {
	where, arg, ok := "", any(nil), false
	if value, exists := lookup["task_id"].(string); exists {
		where, arg, ok = "task_id = ?", value, true
	} else if value, exists := lookup["session_id"].(string); exists {
		where, arg, ok = "session_id = ?", value, true
	}
	if !ok {
		return nil, errors.New("task lookup requires task_id or session_id")
	}
	var task *Task
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		row := conn.QueryRowContext(ctx, "SELECT task_id, session_id, generation, state, instance_name, vm_ip, ssh_host_port, lease_expires_at, inactive_since, cleanup_after, created_at, updated_at, last_error, image_fingerprint, resources_json, reservation_bytes, previous_generation, resource_reservation_json FROM tasks WHERE "+where, arg)
		value, err := scanTask(row)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err == nil {
			task = value
		}
		return err
	})
	if err == nil && task != nil {
		if hold, holdErr := s.GetTaskHold(ctx, task.TaskID); holdErr != nil {
			return nil, holdErr
		} else if hold != nil {
			pinnedAt, reason := hold.PinnedAt, hold.PinReason
			task.PinnedAt, task.PinReason = &pinnedAt, &reason
		}
	}
	return task, err
}

func (s *Store) ListTasks(ctx context.Context) ([]Task, error) {
	var tasks []Task
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, "SELECT task_id, session_id, generation, state, instance_name, vm_ip, ssh_host_port, lease_expires_at, inactive_since, cleanup_after, created_at, updated_at, last_error, image_fingerprint, resources_json, reservation_bytes, previous_generation, resource_reservation_json FROM tasks ORDER BY task_id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			value, err := scanTask(rows)
			if err != nil {
				return err
			}
			tasks = append(tasks, *value)
		}
		return rows.Err()
	})
	if err == nil && len(tasks) > 0 {
		err = s.attachTaskHolds(ctx, tasks)
	}
	return tasks, err
}

// ListTasksPage applies management inventory filters in SQLite and reads at
// most limit+1 rows to determine whether another page exists.
func (s *Store) ListTasksPage(ctx context.Context, filter TaskPageFilter) ([]Task, bool, error) {
	limit := filter.Limit
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	conditions := []string{}
	args := []any{}
	if len(filter.States) > 0 {
		placeholders := make([]string, len(filter.States))
		for index, value := range filter.States {
			placeholders[index] = "?"
			args = append(args, value)
		}
		conditions = append(conditions, "state IN ("+strings.Join(placeholders, ",")+")")
	}
	if filter.SessionID != "" {
		conditions = append(conditions, "session_id = ?")
		args = append(args, filter.SessionID)
	}
	if filter.ImageFingerprint != "" {
		conditions = append(conditions, "image_fingerprint = ?")
		args = append(args, filter.ImageFingerprint)
	}
	if filter.Query != "" {
		conditions = append(conditions, "instr(lower(task_id || ' ' || session_id || ' ' || instance_name), lower(?)) > 0")
		args = append(args, filter.Query)
	}
	if filter.LeaseState != "" {
		switch filter.LeaseState {
		case "effective":
			conditions = append(conditions, "lease_expires_at IS NOT NULL AND lease_expires_at > ? AND NOT EXISTS (SELECT 1 FROM task_holds h WHERE h.task_id = tasks.task_id)")
			args = append(args, filter.LeaseNow)
		case "expired":
			conditions = append(conditions, "lease_expires_at IS NOT NULL AND lease_expires_at <= ? AND NOT EXISTS (SELECT 1 FROM task_holds h WHERE h.task_id = tasks.task_id)")
			args = append(args, filter.LeaseNow)
		case "absent":
			conditions = append(conditions, "lease_expires_at IS NULL AND NOT EXISTS (SELECT 1 FROM task_holds h WHERE h.task_id = tasks.task_id)")
		case "unknown":
			conditions = append(conditions, "lease_expires_at IS NOT NULL AND (length(lease_expires_at) < 20 OR lease_expires_at NOT LIKE '____-__-__T%') AND NOT EXISTS (SELECT 1 FROM task_holds h WHERE h.task_id = tasks.task_id)")
		case "pinned":
			conditions = append(conditions, "EXISTS (SELECT 1 FROM task_holds h WHERE h.task_id = tasks.task_id)")
		}
	}
	if filter.Hold != "" {
		switch filter.Hold {
		case "held":
			conditions = append(conditions, "EXISTS (SELECT 1 FROM task_holds h WHERE h.task_id = tasks.task_id)")
		case "unheld":
			conditions = append(conditions, "NOT EXISTS (SELECT 1 FROM task_holds h WHERE h.task_id = tasks.task_id)")
		}
	}
	sortKey := filter.Sort
	if sortKey == "" {
		sortKey = "task_id"
	}
	order := strings.ToLower(filter.Order)
	if order == "" {
		order = "asc"
	}
	if order != "asc" && order != "desc" {
		return nil, false, fmt.Errorf("invalid task sort order")
	}
	sortExpr, sortKind, sortOK := taskSortExpression(sortKey)
	if !sortOK {
		return nil, false, fmt.Errorf("invalid task sort key")
	}
	if filter.AfterTaskID != "" {
		if sortKey == "task_id" {
			comparison := ">"
			if order == "desc" {
				comparison = "<"
			}
			conditions = append(conditions, "task_id "+comparison+" ?")
			args = append(args, filter.AfterTaskID)
		} else {
			condition, cursorArgs, cursorErr := taskPageCursorCondition(sortExpr, sortKind, order, filter.AfterSortValue, filter.AfterNullRank, filter.AfterTaskID)
			if cursorErr != nil {
				return nil, false, cursorErr
			}
			conditions = append(conditions, condition)
			args = append(args, cursorArgs...)
		}
	}
	query := `SELECT task_id, session_id, generation, state, instance_name, vm_ip, ssh_host_port, lease_expires_at, inactive_since, cleanup_after, created_at, updated_at, last_error, image_fingerprint, resources_json, reservation_bytes, previous_generation, resource_reservation_json FROM tasks`
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += " ORDER BY " + taskPageOrderBy(sortKey, sortExpr, sortKind, order) + " LIMIT ?"
	args = append(args, limit+1)
	values := make([]Task, 0, limit)
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			value, err := scanTask(rows)
			if err != nil {
				return err
			}
			values = append(values, *value)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, false, err
	}
	if len(values) > 0 {
		if err := s.attachTaskHolds(ctx, values); err != nil {
			return nil, false, err
		}
	}
	hasMore := len(values) > limit
	if hasMore {
		values = values[:limit]
	}
	return values, hasMore, nil
}

type scanner interface{ Scan(...any) error }

type taskSortKind int

const (
	taskSortString taskSortKind = iota
	taskSortTimestamp
	taskSortNumber
	taskSortLease
)

func taskSortExpression(key string) (string, taskSortKind, bool) {
	switch key {
	case "task_id":
		return "task_id", taskSortString, true
	case "session_id":
		return "session_id", taskSortString, true
	case "state":
		return "state", taskSortString, true
	case "updated_at":
		return "julianday(updated_at)", taskSortTimestamp, true
	case "lease_expires_at":
		return "julianday(lease_expires_at)", taskSortLease, true
	case "cpu":
		return "json_extract(resources_json, '$.cpu')", taskSortNumber, true
	case "memory":
		return "json_extract(resources_json, '$.memory_mib')", taskSortNumber, true
	case "disk":
		return "json_extract(resources_json, '$.disk_gib')", taskSortNumber, true
	default:
		return "", 0, false
	}
}

func taskPageOrderBy(key, expression string, kind taskSortKind, order string) string {
	direction := "ASC"
	if order == "desc" {
		direction = "DESC"
	}
	if key == "task_id" {
		return "task_id " + direction
	}
	if kind == taskSortLease || kind == taskSortNumber {
		return "CASE WHEN " + expression + " IS NULL THEN 1 ELSE 0 END ASC, " + expression + " " + direction + ", task_id " + direction
	}
	return expression + " " + direction + ", task_id " + direction
}

func taskPageCursorCondition(expression string, kind taskSortKind, order, value string, nullRank int, taskID string) (string, []any, error) {
	comparison := ">"
	if order == "desc" {
		comparison = "<"
	}
	switch kind {
	case taskSortString:
		if value == "" {
			return "", nil, fmt.Errorf("cursor sort value is required")
		}
		return fmt.Sprintf("(%s %s ? OR (%s = ? AND task_id %s ?))", expression, comparison, expression, comparison), []any{value, value, taskID}, nil
	case taskSortTimestamp:
		if value == "" {
			return "", nil, fmt.Errorf("cursor sort value is required")
		}
		return fmt.Sprintf("(%s %s julianday(?) OR (%s = julianday(?) AND task_id %s ?))", expression, comparison, expression, comparison), []any{value, value, taskID}, nil
	case taskSortNumber:
		if nullRank == 1 {
			return fmt.Sprintf("(%s IS NULL AND task_id %s ?)", expression, comparison), []any{taskID}, nil
		}
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return "", nil, fmt.Errorf("cursor sort value is invalid")
		}
		return fmt.Sprintf("(%s IS NULL OR (%s %s ? OR (%s = ? AND task_id %s ?)))", expression, expression, comparison, expression, comparison), []any{parsed, parsed, taskID}, nil
	case taskSortLease:
		if value == "" && nullRank != 1 {
			return "", nil, fmt.Errorf("cursor sort value is required")
		}
		nullRankExpression := "CASE WHEN " + expression + " IS NULL THEN 1 ELSE 0 END"
		condition := fmt.Sprintf("(CASE WHEN julianday(?) IS NULL THEN (%s = 1 AND task_id %s ?) ELSE (%s = 1 OR (%s = 0 AND (%s %s julianday(?) OR (%s = julianday(?) AND task_id %s ?)))) END)", nullRankExpression, comparison, nullRankExpression, nullRankExpression, expression, comparison, expression, comparison)
		return condition, []any{value, taskID, value, value, taskID}, nil
	default:
		return "", nil, fmt.Errorf("invalid task sort kind")
	}
}

func scanTask(row scanner) (*Task, error) {
	var value Task
	var vmIP, lease, inactive, cleanup, lastError sql.NullString
	var sshPort, previous sql.NullInt64
	err := row.Scan(&value.TaskID, &value.SessionID, &value.Generation, &value.State, &value.InstanceName, &vmIP, &sshPort, &lease, &inactive, &cleanup, &value.CreatedAt, &value.UpdatedAt, &lastError, &value.ImageFingerprint, &value.ResourcesJSON, &value.ReservationBytes, &previous, &value.ResourceReservationJSON)
	if err != nil {
		return nil, err
	}
	value.VMIP, value.LeaseExpiresAt, value.InactiveSince, value.CleanupAfter, value.LastError = nullableString(vmIP), nullableString(lease), nullableString(inactive), nullableString(cleanup), nullableString(lastError)
	value.SSHHostPort, value.PreviousGeneration = nullableInt(sshPort), nullableInt(previous)
	return &value, nil
}

func nullableString(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	return &value.String
}

func nullableInt(value sql.NullInt64) *int64 {
	if !value.Valid {
		return nil
	}
	return &value.Int64
}

// EnsureTaskHoldSchema creates the additive task_holds table. Older core
// databases intentionally open before this table exists so a release rollout
// can add holds without rewriting the canonical tasks schema.
func (s *Store) EnsureTaskHoldSchema(ctx context.Context) error {
	if s.remote != nil {
		return s.remote.ensureTaskHoldSchema(ctx)
	}
	return s.withWrite(ctx, func(tx *Tx) error {
		if _, err := tx.conn.ExecContext(ctx, taskHoldSchema); err != nil {
			return err
		}
		// Schema repair is not a business mutation and must not rotate the
		// observation epoch.
		tx.changed = false
		tx.authChanged = false
		return nil
	})
}

func (s *Store) GetTaskHold(ctx context.Context, taskID string) (*TaskHold, error) {
	var hold *TaskHold
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		var value TaskHold
		err := conn.QueryRowContext(ctx, "SELECT task_id, pinned_at, pin_reason FROM task_holds WHERE task_id = ?", taskID).Scan(&value.TaskID, &value.PinnedAt, &value.PinReason)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err == nil {
			hold = &value
		}
		return err
	})
	return hold, err
}

func (s *Store) ListTaskHolds(ctx context.Context) (map[string]TaskHold, error) {
	values := map[string]TaskHold{}
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, "SELECT task_id, pinned_at, pin_reason FROM task_holds")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var value TaskHold
			if err := rows.Scan(&value.TaskID, &value.PinnedAt, &value.PinReason); err != nil {
				return err
			}
			values[value.TaskID] = value
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return values, nil
}

func (s *Store) attachTaskHolds(ctx context.Context, tasks []Task) error {
	holds, err := s.ListTaskHolds(ctx)
	if err != nil {
		return err
	}
	for index := range tasks {
		if hold, ok := holds[tasks[index].TaskID]; ok {
			pinnedAt, reason := hold.PinnedAt, hold.PinReason
			tasks[index].PinnedAt, tasks[index].PinReason = &pinnedAt, &reason
		}
	}
	return nil
}

// PinTaskIf records a hold and advances the task resource version atomically.
// It returns false when the task no longer matches the supplied condition or
// was already pinned.
func (s *Store) PinTaskIf(ctx context.Context, taskID string, condition TaskCondition, pinnedAt, reason string) (bool, error) {
	changed := false
	err := s.withWrite(ctx, func(tx *Tx) error {
		changed = false
		matched, err := taskConditionMatches(ctx, tx, taskID, condition)
		if err != nil || !matched {
			return err
		}
		var current string
		err = tx.conn.QueryRowContext(ctx, "SELECT pinned_at FROM task_holds WHERE task_id = ?", taskID).Scan(&current)
		if err == nil {
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.exec("INSERT INTO task_holds(task_id, pinned_at, pin_reason) VALUES(?, ?, ?)", taskID, pinnedAt, reason); err != nil {
			return err
		}
		if _, err := tx.exec("UPDATE tasks SET updated_at = ? WHERE task_id = ?", pinnedAt, taskID); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return changed, err
}

// UnpinTaskIf clears the hold and installs the recomputed lease deadline in
// one transaction. It returns false when the task no longer matches or has no
// current hold.
func (s *Store) UnpinTaskIf(ctx context.Context, taskID string, condition TaskCondition, leaseExpiresAt, updatedAt string) (bool, error) {
	changed := false
	err := s.withWrite(ctx, func(tx *Tx) error {
		changed = false
		matched, err := taskConditionMatches(ctx, tx, taskID, condition)
		if err != nil || !matched {
			return err
		}
		result, err := tx.exec("DELETE FROM task_holds WHERE task_id = ?", taskID)
		if err != nil {
			return err
		}
		rows, rowsErr := result.RowsAffected()
		if rowsErr != nil {
			return rowsErr
		}
		if rows == 0 {
			return nil
		}
		if _, err := tx.exec("UPDATE tasks SET lease_expires_at = ?, updated_at = ? WHERE task_id = ?", leaseExpiresAt, updatedAt, taskID); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return changed, err
}

func (s *Store) DeleteTaskHold(ctx context.Context, taskID string) error {
	return s.withWrite(ctx, func(tx *Tx) error {
		_, err := tx.exec("DELETE FROM task_holds WHERE task_id = ?", taskID)
		return err
	})
}

func (s *Store) InsertTask(ctx context.Context, task Task) error {
	return s.withWrite(ctx, func(tx *Tx) error {
		_, err := tx.exec("INSERT INTO tasks(task_id, session_id, generation, state, instance_name, vm_ip, ssh_host_port, lease_expires_at, inactive_since, cleanup_after, created_at, updated_at, last_error, image_fingerprint, resources_json, reservation_bytes, previous_generation, resource_reservation_json) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)", task.TaskID, task.SessionID, task.Generation, task.State, task.InstanceName, nullableStringArg(task.VMIP), nullableIntArg(task.SSHHostPort), nullableStringArg(task.LeaseExpiresAt), nullableStringArg(task.InactiveSince), nullableStringArg(task.CleanupAfter), task.CreatedAt, task.UpdatedAt, nullableStringArg(task.LastError), task.ImageFingerprint, task.ResourcesJSON, task.ReservationBytes, nullableIntArg(task.PreviousGeneration), task.ResourceReservationJSON)
		return err
	})
}

func (s *Store) UpdateTask(ctx context.Context, taskID string, updates map[string]any) error {
	_, err := s.updateTask(ctx, taskID, nil, updates)
	return err
}

// UpdateTaskIf applies updates only when the supplied durable preconditions
// still match. The returned bool is false when another lifecycle operation won
// the transition race.
func (s *Store) UpdateTaskIf(ctx context.Context, taskID string, condition TaskCondition, updates map[string]any) (bool, error) {
	return s.updateTask(ctx, taskID, &condition, updates)
}

func (s *Store) updateTask(ctx context.Context, taskID string, condition *TaskCondition, updates map[string]any) (bool, error) {
	allowed := map[string]bool{"generation": true, "state": true, "vm_ip": true, "ssh_host_port": true, "lease_expires_at": true, "inactive_since": true, "cleanup_after": true, "updated_at": true, "last_error": true, "resources_json": true, "reservation_bytes": true, "previous_generation": true, "resource_reservation_json": true, "image_fingerprint": true}
	keys := make([]string, 0, len(updates))
	for key := range updates {
		if !allowed[key] {
			return false, fmt.Errorf("unsupported task update: %s", key)
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return false, nil
	}
	changed := false
	err := s.withWrite(ctx, func(tx *Tx) error {
		var updateChanged bool
		updateChanged, err := taskUpdatesChanged(ctx, tx, taskID, keys, updates)
		if err != nil {
			return err
		}
		changed = updateChanged
		if condition != nil {
			matched, matchErr := taskConditionMatches(ctx, tx, taskID, *condition)
			if matchErr != nil {
				return matchErr
			}
			if !matched {
				changed = false
				return nil
			}
		}
		if !changed {
			return nil
		}
		args := make([]any, 0, len(keys)+1)
		sets := make([]string, 0, len(keys))
		for _, key := range keys {
			sets = append(sets, key+" = ?")
			args = append(args, updates[key])
		}
		args = append(args, taskID)
		_, err = tx.exec("UPDATE tasks SET "+strings.Join(sets, ", ")+" WHERE task_id = ?", args...)
		return err
	})
	return changed, err
}

func taskUpdatesChanged(ctx context.Context, tx *Tx, taskID string, keys []string, updates map[string]any) (bool, error) {
	for _, key := range keys {
		var current any
		err := tx.conn.QueryRowContext(ctx, "SELECT "+key+" FROM tasks WHERE task_id = ?", taskID).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !sameSQLValue(current, updates[key]) {
			return true, nil
		}
	}
	return false, nil
}

func sameSQLValue(left, right any) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	if bytes, ok := left.([]byte); ok {
		left = string(bytes)
	}
	if bytes, ok := right.([]byte); ok {
		right = string(bytes)
	}
	return fmt.Sprint(left) == fmt.Sprint(right)
}

func recordGenerationTombstone(ctx context.Context, tx *Tx, sessionID string, generation int64) error {
	key := generationMetaKey(sessionID)
	_, err := tx.exec("INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = CASE WHEN CAST(meta.value AS INTEGER) < CAST(excluded.value AS INTEGER) THEN excluded.value ELSE meta.value END", key, strconv.FormatInt(generation, 10))
	return err
}

func (s *Store) DeleteTask(ctx context.Context, taskID string) error {
	return s.withWrite(ctx, func(tx *Tx) error {
		var sessionID string
		var generation int64
		err := tx.conn.QueryRowContext(ctx, "SELECT session_id, generation FROM tasks WHERE task_id = ?", taskID).Scan(&sessionID, &generation)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.exec("DELETE FROM task_holds WHERE task_id = ?", taskID); err != nil {
			return err
		}
		if _, err := tx.exec("DELETE FROM tasks WHERE task_id = ?", taskID); err != nil {
			return err
		}
		return recordGenerationTombstone(ctx, tx, sessionID, generation)
	})
}

func (s *Store) DeleteTaskIf(ctx context.Context, taskID string, condition TaskCondition) (bool, error) {
	deleted := false
	err := s.withWrite(ctx, func(tx *Tx) error {
		// A remote write may replay the callback after a proven state-epoch
		// conflict. Recompute the result from the final attempt instead of
		// retaining a successful result from an abandoned local attempt.
		deleted = false
		var sessionID string
		var generation int64
		err := tx.conn.QueryRowContext(ctx, "SELECT session_id, generation FROM tasks WHERE task_id = ?", taskID).Scan(&sessionID, &generation)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		matched, err := taskConditionMatches(ctx, tx, taskID, condition)
		if err != nil {
			return err
		}
		if !matched {
			return nil
		}
		if _, err := tx.exec("DELETE FROM task_holds WHERE task_id = ?", taskID); err != nil {
			return err
		}
		result, err := tx.exec("DELETE FROM tasks WHERE task_id = ?", taskID)
		if err != nil {
			return err
		}
		rows, rowsErr := result.RowsAffected()
		deleted = rowsErr == nil && rows > 0
		if rowsErr != nil {
			return rowsErr
		}
		if !deleted {
			return nil
		}
		return recordGenerationTombstone(ctx, tx, sessionID, generation)
	})
	return deleted, err
}

func (s *Store) GetOperation(ctx context.Context, operationID string) (*Operation, error) {
	var value *Operation
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		result, err := scanOperation(ctx, conn, operationID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		value = result
		return nil
	})
	return value, err
}

// ClaimOperation atomically inserts the pending journal intent or returns the
// already durable record. This is the database fence for retries that race or
// arrive after a service restart.
func (s *Store) ClaimOperation(ctx context.Context, operationID, action string, sessionID *string, generation *int64, response map[string]any, selections ...AcquireImageSelection) (*Operation, error) {
	var existing *Operation
	err := s.withWrite(ctx, func(tx *Tx) error {
		current, scanErr := scanOperation(ctx, tx.conn, operationID)
		if scanErr == nil {
			existing = current
			return nil
		}
		if !errors.Is(scanErr, sql.ErrNoRows) {
			return scanErr
		}
		if action == "acquire" && len(selections) > 0 {
			if err := pinAcquireImage(ctx, tx, sessionID, response, selections[0]); err != nil {
				return err
			}
		}
		raw, err := json.Marshal(response)
		if err != nil {
			return err
		}
		_, insertErr := tx.exec("INSERT INTO operations(operation_id, action, session_id, generation, response_json, created_at) VALUES(?, ?, ?, ?, ?, ?)", operationID, action, nullableStringArg(sessionID), nullableIntArg(generation), string(raw), time.Now().UTC().Format(time.RFC3339Nano))
		return insertErr
	})
	return existing, err
}

func (s *Store) RecordOperation(ctx context.Context, operationID, action string, sessionID *string, generation *int64, response map[string]any) error {
	return s.withWrite(ctx, func(tx *Tx) error {
		current, scanErr := scanOperation(ctx, tx.conn, operationID)
		if scanErr == nil {
			if current.Action != action || !sameNullableString(current.SessionID, sessionID) || !sameNullableInt64(current.Generation, generation) {
				return errors.New("operation journal identity is immutable")
			}
			if outcome, _ := current.Response["outcome"].(string); outcome != "pending" {
				return errors.New("operation journal is already finalized")
			}
			if err := preserveRequestDigest(current.Response, response); err != nil {
				return err
			}
			if _, present := response["worker"]; !present {
				if worker, hasWorker := current.Response["worker"]; hasWorker {
					response["worker"] = worker
				}
			} else if worker, hasWorker := current.Response["worker"].(map[string]any); hasWorker {
				incoming, valid := response["worker"].(map[string]any)
				if !valid {
					return errors.New("native worker identity is immutable")
				}
				if err := preserveWorkerIdentity(worker, incoming); err != nil {
					return err
				}
			}
			for _, evidenceKey := range []string{"_image_fingerprint", "_worker_recovery_evidence", "_worker_rearm_recovery_evidence", "_recovery_attempts"} {
				if evidence, exists := current.Response[evidenceKey]; exists {
					if incoming, supplied := response[evidenceKey]; supplied {
						previousJSON, previousErr := json.Marshal(evidence)
						incomingJSON, incomingErr := json.Marshal(incoming)
						if previousErr != nil || incomingErr != nil || string(previousJSON) != string(incomingJSON) {
							return errors.New("worker recovery evidence is immutable")
						}
					}
					response[evidenceKey] = evidence
				}
			}
			raw, err := json.Marshal(response)
			if err != nil {
				return err
			}
			_, err = tx.exec("UPDATE operations SET response_json = ? WHERE operation_id = ? AND json_extract(response_json, '$.outcome') = 'pending'", string(raw), operationID)
			return err
		}
		if !errors.Is(scanErr, sql.ErrNoRows) {
			return scanErr
		}
		raw, err := json.Marshal(response)
		if err != nil {
			return err
		}
		_, err = tx.exec("INSERT INTO operations(operation_id, action, session_id, generation, response_json, created_at) VALUES(?, ?, ?, ?, ?, ?)", operationID, action, nullableStringArg(sessionID), nullableIntArg(generation), string(raw), time.Now().UTC().Format(time.RFC3339Nano))
		if err != nil {
			return err
		}
		return nil
	})
}

func sameNullableString(left, right *string) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func sameNullableInt64(left, right *int64) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

// UpdateOperationResponse mutates a pending operation in the same write
// transaction used by the operation journal. It is used for worker identity
// and bounded restart recovery metadata without introducing a second state
// store or changing the existing operations table.
func (s *Store) UpdateOperationResponse(ctx context.Context, operationID string, update func(map[string]any) error) error {
	return s.updateOperationResponse(ctx, operationID, "", update, "")
}

// RecoverOperationWorker retains recovery evidence in the append-only audit
// and the pending journal in the same transaction. Older compatible binaries
// may finalize the journal without copying extension fields; the audit remains.
func (s *Store) RecoverOperationWorker(ctx context.Context, operationID, taskID string, update func(map[string]any) error) error {
	return s.recoverOperationWorker(ctx, operationID, taskID, update, "_worker_recovery_evidence")
}

// RecoverOperationWorkerRearm records one repair of a legacy carried identity,
// retaining the original recovery evidence and a separate atomic audit entry.
func (s *Store) RecoverOperationWorkerRearm(ctx context.Context, operationID, taskID string, update func(map[string]any) error) error {
	return s.recoverOperationWorker(ctx, operationID, taskID, update, "_worker_rearm_recovery_evidence")
}

func (s *Store) recoverOperationWorker(ctx context.Context, operationID, taskID string, update func(map[string]any) error, evidenceKey string) error {
	s.auditSummaryMu.Lock()
	defer s.auditSummaryMu.Unlock()
	s.auditSummaryReady = false
	return s.updateOperationResponse(ctx, operationID, taskID, update, evidenceKey)
}

func (s *Store) updateOperationResponse(ctx context.Context, operationID, taskID string, update func(map[string]any) error, evidenceKey string) error {
	return s.withWrite(ctx, func(tx *Tx) error {
		operation, err := scanOperation(ctx, tx.conn, operationID)
		if err != nil {
			return err
		}
		outcome, _ := operation.Response["outcome"].(string)
		if outcome != "pending" {
			return errors.New("operation journal is already finalized")
		}
		previousResponse := map[string]any{}
		if digest, ok := operation.Response["_request_digest"]; ok {
			previousResponse["_request_digest"] = digest
		}
		if evidenceKey != "" && operation.Response[evidenceKey] != nil {
			return errors.New("worker recovery was already attempted")
		}
		if evidenceKey == "_worker_rearm_recovery_evidence" && operation.Response["_worker_recovery_evidence"] == nil {
			return errors.New("original worker recovery evidence is missing")
		}
		previousWorker, _ := operation.Response["worker"].(map[string]any)
		if err := update(operation.Response); err != nil {
			return err
		}
		if err := preserveRequestDigest(previousResponse, operation.Response); err != nil {
			return err
		}
		if currentWorker, ok := operation.Response["worker"].(map[string]any); ok {
			if err := preserveWorkerIdentity(previousWorker, currentWorker); err != nil {
				return err
			}
		}
		raw, err := json.Marshal(operation.Response)
		if err != nil {
			return err
		}
		result, err := tx.exec("UPDATE operations SET response_json = ? WHERE operation_id = ? AND json_extract(response_json, '$.outcome') = 'pending'", string(raw), operationID)
		if err != nil {
			return err
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if rows != 1 {
			return errors.New("operation journal is already finalized")
		}
		if evidenceKey != "" {
			evidence, ok := operation.Response[evidenceKey].(map[string]any)
			if !ok || outcome != "pending" || operation.Response["outcome"] != "pending" {
				return errors.New("worker recovery evidence is missing")
			}
			detail, err := json.Marshal(map[string]any{"phase": "native-worker-quiescence", "operation_id": operationID, "recovery_kind": evidenceKey, "worker_recovery": evidence})
			if err != nil {
				return err
			}
			if _, err := tx.exec("INSERT INTO audit(action, task_id, session_id, generation, outcome, detail_json, created_at) VALUES(?, ?, ?, ?, ?, ?, ?)", operation.Action, nullableStringArg(stringPointerIfNonEmpty(taskID)), nullableStringArg(operation.SessionID), nullableIntArg(operation.Generation), "unknown", string(detail), time.Now().UTC().Format(time.RFC3339)); err != nil {
				return err
			}
		}
		return nil
	})
}

func preserveRequestDigest(previous, current map[string]any) error {
	previousDigest, hadPrevious := previous["_request_digest"]
	currentDigest, hasCurrent := current["_request_digest"]
	if !hadPrevious {
		if hasCurrent {
			delete(current, "_request_digest")
		}
		return nil
	}
	if !hasCurrent {
		current["_request_digest"] = previousDigest
		return nil
	}
	previousString, previousOK := previousDigest.(string)
	currentString, currentOK := currentDigest.(string)
	if !previousOK || !currentOK || previousString != currentString {
		return errors.New("operation request digest is immutable")
	}
	return nil
}

func preserveWorkerIdentity(previous, current map[string]any) error {
	if previous == nil || current == nil {
		return nil
	}
	// One logical operation can run several sequential native commands. Once
	// the previous command has a verified terminal result, the next command
	// may establish a new identity; unresolved workers remain immutable below.
	previousState, _ := previous["state"].(string)
	currentState, _ := current["state"].(string)
	previousError, _ := previous["error"].(string)
	if currentState == "starting" && (previousState == "exited" || previousState == "finished" && previousError == "") {
		return nil
	}
	for _, key := range []string{"pid", "start_time", "process_group"} {
		oldValue, exists := previous[key]
		if !exists {
			continue
		}
		newValue, hasNewValue := current[key]
		if hasNewValue && fmt.Sprint(oldValue) != fmt.Sprint(newValue) {
			return errors.New("native worker identity is immutable")
		}
		if !hasNewValue {
			current[key] = oldValue
		}
	}
	return nil
}

func (s *Store) RecordOperationWorker(ctx context.Context, operationID string, worker map[string]any) error {
	return s.UpdateOperationResponse(ctx, operationID, func(response map[string]any) error {
		response["worker"] = worker
		return nil
	})
}

func (s *Store) MarkOperationRecoveryAttempt(ctx context.Context, operationID string) error {
	return s.UpdateOperationResponse(ctx, operationID, func(response map[string]any) error {
		attempts := int64(0)
		if value, ok := response["_recovery_attempts"].(json.Number); ok {
			attempts, _ = value.Int64()
		} else if value, ok := response["_recovery_attempts"].(int64); ok {
			attempts = value
		} else if value, ok := response["_recovery_attempts"].(float64); ok {
			attempts = int64(value)
		}
		response["_recovery_attempts"] = attempts + 1
		return nil
	})
}

func scanOperation(ctx context.Context, conn *sql.Conn, operationID string) (*Operation, error) {
	var result Operation
	var session sql.NullString
	var generation sql.NullInt64
	var raw string
	err := conn.QueryRowContext(ctx, "SELECT operation_id, action, session_id, generation, response_json, created_at FROM operations WHERE operation_id = ?", operationID).Scan(&result.OperationID, &result.Action, &session, &generation, &raw, &result.CreatedAt)
	if err != nil {
		return nil, err
	}
	result.SessionID, result.Generation = nullableString(session), nullableInt(generation)
	if err := decodeOperationJSON(raw, &result.Response); err != nil {
		return nil, fmt.Errorf("operation JSON: %w", err)
	}
	return &result, nil
}

func decodeOperationJSON(raw string, target *map[string]any) error {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	return decoder.Decode(target)
}

func (s *Store) PendingOperations(ctx context.Context) ([]Operation, error) {
	return s.listObservedOperations(ctx, `SELECT operation_id, action, session_id, generation, response_json, created_at FROM operations WHERE json_extract(response_json, '$.outcome') = 'pending' ORDER BY created_at, operation_id`)
}

// PendingOperationsPage keeps bounded maintenance reads from materializing the
// complete journal. The full PendingOperations query remains available to
// startup and diagnostic paths that intentionally need a complete snapshot.
func (s *Store) PendingOperationsPage(ctx context.Context, limit int) ([]Operation, error) {
	values, _, err := s.PendingOperationsPageAfter(ctx, "", "", limit)
	return values, err
}

// PendingOperationsPageAfter returns a bounded keyset page and whether more
// pending operations remain after it. The cursor is ordered by the durable
// journal insertion timestamp and operation identity, so unresolved old rows
// cannot starve later rows across maintenance rounds.
func (s *Store) PendingOperationsPageAfter(ctx context.Context, afterCreatedAt, afterOperationID string, limit int) ([]Operation, bool, error) {
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	query := `SELECT operation_id, action, session_id, generation, response_json, created_at FROM operations WHERE json_extract(response_json, '$.outcome') = 'pending'`
	args := make([]any, 0, 3)
	if afterCreatedAt != "" {
		query += ` AND (created_at > ? OR (created_at = ? AND operation_id > ?))`
		args = append(args, afterCreatedAt, afterCreatedAt, afterOperationID)
	}
	query += ` ORDER BY created_at, operation_id LIMIT ?`
	args = append(args, limit+1)
	values, err := s.listObservedOperationsArgs(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	more := len(values) > limit
	if more {
		values = values[:limit]
	}
	return values, more, nil
}

// PendingOperationsForIdentity keeps lifecycle cleanup lookup bounded to the
// session generation and action it is reconciling. Two rows are enough to
// detect a duplicate journal identity without scanning the whole journal.
func (s *Store) PendingOperationsForIdentity(ctx context.Context, action, sessionID string, generation int64) ([]Operation, error) {
	return s.listObservedOperationsArgs(ctx, `SELECT operation_id, action, session_id, generation, response_json, created_at FROM operations WHERE json_extract(response_json, '$.outcome') = 'pending' AND action = ? AND session_id = ? AND generation = ? ORDER BY created_at, operation_id LIMIT 2`, action, sessionID, generation)
}

// PendingOperationsForSessionPage keeps worker-scope checks bounded while
// failing closed when a session has more pending journal rows than the page.
func (s *Store) PendingOperationsForSessionPage(ctx context.Context, sessionID string, limit int) ([]Operation, bool, error) {
	if limit <= 0 || limit > 256 {
		limit = 128
	}
	values, err := s.listObservedOperationsArgs(ctx, `SELECT operation_id, action, session_id, generation, response_json, created_at FROM operations WHERE json_extract(response_json, '$.outcome') = 'pending' AND session_id = ? ORDER BY created_at, operation_id LIMIT ?`, sessionID, limit+1)
	if err != nil {
		return nil, false, err
	}
	more := len(values) > limit
	if more {
		values = values[:limit]
	}
	return values, more, nil
}

// ReconciledUnknownOperations remains observable after a superseded operation
// stops blocking admission, without exposing its saved request or worker data.
func (s *Store) ReconciledUnknownOperations(ctx context.Context) ([]Operation, error) {
	return s.listObservedOperations(ctx, `SELECT operation_id, action, session_id, generation, response_json, created_at FROM operations WHERE json_extract(response_json, '$.outcome') = 'error' AND json_extract(response_json, '$.error.code') = 'operation_outcome_unknown' AND json_extract(response_json, '$._historical_reconciled') IS NULL ORDER BY created_at, operation_id`)
}

// MarkHistoricalUnknownReconciled preserves an uncertain operation and adds an
// operator evidence marker so it no longer blocks startup quiescence. It never
// changes the original outcome or deletes the journal record.
func (s *Store) MarkHistoricalUnknownReconciled(ctx context.Context, operationID string, evidence map[string]any) error {
	return s.withWrite(ctx, func(tx *Tx) error {
		operation, err := scanOperation(ctx, tx.conn, operationID)
		if err != nil {
			return err
		}
		outcome, _ := operation.Response["outcome"].(string)
		if outcome != "error" {
			return errors.New("operation is not finalized as an error")
		}
		control, ok := operation.Response["error"].(map[string]any)
		code, _ := control["code"].(string)
		if !ok || code != "operation_outcome_unknown" {
			return errors.New("operation is not historical unknown")
		}
		if _, already := operation.Response["_historical_reconciled"]; already {
			return nil
		}
		operation.Response["_historical_reconciled"] = evidence
		raw, err := json.Marshal(operation.Response)
		if err != nil {
			return err
		}
		_, err = tx.exec("UPDATE operations SET response_json = ? WHERE operation_id = ?", string(raw), operationID)
		return err
	})
}

func (s *Store) listObservedOperations(ctx context.Context, query string) ([]Operation, error) {
	return s.listObservedOperationsArgs(ctx, query)
}

func (s *Store) listObservedOperationsArgs(ctx context.Context, query string, args ...any) ([]Operation, error) {
	var values []Operation
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var value Operation
			var session sql.NullString
			var generation sql.NullInt64
			var raw string
			if err := rows.Scan(&value.OperationID, &value.Action, &session, &generation, &raw, &value.CreatedAt); err != nil {
				return err
			}
			value.SessionID, value.Generation = nullableString(session), nullableInt(generation)
			if err := decodeOperationJSON(raw, &value.Response); err != nil {
				return err
			}
			values = append(values, value)
		}
		return rows.Err()
	})
	return values, err
}

// LaterSuccessfulSessionOperations uses the journal's insertion order, not
// wall-clock timestamps, to find completed lease operations serialized after an
// intent. A later renew, release, expiry, or reacquire can fence an earlier
// uncertain lease operation without replaying it.
func (s *Store) LaterSuccessfulSessionOperations(ctx context.Context, operationID string) ([]Operation, error) {
	var values []Operation
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `SELECT later.operation_id, later.action, later.session_id, later.generation, later.response_json, later.created_at
			FROM operations AS original JOIN operations AS later ON later.session_id = original.session_id AND later.rowid > original.rowid
			WHERE original.operation_id = ? AND later.action IN ('acquire', 'renew', 'release', 'destroy', 'timer-expire') AND json_extract(later.response_json, '$.outcome') = 'success' ORDER BY later.rowid`, operationID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var value Operation
			var session sql.NullString
			var generation sql.NullInt64
			var raw string
			if err := rows.Scan(&value.OperationID, &value.Action, &session, &generation, &raw, &value.CreatedAt); err != nil {
				return err
			}
			value.SessionID, value.Generation = nullableString(session), nullableInt(generation)
			if err := decodeOperationJSON(raw, &value.Response); err != nil {
				return err
			}
			values = append(values, value)
		}
		return rows.Err()
	})
	return values, err
}

func (s *Store) ListPorts(ctx context.Context, taskID string) ([]Port, error) {
	var values []Port
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, "SELECT task_id, generation, port_name, protocol, host_port, vm_port, device_name, state, created_at FROM ports WHERE task_id = ? ORDER BY port_name, protocol", taskID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var value Port
			if err := rows.Scan(&value.TaskID, &value.Generation, &value.PortName, &value.Protocol, &value.HostPort, &value.VMPort, &value.DeviceName, &value.State, &value.CreatedAt); err != nil {
				return err
			}
			values = append(values, value)
		}
		return rows.Err()
	})
	return values, err
}

func (s *Store) UpsertPort(ctx context.Context, value Port) error {
	return s.withWrite(ctx, func(tx *Tx) error {
		return upsertPortTx(tx, value)
	})
}

// UpsertPortIf applies the native mapping only while the task's generation,
// lifecycle state and lease are still valid in the same write transaction.
func (s *Store) UpsertPortIf(ctx context.Context, value Port, condition TaskCondition) (bool, error) {
	matched := false
	err := s.withWrite(ctx, func(tx *Tx) error {
		var err error
		matched, err = taskConditionMatches(ctx, tx, value.TaskID, condition)
		if err != nil || !matched {
			return err
		}
		return upsertPortTx(tx, value)
	})
	return matched, err
}

func upsertPortTx(tx *Tx, value Port) error {
	_, err := tx.exec("INSERT INTO ports(task_id, generation, port_name, protocol, host_port, vm_port, device_name, state, created_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(task_id, port_name, protocol) DO UPDATE SET generation = excluded.generation, host_port = excluded.host_port, vm_port = excluded.vm_port, device_name = excluded.device_name, state = excluded.state WHERE generation IS NOT excluded.generation OR host_port IS NOT excluded.host_port OR vm_port IS NOT excluded.vm_port OR device_name IS NOT excluded.device_name OR state IS NOT excluded.state", value.TaskID, value.Generation, value.PortName, value.Protocol, value.HostPort, value.VMPort, value.DeviceName, value.State, value.CreatedAt)
	return err
}

func taskConditionMatches(ctx context.Context, tx *Tx, taskID string, condition TaskCondition) (bool, error) {
	var generation int64
	var state string
	var lease sql.NullString
	var held int
	err := tx.conn.QueryRowContext(ctx, "SELECT generation, state, lease_expires_at, EXISTS(SELECT 1 FROM task_holds h WHERE h.task_id = tasks.task_id) FROM tasks WHERE task_id = ?", taskID).Scan(&generation, &state, &lease, &held)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if condition.Generation != nil && generation != *condition.Generation {
		return false, nil
	}
	if len(condition.States) > 0 {
		matchedState := false
		for _, candidate := range condition.States {
			if state == candidate {
				matchedState = true
				break
			}
		}
		if !matchedState {
			return false, nil
		}
	}
	if condition.LeaseActiveAfter != nil && held == 0 {
		if !lease.Valid {
			return false, nil
		}
		expires, parseErr := time.Parse(time.RFC3339Nano, lease.String)
		if parseErr != nil {
			return false, fmt.Errorf("invalid lease timestamp: %w", parseErr)
		}
		if !expires.After(*condition.LeaseActiveAfter) {
			return false, nil
		}
	}
	if condition.LeaseExpiredAt != nil && lease.Valid {
		expires, parseErr := time.Parse(time.RFC3339Nano, lease.String)
		if parseErr != nil {
			return false, fmt.Errorf("invalid lease timestamp: %w", parseErr)
		}
		if expires.After(*condition.LeaseExpiredAt) {
			return false, nil
		}
	}
	if condition.NoHold && held == 1 {
		return false, nil
	}
	return true, nil
}

func (s *Store) DeletePort(ctx context.Context, taskID, name, protocol string) error {
	return s.withWrite(ctx, func(tx *Tx) error {
		_, err := tx.exec("DELETE FROM ports WHERE task_id = ? AND port_name = ? AND protocol = ?", taskID, name, protocol)
		return err
	})
}

func (s *Store) Audit(ctx context.Context, action, taskID, sessionID, outcome string, generation *int64, detail any) error {
	raw, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	s.auditSummaryMu.Lock()
	defer s.auditSummaryMu.Unlock()
	err = s.withWrite(ctx, func(tx *Tx) error {
		_, err := tx.exec("INSERT INTO audit(action, task_id, session_id, generation, outcome, detail_json, created_at) VALUES(?, ?, ?, ?, ?, ?, ?)", action, nullableStringArg(stringPointerIfNonEmpty(taskID)), nullableStringArg(stringPointerIfNonEmpty(sessionID)), nullableIntArg(generation), outcome, string(raw), time.Now().UTC().Format(time.RFC3339))
		return err
	})
	if err != nil {
		s.auditSummaryReady = false
		return err
	}
	// Keep the incremental cache only for local SQLite. Remote summaries are
	// rebuilt after withRead synchronizes the mirror with rqlite.
	if s.remote == nil && s.auditSummaryReady {
		var parsed any
		decoder := json.NewDecoder(strings.NewReader(string(raw)))
		decoder.UseNumber()
		if decodeErr := decoder.Decode(&parsed); decodeErr != nil {
			parsed = nil
		}
		addAuditSummary(&s.auditSummary, action, outcome, auditPhase(parsed), parsed, string(raw))
	}
	return nil
}

func (s *Store) AuditSummary(ctx context.Context) (AuditSummary, error) {
	view, _ := ctx.Value(readSnapshotKey{}).(*readSnapshot)
	useCache := s.remote == nil && (view == nil || view.store != s)
	if useCache {
		s.auditSummaryMu.Lock()
		defer s.auditSummaryMu.Unlock()
	}
	// A remote store must synchronize its mirror before every summary read;
	// the process-local cache cannot observe audit rows committed by the peer
	// slot. Local SQLite keeps the existing cache for the hot path.
	if useCache && s.auditSummaryReady {
		return cloneAuditSummary(s.auditSummary), nil
	}
	result := AuditSummary{
		Operations:          map[string]int64{},
		ImageUnpackFailures: map[string]int64{},
		Warnings:            map[string]int64{},
	}
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, "SELECT action, outcome, detail_json FROM audit")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var action, outcome string
			var raw sql.NullString
			if err := rows.Scan(&action, &outcome, &raw); err != nil {
				return err
			}
			var detail any
			if raw.Valid && raw.String != "" {
				decoder := json.NewDecoder(strings.NewReader(raw.String))
				decoder.UseNumber()
				if err := decoder.Decode(&detail); err != nil {
					detail = nil
				}
			}
			addAuditSummary(&result, action, outcome, auditPhase(detail), detail, raw.String)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		var managementTable string
		if err := conn.QueryRowContext(ctx, "SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'management_audit'").Scan(&managementTable); errors.Is(err, sql.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		managementRows, err := conn.QueryContext(ctx, "SELECT action, outcome, phase, detail_json FROM management_audit")
		if err != nil {
			return err
		}
		defer managementRows.Close()
		for managementRows.Next() {
			var action, outcome, phase string
			var raw sql.NullString
			if err := managementRows.Scan(&action, &outcome, &phase, &raw); err != nil {
				return err
			}
			var detail any
			if raw.Valid && raw.String != "" {
				decoder := json.NewDecoder(strings.NewReader(raw.String))
				decoder.UseNumber()
				if err := decoder.Decode(&detail); err != nil {
					detail = nil
				}
			}
			addAuditSummary(&result, action, outcome, phase, detail, raw.String)
		}
		return managementRows.Err()
	})
	if err != nil {
		if useCache {
			s.auditSummaryReady = false
		}
		return AuditSummary{}, err
	}
	if useCache {
		s.auditSummary = cloneAuditSummary(result)
		s.auditSummaryReady = true
	}
	return cloneAuditSummary(result), nil
}

func cloneAuditSummary(summary AuditSummary) AuditSummary {
	clone := AuditSummary{
		Operations:          make(map[string]int64, len(summary.Operations)),
		ImageUnpackFailures: make(map[string]int64, len(summary.ImageUnpackFailures)),
		Warnings:            make(map[string]int64, len(summary.Warnings)),
	}
	for key, value := range summary.Operations {
		clone.Operations[key] = value
	}
	for key, value := range summary.ImageUnpackFailures {
		clone.ImageUnpackFailures[key] = value
	}
	for key, value := range summary.Warnings {
		clone.Warnings[key] = value
	}
	return clone
}

func addAuditSummary(result *AuditSummary, action, outcome, phase string, detail any, raw string) {
	code := auditCode(detail)
	if code == "" {
		code = "unknown"
	}
	phase = strings.TrimSpace(phase)
	if phase == "" {
		phase = "unknown"
	}
	outcome = normalizeAuditOutcome(outcome)
	result.Operations[action+"|"+outcome+"|"+phase]++
	for _, warning := range auditWarnings(detail) {
		result.Warnings[warning]++
	}
	if outcome == "error" && (code == "memory_pressure" || code == "resource_unverified" || code == "capacity_insufficient") {
		result.Warnings[code]++
	}
	structuredUnpack := code == "image_unpack_failed" || auditField(detail, "failure_class", false) == "image_unpack"
	if structuredUnpack {
		code = "image_unpack_failed"
	}
	lower := strings.ToLower(raw)
	legacyUnpack := strings.Contains(lower, "unpack") && (strings.Contains(lower, "image") || strings.Contains(lower, "rootfs"))
	if (outcome == "error" || outcome == "unknown") && (structuredUnpack || (outcome == "error" && legacyUnpack)) {
		result.ImageUnpackFailures[phase+"|"+code]++
	}
}

func normalizeAuditOutcome(outcome string) string {
	switch outcome {
	case "succeeded":
		return "success"
	case "failed":
		return "error"
	case "outcome_unknown":
		return "unknown"
	default:
		return outcome
	}
}

func auditCode(value any) string {
	return auditField(value, "code", false)
}

func auditPhase(value any) string {
	// Error details carry the operation's concrete phase below the outer
	// dispatch audit record. Prefer that nested phase, then use the outer
	// operation_phase/phase fields, and keep the traversal deterministic.
	return auditField(value, "phase", true)
}

func auditField(value any, wanted string, nestedFirst bool) string {
	var visit func(any) string
	visit = func(current any) string {
		typed, ok := current.(map[string]any)
		if !ok {
			if values, ok := current.([]any); ok {
				for _, item := range values {
					if found := visit(item); found != "" {
						return found
					}
				}
			}
			return ""
		}
		if !nestedFirst {
			if text, ok := typed[wanted].(string); ok && text != "" {
				return text
			}
		}
		for _, key := range []string{"detail", "error", "cause"} {
			if found := visit(typed[key]); found != "" {
				return found
			}
		}
		if nestedFirst {
			for _, key := range []string{"operation_phase", "phase"} {
				if text, ok := typed[key].(string); ok && text != "" {
					return text
				}
			}
		}
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if key == wanted || key == "detail" || key == "error" || key == "cause" || key == "operation_phase" || key == "phase" {
				continue
			}
			if found := visit(typed[key]); found != "" {
				return found
			}
		}
		return ""
	}
	return visit(value)
}

func auditWarnings(value any) []string {
	var result []string
	var visit func(any)
	visit = func(current any) {
		switch typed := current.(type) {
		case map[string]any:
			for key, item := range typed {
				if key == "warnings" {
					if values, ok := item.([]any); ok {
						for _, rawWarning := range values {
							if warning, ok := rawWarning.(map[string]any); ok {
								if code, ok := warning["code"].(string); ok && code != "" {
									result = append(result, code)
								}
							}
						}
					}
				}
				visit(item)
			}
		case []any:
			for _, item := range typed {
				visit(item)
			}
		}
	}
	visit(value)
	return result
}

func nullableStringArg(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullableIntArg(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}

func stringPointerIfNonEmpty(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func newEpoch() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return fmt.Sprintf("%032x", uint64(time.Now().UnixNano()))
	}
	return hex.EncodeToString(value[:])
}

// HasLaterSuccessfulSessionOperation bounds the cached-release recovery probe
// to one boolean; recovery must not materialize an entire session history.
func (s *Store) HasLaterSuccessfulSessionOperation(ctx context.Context, operationID string) (bool, error) {
	var found bool
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		return conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM operations AS original JOIN operations AS later ON later.session_id = original.session_id AND later.rowid > original.rowid WHERE original.operation_id = ? AND later.action IN ('acquire', 'renew', 'release', 'timer-expire') AND json_extract(later.response_json, '$.outcome') = 'success')`, operationID).Scan(&found)
	})
	return found, err
}
