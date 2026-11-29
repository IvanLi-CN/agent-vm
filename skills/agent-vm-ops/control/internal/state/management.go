package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// managementStateMarkers is the single declaration of the durable-state shapes
// this control plane writes. Both the local and the rqlite bootstrap seed it, so
// the two backends can never drift apart.
var managementStateMarkers = []struct {
	Name    string
	Version int64
}{
	{Name: "legacy-agent-vm-core", Version: 1},
	{Name: "managed-image-catalog", Version: 1},
	{Name: "session-image-binding", Version: 1},
	{Name: "management-operation-audit", Version: 1},
	{Name: "oidc-return-path", Version: 1},
	{Name: "principal-identity", Version: 1},
	{Name: "token-revocation", Version: 1},
	{Name: "vm-hold", Version: 1},
	{Name: "browser-session-idle", Version: 1},
}

const managementSchema = `
CREATE TABLE IF NOT EXISTS state_capabilities (
  name TEXT NOT NULL,
  version INTEGER NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY (name, version)
);
CREATE TABLE IF NOT EXISTS managed_images (
  fingerprint TEXT PRIMARY KEY,
  version_label TEXT,
  architecture TEXT NOT NULL,
  instance_type TEXT NOT NULL,
  source_kind TEXT NOT NULL,
  source_id TEXT,
  state TEXT NOT NULL,
  integrity TEXT NOT NULL,
  suitability TEXT NOT NULL,
  findings_json TEXT NOT NULL DEFAULT '[]',
  is_default INTEGER NOT NULL DEFAULT 0,
  default_compatibility TEXT NOT NULL DEFAULT 'none',
  revision INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS managed_images_one_default ON managed_images(is_default) WHERE is_default = 1;
CREATE TABLE IF NOT EXISTS image_names (
 name TEXT PRIMARY KEY,
 fingerprint TEXT NOT NULL UNIQUE REFERENCES managed_images(fingerprint) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS managed_image_tombstones (
  fingerprint TEXT PRIMARY KEY,
  deleted_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS image_references (
  fingerprint TEXT NOT NULL,
  reference_kind TEXT NOT NULL,
  reference_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY (fingerprint, reference_kind, reference_id),
  FOREIGN KEY (fingerprint) REFERENCES managed_images(fingerprint) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS management_operations (
  operation_id TEXT PRIMARY KEY,
  action TEXT NOT NULL,
  target_kind TEXT NOT NULL,
  target_id TEXT NOT NULL,
  actor TEXT NOT NULL,
  reason TEXT NOT NULL,
  phase TEXT NOT NULL,
  status TEXT NOT NULL,
  request_json TEXT NOT NULL,
  result_json TEXT,
  error_json TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS management_audit (
  event_id TEXT PRIMARY KEY,
  operation_id TEXT,
  action TEXT NOT NULL,
  actor TEXT NOT NULL,
  reason TEXT NOT NULL,
  target_json TEXT NOT NULL,
  outcome TEXT NOT NULL,
  phase TEXT NOT NULL,
  detail_json TEXT,
  occurred_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS oidc_transactions (
  transaction_id TEXT PRIMARY KEY,
  state_digest TEXT NOT NULL UNIQUE,
  nonce_digest TEXT NOT NULL,
  code_verifier_sealed TEXT NOT NULL,
  binding_cookie_digest TEXT NOT NULL,
  client_id TEXT NOT NULL,
  redirect_uri TEXT NOT NULL,
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  consumed_at TEXT
);
CREATE TABLE IF NOT EXISTS oidc_transaction_return_paths (
  state_digest TEXT PRIMARY KEY,
  return_to TEXT NOT NULL,
  FOREIGN KEY (state_digest) REFERENCES oidc_transactions(state_digest) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS browser_sessions (
  session_digest TEXT PRIMARY KEY,
  issuer TEXT NOT NULL,
  subject TEXT NOT NULL,
  csrf_digest TEXT NOT NULL,
  capabilities_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  revoked_at TEXT
);
CREATE TABLE IF NOT EXISTS agent_tokens (
  token_id TEXT PRIMARY KEY,
  token_digest TEXT NOT NULL UNIQUE,
  operation_id TEXT NOT NULL UNIQUE,
  request_digest TEXT NOT NULL,
  issuer TEXT NOT NULL,
  subject TEXT NOT NULL,
  scopes_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  resource_version TEXT NOT NULL,
  revoked_at TEXT,
  plaintext_disclosure TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS management_confirmations (
  confirmation_digest TEXT PRIMARY KEY,
  subject TEXT NOT NULL,
  action TEXT NOT NULL,
  target TEXT NOT NULL,
  target_version TEXT NOT NULL,
  params_digest TEXT NOT NULL,
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  consumed_at TEXT
);`

var imageFingerprintPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

type ImageReferenceCounts struct {
	Default         int `json:"default"`
	Active          int `json:"active"`
	Cached          int `json:"cached"`
	Releasing       int `json:"releasing"`
	PendingCreation int `json:"pending_creation"`
	Verification    int `json:"verification"`
}

func (c ImageReferenceCounts) Total() int {
	return c.Default + c.Active + c.Cached + c.Releasing + c.PendingCreation + c.Verification
}

type ManagedImage struct {
	Fingerprint          string
	Name                 *string
	VersionLabel         *string
	Architecture         string
	InstanceType         string
	SourceKind           string
	SourceID             *string
	State                string
	Integrity            string
	Suitability          string
	Findings             []string
	IsDefault            bool
	DefaultCompatibility string
	Revision             int64
	CreatedAt            string
	UpdatedAt            string
	References           ImageReferenceCounts
}

type ImageFilter struct {
	State            string
	Architecture     string
	Query            string
	AfterCreatedAt   string
	AfterFingerprint string
	Limit            int
}

type ManagementCapability struct {
	Name    string `json:"name"`
	Version int64  `json:"version"`
}

type ManagementOperation struct {
	OperationID string
	Action      string
	TargetKind  string
	TargetID    string
	Actor       string
	Reason      string
	Phase       string
	Status      string
	Request     map[string]any
	Result      map[string]any
	Error       map[string]any
	CreatedAt   string
	UpdatedAt   string
}

type ManagementAudit struct {
	EventID     string
	OperationID *string
	Action      string
	Actor       string
	Reason      string
	Target      map[string]any
	Outcome     string
	Phase       string
	Detail      map[string]any
	OccurredAt  string
}

// ManagementOperationFilter describes a bounded, database-backed operation
// history page. Cursor fields use the same descending (created_at, id) order
// exposed by the management API.
type ManagementOperationFilter struct {
	Status           string
	Phase            string
	Action           string
	Actor            string
	TargetID         string
	Query            string
	AfterCreatedAt   string
	AfterOperationID string
	Limit            int
}

// ManagementAuditFilter describes a bounded, database-backed audit page.
type ManagementAuditFilter struct {
	From            string
	To              string
	Actor           string
	Action          string
	OperationID     string
	TargetID        string
	AfterOccurredAt string
	AfterEventID    string
	Limit           int
}

type ImageReferenceError struct {
	Counts  ImageReferenceCounts
	Default bool
}

func (err *ImageReferenceError) Error() string {
	if err.Default {
		return "default_image_required"
	}
	return "image_referenced"
}

func (s *Store) ensureManagementBaseSchema(ctx context.Context) error {
	if s.remote != nil {
		return s.remote.ensureManagementSchema(ctx)
	}
	return s.withWrite(ctx, func(tx *Tx) error {
		if _, err := tx.exec(managementSchema); err != nil {
			return fmt.Errorf("create management schema: %w", err)
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		for _, marker := range managementStateMarkers {
			if _, err := tx.exec("INSERT OR IGNORE INTO state_capabilities(name, version, created_at) VALUES(?, ?, ?)", marker.Name, marker.Version, now); err != nil {
				return fmt.Errorf("record state capability: %w", err)
			}
		}
		if _, err := tx.exec("INSERT OR IGNORE INTO meta(key, value) VALUES('management_selection_revision', '1')"); err != nil {
			return fmt.Errorf("initialize management selection revision: %w", err)
		}
		if _, err := tx.exec("INSERT OR IGNORE INTO meta(key, value) VALUES('management_catalog_revision', '1')"); err != nil {
			return fmt.Errorf("initialize management catalog revision: %w", err)
		}
		if _, err := tx.execWithoutEpoch("INSERT OR IGNORE INTO meta(key, value) VALUES(?, 'initial')", managementAuthEpochKey); err != nil {
			return fmt.Errorf("initialize management auth epoch: %w", err)
		}
		// Schema and capability bootstrap are compatibility metadata, not a
		// business mutation. Preserve the existing observation epoch.
		tx.changed = false
		tx.authChanged = false
		return nil
	})
}

func (s *Store) SeedLegacyImage(ctx context.Context, fingerprint string) error {
	if !imageFingerprintPattern.MatchString(fingerprint) {
		return errors.New("invalid legacy image fingerprint")
	}
	if err := s.EnsureManagementSchema(ctx); err != nil {
		return err
	}
	unlock := s.LockImageSelection()
	defer unlock()
	return s.withWrite(ctx, func(tx *Tx) error {
		fingerprints := []string{fingerprint}
		rows, err := tx.conn.QueryContext(ctx, "SELECT DISTINCT image_fingerprint FROM tasks")
		if err != nil {
			return err
		}
		for rows.Next() {
			var candidate string
			if err := rows.Scan(&candidate); err != nil {
				rows.Close()
				return err
			}
			if imageFingerprintPattern.MatchString(candidate) && candidate != fingerprint {
				fingerprints = append(fingerprints, candidate)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, candidate := range fingerprints {
			var tombstone int
			err := tx.conn.QueryRowContext(ctx, "SELECT 1 FROM managed_image_tombstones WHERE fingerprint = ?", candidate).Scan(&tombstone)
			if err == nil {
				continue
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			var exists int
			err = tx.conn.QueryRowContext(ctx, "SELECT 1 FROM managed_images WHERE fingerprint = ?", candidate).Scan(&exists)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if errors.Is(err, sql.ErrNoRows) {
				now := time.Now().UTC().Format(time.RFC3339Nano)
				label := "legacy-history"
				if candidate == fingerprint {
					label = "legacy-default"
				}
				if _, err := tx.exec(`INSERT INTO managed_images(fingerprint, version_label, architecture, instance_type, source_kind, source_id, state, integrity, suitability, findings_json, is_default, default_compatibility, revision, created_at, updated_at)
VALUES(?, ?, ?, 'container', 'legacy_config', NULL, 'available', 'legacy_unverified', 'not_assessed', '[]', 0, 'legacy_unverified', 1, ?, ?)`, candidate, label, "x86_64", now, now); err != nil {
					return err
				}
				if err := allocateImageName(ctx, tx, candidate, label); err != nil {
					return err
				}
			}
		}
		var current string
		err = tx.conn.QueryRowContext(ctx, "SELECT fingerprint FROM managed_images WHERE is_default = 1").Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			_, err = tx.exec("UPDATE managed_images SET is_default = 1, default_compatibility = 'legacy_unverified', revision = revision + 1, updated_at = ? WHERE fingerprint = ?", time.Now().UTC().Format(time.RFC3339Nano), fingerprint)
			return err
		}
		return err
	})
}

func (s *Store) CurrentDefaultImage(ctx context.Context) (string, bool, error) {
	var fingerprint string
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		err := conn.QueryRowContext(ctx, "SELECT fingerprint FROM managed_images WHERE is_default = 1").Scan(&fingerprint)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	if isMissingManagementTable(err, "managed_images") {
		// Format-2/3 controllers may read a legacy database before the
		// management migration has created its additive tables. The lifecycle
		// path already has the configured image fallback, so absence is a
		// valid compatibility result rather than a SQLite failure.
		return "", false, nil
	}
	return fingerprint, fingerprint != "" && err == nil, err
}

func (s *Store) ImageSelectionVersion(ctx context.Context) (string, error) {
	var raw string
	if err := s.withRead(ctx, func(conn *sql.Conn) error {
		err := conn.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = 'management_selection_revision'").Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			raw = "1"
			return nil
		}
		return err
	}); err != nil {
		return "", err
	}
	if _, err := strconv.ParseInt(raw, 10, 64); err != nil {
		return "", fmt.Errorf("invalid management selection revision: %w", err)
	}
	return "image-selection:revision-" + raw, nil
}

func (s *Store) ImageCatalogVersion(ctx context.Context) (string, error) {
	var raw string
	if err := s.withRead(ctx, func(conn *sql.Conn) error {
		err := conn.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = 'management_catalog_revision'").Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			raw = "1"
			return nil
		}
		return err
	}); err != nil {
		return "", err
	}
	if _, err := strconv.ParseInt(raw, 10, 64); err != nil {
		return "", fmt.Errorf("invalid management catalog revision: %w", err)
	}
	return "image-catalog:revision-" + raw, nil
}

func (s *Store) ListManagedImages(ctx context.Context, filter ImageFilter) ([]ManagedImage, error) {
	var values []ManagedImage
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		query := `SELECT i.fingerprint, i.version_label, i.architecture, i.instance_type, i.source_kind, i.source_id,
i.state, i.integrity, i.suitability, i.findings_json, i.is_default, i.default_compatibility, i.revision, i.created_at, i.updated_at,
(SELECT COUNT(*) FROM tasks t WHERE t.image_fingerprint = i.fingerprint AND t.state = 'active'),
(SELECT COUNT(*) FROM tasks t WHERE t.image_fingerprint = i.fingerprint AND t.state = 'cached'),
(SELECT COUNT(*) FROM tasks t WHERE t.image_fingerprint = i.fingerprint AND t.state IN ('closing', 'deleting', 'failed')),
(SELECT COUNT(*) FROM (
 SELECT t.task_id AS reference_id FROM tasks t WHERE t.image_fingerprint = i.fingerprint AND t.state = 'preparing'
 UNION
 SELECT r.reference_id FROM image_references r WHERE r.fingerprint = i.fingerprint AND r.reference_kind = 'pending_creation'
 UNION SELECT o.operation_id FROM operations o WHERE o.action='acquire' AND json_extract(o.response_json,'$.outcome')='pending' AND json_extract(o.response_json,'$._image_fingerprint')=i.fingerprint
)),
(SELECT COUNT(*) FROM image_references r WHERE r.fingerprint = i.fingerprint AND r.reference_kind = 'verification'),
(SELECT name FROM image_names n WHERE n.fingerprint=i.fingerprint)
FROM managed_images i`
		conditions := []string{}
		args := []any{}
		if filter.State != "" {
			conditions = append(conditions, "i.state = ?")
			args = append(args, filter.State)
		}
		if filter.Architecture != "" {
			conditions = append(conditions, "i.architecture = ?")
			args = append(args, filter.Architecture)
		}
		if filter.Query != "" {
			conditions = append(conditions, "(i.fingerprint LIKE ? ESCAPE '\\' OR COALESCE(i.version_label, '') LIKE ? ESCAPE '\\' OR COALESCE((SELECT name FROM image_names n WHERE n.fingerprint=i.fingerprint),'') LIKE ? ESCAPE '\\')")
			literal := strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(filter.Query)
			like := "%" + literal + "%"
			args = append(args, like, like, like)
		}
		if len(conditions) > 0 {
			query += " WHERE " + strings.Join(conditions, " AND ")
		}
		query += " ORDER BY i.created_at DESC, i.fingerprint"
		rows, err := conn.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			value, err := scanManagedImage(rows)
			if err != nil {
				return err
			}
			values = append(values, *value)
		}
		return rows.Err()
	})
	return values, err
}

// ListManagedImagesPage applies management image filters in SQLite and reads
// at most limit+1 rows to determine whether another page exists.
func (s *Store) ListManagedImagesPage(ctx context.Context, filter ImageFilter) ([]ManagedImage, bool, error) {
	limit := filter.Limit
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	conditions := []string{}
	args := []any{}
	if filter.State != "" {
		conditions = append(conditions, "i.state = ?")
		args = append(args, filter.State)
	}
	if filter.Architecture != "" {
		conditions = append(conditions, "i.architecture = ?")
		args = append(args, filter.Architecture)
	}
	if filter.Query != "" {
		conditions = append(conditions, "(i.fingerprint LIKE ? ESCAPE '\\' OR COALESCE(i.version_label, '') LIKE ? ESCAPE '\\' OR COALESCE((SELECT name FROM image_names n WHERE n.fingerprint=i.fingerprint),'') LIKE ? ESCAPE '\\')")
		literal := strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(filter.Query)
		like := "%" + literal + "%"
		args = append(args, like, like, like)
	}
	if filter.AfterCreatedAt != "" || filter.AfterFingerprint != "" {
		conditions = append(conditions, "(i.created_at < ? OR (i.created_at = ? AND i.fingerprint > ?))")
		args = append(args, filter.AfterCreatedAt, filter.AfterCreatedAt, filter.AfterFingerprint)
	}
	query := `SELECT i.fingerprint, i.version_label, i.architecture, i.instance_type, i.source_kind, i.source_id,
i.state, i.integrity, i.suitability, i.findings_json, i.is_default, i.default_compatibility, i.revision, i.created_at, i.updated_at,
(SELECT COUNT(*) FROM tasks t WHERE t.image_fingerprint = i.fingerprint AND t.state = 'active'),
(SELECT COUNT(*) FROM tasks t WHERE t.image_fingerprint = i.fingerprint AND t.state = 'cached'),
(SELECT COUNT(*) FROM tasks t WHERE t.image_fingerprint = i.fingerprint AND t.state IN ('closing', 'deleting', 'failed')),
(SELECT COUNT(*) FROM (
 SELECT t.task_id AS reference_id FROM tasks t WHERE t.image_fingerprint = i.fingerprint AND t.state = 'preparing'
 UNION
 SELECT r.reference_id FROM image_references r WHERE r.fingerprint = i.fingerprint AND r.reference_kind = 'pending_creation'
 UNION SELECT o.operation_id FROM operations o WHERE o.action='acquire' AND json_extract(o.response_json,'$.outcome')='pending' AND json_extract(o.response_json,'$._image_fingerprint')=i.fingerprint
)),
(SELECT COUNT(*) FROM image_references r WHERE r.fingerprint = i.fingerprint AND r.reference_kind = 'verification'),
(SELECT name FROM image_names n WHERE n.fingerprint=i.fingerprint)
FROM managed_images i`
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += " ORDER BY i.created_at DESC, i.fingerprint LIMIT ?"
	args = append(args, limit+1)
	values := make([]ManagedImage, 0, limit)
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			value, err := scanManagedImage(rows)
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
	hasMore := len(values) > limit
	if hasMore {
		values = values[:limit]
	}
	return values, hasMore, nil
}

func (s *Store) GetManagedImage(ctx context.Context, fingerprint string) (*ManagedImage, error) {
	var value *ManagedImage
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		row := conn.QueryRowContext(ctx, `SELECT i.fingerprint, i.version_label, i.architecture, i.instance_type, i.source_kind, i.source_id,
i.state, i.integrity, i.suitability, i.findings_json, i.is_default, i.default_compatibility, i.revision, i.created_at, i.updated_at,
(SELECT COUNT(*) FROM tasks t WHERE t.image_fingerprint = i.fingerprint AND t.state = 'active'),
(SELECT COUNT(*) FROM tasks t WHERE t.image_fingerprint = i.fingerprint AND t.state = 'cached'),
(SELECT COUNT(*) FROM tasks t WHERE t.image_fingerprint = i.fingerprint AND t.state IN ('closing', 'deleting', 'failed')),
(SELECT COUNT(*) FROM (
 SELECT t.task_id AS reference_id FROM tasks t WHERE t.image_fingerprint = i.fingerprint AND t.state = 'preparing'
 UNION
 SELECT r.reference_id FROM image_references r WHERE r.fingerprint = i.fingerprint AND r.reference_kind = 'pending_creation'
 UNION SELECT o.operation_id FROM operations o WHERE o.action='acquire' AND json_extract(o.response_json,'$.outcome')='pending' AND json_extract(o.response_json,'$._image_fingerprint')=i.fingerprint
)),
(SELECT COUNT(*) FROM image_references r WHERE r.fingerprint = i.fingerprint AND r.reference_kind = 'verification'),
(SELECT name FROM image_names n WHERE n.fingerprint=i.fingerprint)
FROM managed_images i WHERE i.fingerprint = ?`, fingerprint)
		image, err := scanManagedImage(row)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err == nil {
			value = image
		}
		return err
	})
	return value, err
}

// CachedImageUsable verifies the catalog state before a cached guest can be
// resumed. Older unit fixtures and legacy protocol-4 stores may not have the
// management schema yet; those stores retain the legacy behaviour until a
// management-capable release performs its additive migration during startup.
func (s *Store) CachedImageUsable(ctx context.Context, fingerprint string, allowLegacy bool) (bool, error) {
	usable := false
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		var table string
		err := conn.QueryRowContext(ctx, "SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'managed_images'").Scan(&table)
		if errors.Is(err, sql.ErrNoRows) {
			usable = true
			return nil
		}
		if err != nil {
			return err
		}
		var stateValue, integrity, suitability, compatibility, sourceKind string
		err = conn.QueryRowContext(ctx, "SELECT state, integrity, suitability, default_compatibility, source_kind FROM managed_images WHERE fingerprint = ?", fingerprint).Scan(&stateValue, &integrity, &suitability, &compatibility, &sourceKind)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		usable = stateValue == "available" && ((integrity == "passed" && suitability == "passed") || (allowLegacy && integrity == "legacy_unverified" && suitability == "not_assessed" && compatibility == "legacy_unverified" && sourceKind == "legacy_config"))
		return nil
	})
	return usable, err
}

func scanManagedImage(row scanner) (*ManagedImage, error) {
	var value ManagedImage
	var label, sourceID, name sql.NullString
	var findings string
	var isDefault int
	var active, cached, releasing, pending, verification int
	if err := row.Scan(&value.Fingerprint, &label, &value.Architecture, &value.InstanceType, &value.SourceKind, &sourceID,
		&value.State, &value.Integrity, &value.Suitability, &findings, &isDefault, &value.DefaultCompatibility, &value.Revision, &value.CreatedAt, &value.UpdatedAt,
		&active, &cached, &releasing, &pending, &verification, &name); err != nil {
		return nil, err
	}
	value.VersionLabel = nullableString(label)
	value.Name = nullableString(name)
	value.SourceID = nullableString(sourceID)
	value.IsDefault = isDefault != 0
	if err := json.Unmarshal([]byte(findings), &value.Findings); err != nil {
		return nil, fmt.Errorf("managed image findings: %w", err)
	}
	value.References = ImageReferenceCounts{Default: isDefault, Active: active, Cached: cached, Releasing: releasing, PendingCreation: pending, Verification: verification}
	return &value, nil
}

func (s *Store) InsertManagedImage(ctx context.Context, value ManagedImage) error {
	if !imageFingerprintPattern.MatchString(value.Fingerprint) {
		return errors.New("invalid image fingerprint")
	}
	unlock := s.LockImageSelection()
	defer unlock()
	findingsValue := value.Findings
	if findingsValue == nil {
		findingsValue = []string{}
	}
	findings, err := json.Marshal(findingsValue)
	if err != nil {
		return err
	}
	now := value.CreatedAt
	if now == "" {
		now = time.Now().UTC().Format(time.RFC3339Nano)
	}
	updated := value.UpdatedAt
	if updated == "" {
		updated = now
	}
	if value.Revision <= 0 {
		value.Revision = 1
	}
	return s.withWrite(ctx, func(tx *Tx) error {
		_, err := tx.exec(`INSERT INTO managed_images(fingerprint, version_label, architecture, instance_type, source_kind, source_id, state, integrity, suitability, findings_json, is_default, default_compatibility, revision, created_at, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, value.Fingerprint, nullableStringArg(value.VersionLabel), value.Architecture, value.InstanceType, value.SourceKind, nullableStringArg(value.SourceID), value.State, value.Integrity, value.Suitability, string(findings), boolInt(value.IsDefault), value.DefaultCompatibility, value.Revision, now, updated)
		if err != nil {
			return err
		}
		if value.Name != nil {
			normalized, err := NormalizeImageName(*value.Name)
			if err != nil {
				return err
			}
			var count int
			if err := tx.conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM image_names WHERE name=?", normalized).Scan(&count); err != nil {
				return err
			}
			if count != 0 {
				return imageError("image_name_conflict", "name already belongs to an image")
			}
			if _, err := tx.exec("INSERT INTO image_names(name,fingerprint) VALUES(?,?)", normalized, value.Fingerprint); err != nil {
				return err
			}
		} else {
			label := ""
			if value.VersionLabel != nil {
				label = *value.VersionLabel
			}
			if err := allocateImageName(ctx, tx, value.Fingerprint, label); err != nil {
				return err
			}
		}
		return bumpImageCatalogRevision(tx)
	})
}

func (s *Store) UpdateManagedImageVerification(ctx context.Context, fingerprint, integrity, suitability string, findings []string, nextState string) error {
	findingsValue := findings
	if findingsValue == nil {
		findingsValue = []string{}
	}
	raw, err := json.Marshal(findingsValue)
	if err != nil {
		return err
	}
	return s.withWrite(ctx, func(tx *Tx) error {
		result, err := tx.exec("UPDATE managed_images SET integrity = ?, suitability = ?, findings_json = ?, state = ?, revision = revision + 1, updated_at = ? WHERE fingerprint = ?", integrity, suitability, string(raw), nextState, time.Now().UTC().Format(time.RFC3339Nano), fingerprint)
		if err != nil {
			return err
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if rows > 0 {
			return bumpImageCatalogRevision(tx)
		}
		return nil
	})
}

func (s *Store) SelectManagedImage(ctx context.Context, fingerprint, expectedVersion string) (string, error) {
	if err := s.EnsureManagementSchema(ctx); err != nil {
		return "", err
	}
	unlock := s.LockImageSelection()
	defer unlock()
	var version string
	err := s.withWrite(ctx, func(tx *Tx) error {
		var currentRevision string
		if err := tx.conn.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = 'management_selection_revision'").Scan(&currentRevision); err != nil {
			return err
		}
		currentNumber, err := strconv.ParseInt(currentRevision, 10, 64)
		if err != nil {
			return fmt.Errorf("invalid management selection revision: %w", err)
		}
		currentVersion := "image-selection:revision-" + currentRevision
		if expectedVersion == "" {
			return errors.New("invalid_request: selection target_version is required")
		}
		if expectedVersion != currentVersion {
			return fmt.Errorf("stale_target: expected %s, current %s", expectedVersion, currentVersion)
		}
		var stateValue, integrity, suitability string
		if err := tx.conn.QueryRowContext(ctx, "SELECT state, integrity, suitability FROM managed_images WHERE fingerprint = ?", fingerprint).Scan(&stateValue, &integrity, &suitability); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("not_found: managed image does not exist")
			}
			return err
		}
		if stateValue != "available" || integrity != "passed" || suitability != "passed" {
			return errors.New("image_not_applicable: image is not fully verified")
		}
		if _, err := tx.exec("UPDATE managed_images SET is_default = 0, revision = revision + 1, updated_at = ? WHERE is_default = 1", time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
		newNumber := currentNumber + 1
		if _, err := tx.exec("UPDATE managed_images SET is_default = 1, default_compatibility = 'none', revision = revision + 1, updated_at = ? WHERE fingerprint = ?", time.Now().UTC().Format(time.RFC3339Nano), fingerprint); err != nil {
			return err
		}
		if _, err := tx.exec("UPDATE meta SET value = ? WHERE key = 'management_selection_revision'", strconv.FormatInt(newNumber, 10)); err != nil {
			return err
		}
		version = "image-selection:revision-" + strconv.FormatInt(newNumber, 10)
		return nil
	})
	return version, err
}

func (s *Store) RetireManagedImage(ctx context.Context, fingerprint string) error {
	return s.withWrite(ctx, func(tx *Tx) error {
		var isDefault int
		if err := tx.conn.QueryRowContext(ctx, "SELECT is_default FROM managed_images WHERE fingerprint = ?", fingerprint).Scan(&isDefault); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("not_found: managed image does not exist")
			}
			return err
		}
		if isDefault != 0 {
			return errors.New("default_image_required: select another default before retiring this image")
		}
		result, err := tx.exec("UPDATE managed_images SET state = 'retired', revision = revision + 1, updated_at = ? WHERE fingerprint = ? AND state != 'retired'", time.Now().UTC().Format(time.RFC3339Nano), fingerprint)
		if err != nil {
			return err
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if rows > 0 {
			return bumpImageCatalogRevision(tx)
		}
		return nil
	})
}

func (s *Store) DeleteManagedImage(ctx context.Context, fingerprint string) error {
	return s.withWrite(ctx, func(tx *Tx) error {
		var isDefault int
		if err := tx.conn.QueryRowContext(ctx, "SELECT is_default FROM managed_images WHERE fingerprint = ?", fingerprint).Scan(&isDefault); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("not_found: managed image does not exist")
			}
			return err
		}
		if isDefault != 0 {
			return &ImageReferenceError{Default: true, Counts: ImageReferenceCounts{Default: 1}}
		}
		var counts ImageReferenceCounts
		if err := tx.conn.QueryRowContext(ctx, `SELECT
(SELECT COUNT(*) FROM tasks WHERE image_fingerprint = ? AND state = 'active'),
(SELECT COUNT(*) FROM tasks WHERE image_fingerprint = ? AND state = 'cached'),
(SELECT COUNT(*) FROM tasks WHERE image_fingerprint = ? AND state IN ('closing', 'deleting', 'failed')),
(SELECT COUNT(*) FROM (
 SELECT task_id AS reference_id FROM tasks WHERE image_fingerprint = ? AND state = 'preparing'
 UNION
 SELECT reference_id FROM image_references WHERE fingerprint = ? AND reference_kind = 'pending_creation'
 UNION SELECT operation_id FROM operations WHERE action='acquire' AND json_extract(response_json,'$.outcome')='pending' AND json_extract(response_json,'$._image_fingerprint')=?
)),
			(SELECT COUNT(*) FROM image_references WHERE fingerprint = ? AND reference_kind = 'verification')`, fingerprint, fingerprint, fingerprint, fingerprint, fingerprint, fingerprint, fingerprint).Scan(&counts.Active, &counts.Cached, &counts.Releasing, &counts.PendingCreation, &counts.Verification); err != nil {
			return err
		}
		if counts.Total() > 0 {
			return &ImageReferenceError{Counts: counts}
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := tx.exec("INSERT OR IGNORE INTO managed_image_tombstones(fingerprint, deleted_at) VALUES(?, ?)", fingerprint, now); err != nil {
			return err
		}
		result, err := tx.exec("DELETE FROM managed_images WHERE fingerprint = ?", fingerprint)
		if err != nil {
			return err
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if rows > 0 {
			return bumpImageCatalogRevision(tx)
		}
		return nil
	})
}

func bumpImageCatalogRevision(tx *Tx) error {
	var raw string
	if err := tx.conn.QueryRowContext(context.Background(), "SELECT value FROM meta WHERE key = 'management_catalog_revision'").Scan(&raw); err != nil {
		return err
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid management catalog revision: %w", err)
	}
	_, err = tx.exec("UPDATE meta SET value = ? WHERE key = 'management_catalog_revision'", strconv.FormatInt(value+1, 10))
	return err
}

func (s *Store) AddImageReference(ctx context.Context, fingerprint, kind, referenceID string) error {
	if fingerprint == "" || referenceID == "" {
		return errors.New("image reference requires fingerprint and id")
	}
	if kind != "pending_creation" && kind != "verification" {
		return errors.New("unsupported image reference kind")
	}
	unlock := s.LockImageSelection()
	defer unlock()
	return s.withWrite(ctx, func(tx *Tx) error {
		_, err := tx.exec("INSERT OR IGNORE INTO image_references(fingerprint, reference_kind, reference_id, created_at) VALUES(?, ?, ?, ?)", fingerprint, kind, referenceID, time.Now().UTC().Format(time.RFC3339Nano))
		return err
	})
}

func (s *Store) RemoveImageReference(ctx context.Context, fingerprint, kind, referenceID string) error {
	unlock := s.LockImageSelection()
	defer unlock()
	return s.withWrite(ctx, func(tx *Tx) error {
		_, err := tx.exec("DELETE FROM image_references WHERE fingerprint = ? AND reference_kind = ? AND reference_id = ?", fingerprint, kind, referenceID)
		return err
	})
}

func (s *Store) TransitionManagementOperation(ctx context.Context, operationID, expectedStatus, phase, status string) (*ManagementOperation, bool, error) {
	var value *ManagementOperation
	claimed := false
	err := s.withWrite(ctx, func(tx *Tx) error {
		claimed = false
		current, err := scanManagementOperation(ctx, tx.conn, operationID)
		if err != nil {
			return err
		}
		value = current
		if current.Status != expectedStatus {
			return nil
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := tx.exec("UPDATE management_operations SET phase = ?, status = ?, updated_at = ? WHERE operation_id = ? AND status = ?", phase, status, now, operationID, expectedStatus); err != nil {
			return err
		}
		value.Phase, value.Status, value.UpdatedAt = phase, status, now
		claimed = true
		return nil
	})
	return value, claimed, err
}

// TransitionManagementOperationUnlessDraining atomically checks the durable
// admission fence before claiming an upload for native processing. A release
// drain that wins the writer transaction prevents a later upload from
// entering Incus after convergence has been observed.
func (s *Store) TransitionManagementOperationUnlessDraining(ctx context.Context, operationID, expectedStatus, phase, status string) (*ManagementOperation, bool, error) {
	var value *ManagementOperation
	claimed := false
	err := s.withWrite(ctx, func(tx *Tx) error {
		claimed = false
		var draining string
		if err := tx.conn.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = 'draining'").Scan(&draining); err == nil && draining == "1" {
			return errors.New("draining: new management action is refused while the control plane is draining")
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		current, err := scanManagementOperation(ctx, tx.conn, operationID)
		if err != nil {
			return err
		}
		value = current
		if current.Status != expectedStatus {
			return nil
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := tx.exec("UPDATE management_operations SET phase = ?, status = ?, updated_at = ? WHERE operation_id = ? AND status = ?", phase, status, now, operationID, expectedStatus); err != nil {
			return err
		}
		value.Phase, value.Status, value.UpdatedAt = phase, status, now
		claimed = true
		return nil
	})
	return value, claimed, err
}

// TransitionManagementOperationUnlessReleaseDraining fences maintenance work
// once a release transaction owns the durable admission drain. Browser-led
// maintenance may still run during an ownerless or operation-owned drain, but
// no reconcile/GC native effect may cross the release activation boundary
// after the wrapper has observed convergence.
func (s *Store) TransitionManagementOperationUnlessReleaseDraining(ctx context.Context, operationID, expectedStatus, phase, status string) (*ManagementOperation, bool, error) {
	var value *ManagementOperation
	claimed := false
	err := s.withWrite(ctx, func(tx *Tx) error {
		claimed = false
		var draining, owner string
		if err := tx.conn.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = 'draining'").Scan(&draining); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := tx.conn.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = 'drain_owner'").Scan(&owner); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if draining == "1" && strings.HasPrefix(owner, "release-") {
			return errors.New("draining: release activation fence refuses new maintenance effects")
		}
		current, err := scanManagementOperation(ctx, tx.conn, operationID)
		if err != nil {
			return err
		}
		value = current
		if current.Status != expectedStatus {
			return nil
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := tx.exec("UPDATE management_operations SET phase = ?, status = ?, updated_at = ? WHERE operation_id = ? AND status = ?", phase, status, now, operationID, expectedStatus); err != nil {
			return err
		}
		value.Phase, value.Status, value.UpdatedAt = phase, status, now
		claimed = true
		return nil
	})
	return value, claimed, err
}

func (s *Store) Capabilities(ctx context.Context) ([]ManagementCapability, error) {
	var values []ManagementCapability
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, "SELECT name, version FROM state_capabilities ORDER BY name, version")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var value ManagementCapability
			if err := rows.Scan(&value.Name, &value.Version); err != nil {
				return err
			}
			values = append(values, value)
		}
		return rows.Err()
	})
	if isMissingManagementTable(err, "state_capabilities") {
		// drain-status serializes nil as JSON null. The release wrapper then
		// validates the legacy core schema directly and supplies the explicit
		// legacy-agent-vm-core@1 capability marker.
		return nil, nil
	}
	return values, err
}

func isMissingManagementTable(err error, table string) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "no such table: "+strings.ToLower(table))
}

func (s *Store) ClaimManagementOperation(ctx context.Context, value ManagementOperation) (*ManagementOperation, error) {
	request, err := json.Marshal(value.Request)
	if err != nil {
		return nil, err
	}
	var existing *ManagementOperation
	err = s.withWrite(ctx, func(tx *Tx) error {
		current, scanErr := scanManagementOperation(ctx, tx.conn, value.OperationID)
		if scanErr == nil {
			existing = current
			return nil
		}
		if !errors.Is(scanErr, sql.ErrNoRows) {
			return scanErr
		}
		now := value.CreatedAt
		if now == "" {
			now = time.Now().UTC().Format(time.RFC3339Nano)
		}
		if value.UpdatedAt == "" {
			value.UpdatedAt = now
		}
		_, err := tx.exec(`INSERT INTO management_operations(operation_id, action, target_kind, target_id, actor, reason, phase, status, request_json, result_json, error_json, created_at, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, ?, ?)`, value.OperationID, value.Action, value.TargetKind, value.TargetID, value.Actor, value.Reason, value.Phase, value.Status, string(request), now, value.UpdatedAt)
		return err
	})
	return existing, err
}

func (s *Store) ClaimManagementOperationWithAudit(ctx context.Context, value ManagementOperation, audit ManagementAudit) (*ManagementOperation, error) {
	request, err := json.Marshal(value.Request)
	if err != nil {
		return nil, err
	}
	target, err := json.Marshal(audit.Target)
	if err != nil {
		return nil, err
	}
	detail, err := jsonNullable(audit.Detail)
	if err != nil {
		return nil, err
	}
	var existing *ManagementOperation
	var auditRecorded bool
	s.auditSummaryMu.Lock()
	defer s.auditSummaryMu.Unlock()
	err = s.withWrite(ctx, func(tx *Tx) error {
		current, scanErr := scanManagementOperation(ctx, tx.conn, value.OperationID)
		if scanErr == nil {
			existing = current
			return nil
		}
		if !errors.Is(scanErr, sql.ErrNoRows) {
			return scanErr
		}
		now := value.CreatedAt
		if now == "" {
			now = time.Now().UTC().Format(time.RFC3339Nano)
		}
		if value.UpdatedAt == "" {
			value.UpdatedAt = now
		}
		if _, err := tx.exec(`INSERT INTO management_operations(operation_id, action, target_kind, target_id, actor, reason, phase, status, request_json, result_json, error_json, created_at, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, ?, ?)`, value.OperationID, value.Action, value.TargetKind, value.TargetID, value.Actor, value.Reason, value.Phase, value.Status, string(request), now, value.UpdatedAt); err != nil {
			return err
		}
		auditRecorded, err = recordManagementAuditTx(tx, audit, string(target), detail, now)
		return err
	})
	if err != nil {
		s.auditSummaryReady = false
	} else if auditRecorded && s.auditSummaryReady {
		addManagementAuditSummary(&s.auditSummary, audit, detail)
	}
	return existing, err
}

func (s *Store) GetManagementOperation(ctx context.Context, operationID string) (*ManagementOperation, error) {
	var value *ManagementOperation
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		result, err := scanManagementOperation(ctx, conn, operationID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err == nil {
			value = result
		}
		return err
	})
	return value, err
}

func (s *Store) ListManagementOperations(ctx context.Context, limit int) ([]ManagementOperation, error) {
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	values := make([]ManagementOperation, 0, limit)
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `SELECT operation_id, action, target_kind, target_id, actor, reason, phase, status, request_json, result_json, error_json, created_at, updated_at
FROM management_operations ORDER BY created_at DESC, operation_id DESC LIMIT ?`, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			value, err := scanManagementOperationRow(rows)
			if err != nil {
				return err
			}
			values = append(values, *value)
		}
		return rows.Err()
	})
	return values, err
}

// ListManagementOperationsPage applies all public-history filters in SQLite
// and reads at most limit+1 rows to determine whether another page exists.
func (s *Store) ListManagementOperationsPage(ctx context.Context, filter ManagementOperationFilter) ([]ManagementOperation, bool, error) {
	limit := filter.Limit
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	conditions := []string{}
	args := []any{}
	if filter.Status != "" {
		conditions = append(conditions, "status = ?")
		args = append(args, filter.Status)
	}
	if filter.Phase != "" {
		conditions = append(conditions, "phase = ?")
		args = append(args, filter.Phase)
	}
	if filter.Action != "" {
		conditions = append(conditions, "action = ?")
		args = append(args, filter.Action)
	}
	if filter.Actor != "" {
		conditions = append(conditions, "actor = ?")
		args = append(args, filter.Actor)
	}
	if filter.TargetID != "" {
		conditions = append(conditions, "target_id = ?")
		args = append(args, filter.TargetID)
	}
	if filter.Query != "" {
		conditions = append(conditions, "instr(lower(action || ' ' || status || ' ' || target_id || ' ' || actor || ' ' || reason), lower(?)) > 0")
		args = append(args, filter.Query)
	}
	if filter.AfterCreatedAt != "" || filter.AfterOperationID != "" {
		conditions = append(conditions, "(created_at < ? OR (created_at = ? AND operation_id < ?))")
		args = append(args, filter.AfterCreatedAt, filter.AfterCreatedAt, filter.AfterOperationID)
	}
	query := `SELECT operation_id, action, target_kind, target_id, actor, reason, phase, status, request_json, result_json, error_json, created_at, updated_at
FROM management_operations`
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += " ORDER BY created_at DESC, operation_id DESC LIMIT ?"
	args = append(args, limit+1)
	values := make([]ManagementOperation, 0, limit)
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			value, err := scanManagementOperationRow(rows)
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
	hasMore := len(values) > limit
	if hasMore {
		values = values[:limit]
	}
	return values, hasMore, nil
}

// ListAllManagementOperations is reserved for resident recovery. Public API
// reads stay bounded; startup recovery must inspect every durable operation.
func (s *Store) ListAllManagementOperations(ctx context.Context) ([]ManagementOperation, error) {
	values := []ManagementOperation{}
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `SELECT operation_id, action, target_kind, target_id, actor, reason, phase, status, request_json, result_json, error_json, created_at, updated_at
FROM management_operations ORDER BY created_at DESC, operation_id DESC`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			value, err := scanManagementOperationRow(rows)
			if err != nil {
				return err
			}
			values = append(values, *value)
		}
		return rows.Err()
	})
	return values, err
}

// PendingManagementOperations returns only management operations with an
// active native effect for the release drain convergence check. Queued work
// has not crossed the native-effect barrier and is deliberately left
// retryable; its transition into running is fenced by the durable drain flag.
// It is intentionally tolerant of a legacy database that has not activated
// the management schema yet.
func (s *Store) PendingManagementOperations(ctx context.Context) ([]ManagementOperation, error) {
	values := []ManagementOperation{}
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		var table string
		if err := conn.QueryRowContext(ctx, "SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'management_operations'").Scan(&table); errors.Is(err, sql.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		rows, err := conn.QueryContext(ctx, `SELECT operation_id, action, target_kind, target_id, actor, reason, phase, status, request_json, result_json, error_json, created_at, updated_at
FROM management_operations WHERE status IN ('running', 'reconciling') ORDER BY created_at, operation_id LIMIT 1001`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			value, err := scanManagementOperationRow(rows)
			if err != nil {
				return err
			}
			values = append(values, *value)
		}
		return rows.Err()
	})
	return values, err
}

func (s *Store) UpdateManagementOperation(ctx context.Context, operationID string, update func(*ManagementOperation) error) error {
	return s.withWrite(ctx, func(tx *Tx) error {
		value, err := scanManagementOperation(ctx, tx.conn, operationID)
		if err != nil {
			return err
		}
		if value.Status == "succeeded" || value.Status == "failed" || value.Status == "outcome_unknown" {
			return errors.New("management operation is already finalized")
		}
		if err := update(value); err != nil {
			return err
		}
		request, err := json.Marshal(value.Request)
		if err != nil {
			return err
		}
		result, err := jsonNullable(value.Result)
		if err != nil {
			return err
		}
		errorValue, err := jsonNullable(value.Error)
		if err != nil {
			return err
		}
		_, err = tx.exec("UPDATE management_operations SET phase = ?, status = ?, request_json = ?, result_json = ?, error_json = ?, updated_at = ? WHERE operation_id = ?", value.Phase, value.Status, string(request), result, errorValue, value.UpdatedAt, operationID)
		return err
	})
}

func (s *Store) FinishManagementOperation(ctx context.Context, operationID, phase, status string, result, failure map[string]any, audit ManagementAudit) (*ManagementOperation, error) {
	target, err := json.Marshal(audit.Target)
	if err != nil {
		return nil, err
	}
	detail, err := jsonNullable(audit.Detail)
	if err != nil {
		return nil, err
	}
	var auditRecorded bool
	s.auditSummaryMu.Lock()
	defer s.auditSummaryMu.Unlock()
	err = s.withWrite(ctx, func(tx *Tx) error {
		value, err := scanManagementOperation(ctx, tx.conn, operationID)
		if err != nil {
			return err
		}
		if value.Status == "succeeded" || value.Status == "failed" || value.Status == "outcome_unknown" {
			return errors.New("management operation is already finalized")
		}
		if value.Status != "running" {
			return errors.New("management operation is not owned for execution")
		}
		resultJSON, err := jsonNullable(result)
		if err != nil {
			return err
		}
		errorJSON, err := jsonNullable(failure)
		if err != nil {
			return err
		}
		now := audit.OccurredAt
		if now == "" {
			now = time.Now().UTC().Format(time.RFC3339Nano)
		}
		if _, err := tx.exec("UPDATE management_operations SET phase = ?, status = ?, result_json = ?, error_json = ?, updated_at = ? WHERE operation_id = ?", phase, status, resultJSON, errorJSON, now, operationID); err != nil {
			return err
		}
		auditRecorded, err = recordManagementAuditTx(tx, audit, string(target), detail, now)
		return err
	})
	if err != nil {
		s.auditSummaryReady = false
		return nil, err
	}
	if auditRecorded && s.auditSummaryReady {
		addManagementAuditSummary(&s.auditSummary, audit, detail)
	}
	return s.GetManagementOperation(ctx, operationID)
}

func scanManagementOperation(ctx context.Context, conn *sql.Conn, operationID string) (*ManagementOperation, error) {
	return scanManagementOperationRow(conn.QueryRowContext(ctx, `SELECT operation_id, action, target_kind, target_id, actor, reason, phase, status, request_json, result_json, error_json, created_at, updated_at FROM management_operations WHERE operation_id = ?`, operationID))
}

func scanManagementOperationRow(row scanner) (*ManagementOperation, error) {
	var value ManagementOperation
	var request, result, errorValue sql.NullString
	err := row.Scan(&value.OperationID, &value.Action, &value.TargetKind, &value.TargetID, &value.Actor, &value.Reason, &value.Phase, &value.Status, &request, &result, &errorValue, &value.CreatedAt, &value.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if err := decodeNullableJSON(request, &value.Request); err != nil {
		return nil, err
	}
	if err := decodeNullableJSON(result, &value.Result); err != nil {
		return nil, err
	}
	if err := decodeNullableJSON(errorValue, &value.Error); err != nil {
		return nil, err
	}
	return &value, nil
}

func (s *Store) RecordManagementAudit(ctx context.Context, value ManagementAudit) error {
	target, err := json.Marshal(value.Target)
	if err != nil {
		return err
	}
	detail, err := jsonNullable(value.Detail)
	if err != nil {
		return err
	}
	now := value.OccurredAt
	if now == "" {
		now = time.Now().UTC().Format(time.RFC3339Nano)
	}
	var auditRecorded bool
	s.auditSummaryMu.Lock()
	defer s.auditSummaryMu.Unlock()
	err = s.withWrite(ctx, func(tx *Tx) error {
		auditRecorded, err = recordManagementAuditTx(tx, value, string(target), detail, now)
		return err
	})
	if err != nil {
		s.auditSummaryReady = false
	} else if auditRecorded && s.auditSummaryReady {
		addManagementAuditSummary(&s.auditSummary, value, detail)
	}
	return err
}

func recordManagementAuditTx(tx *Tx, value ManagementAudit, target string, detail any, occurredAt string) (bool, error) {
	result, err := tx.execWithoutEpoch(`INSERT OR IGNORE INTO management_audit(event_id, operation_id, action, actor, reason, target_json, outcome, phase, detail_json, occurred_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, value.EventID, nullableStringArg(value.OperationID), value.Action, value.Actor, value.Reason, target, value.Outcome, value.Phase, detail, occurredAt)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return rows > 0, nil
}

func addManagementAuditSummary(summary *AuditSummary, value ManagementAudit, detail any) {
	raw, _ := detail.(string)
	var parsed any
	if raw != "" {
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&parsed); err != nil {
			parsed = nil
		}
	}
	addAuditSummary(summary, value.Action, value.Outcome, value.Phase, parsed, raw)
}

func (s *Store) ListManagementAudit(ctx context.Context, limit int) ([]ManagementAudit, error) {
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	values := make([]ManagementAudit, 0, limit)
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `SELECT event_id, operation_id, action, actor, reason, target_json, outcome, phase, detail_json, occurred_at
FROM management_audit ORDER BY occurred_at DESC, event_id DESC LIMIT ?`, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var value ManagementAudit
			var operationID sql.NullString
			var target, detail sql.NullString
			if err := rows.Scan(&value.EventID, &operationID, &value.Action, &value.Actor, &value.Reason, &target, &value.Outcome, &value.Phase, &detail, &value.OccurredAt); err != nil {
				return err
			}
			value.OperationID = nullableString(operationID)
			if !target.Valid {
				return errors.New("management audit target is null")
			}
			if err := json.Unmarshal([]byte(target.String), &value.Target); err != nil {
				return err
			}
			if detail.Valid && detail.String != "" {
				if err := json.Unmarshal([]byte(detail.String), &value.Detail); err != nil {
					return err
				}
			}
			values = append(values, value)
		}
		return rows.Err()
	})
	return values, err
}

// ListManagementAuditPage applies all public audit filters in SQLite and
// reads at most limit+1 rows to determine whether another page exists.
func (s *Store) ListManagementAuditPage(ctx context.Context, filter ManagementAuditFilter) ([]ManagementAudit, bool, error) {
	limit := filter.Limit
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	conditions := []string{}
	args := []any{}
	if filter.From != "" {
		conditions = append(conditions, "occurred_at >= ?")
		args = append(args, filter.From)
	}
	if filter.To != "" {
		conditions = append(conditions, "occurred_at < ?")
		args = append(args, filter.To)
	}
	if filter.Actor != "" {
		conditions = append(conditions, "actor = ?")
		args = append(args, filter.Actor)
	}
	if filter.Action != "" {
		conditions = append(conditions, "action = ?")
		args = append(args, filter.Action)
	}
	if filter.OperationID != "" {
		conditions = append(conditions, "operation_id = ?")
		args = append(args, filter.OperationID)
	}
	if filter.TargetID != "" {
		conditions = append(conditions, "json_extract(target_json, '$.id') = ?")
		args = append(args, filter.TargetID)
	}
	if filter.AfterOccurredAt != "" || filter.AfterEventID != "" {
		conditions = append(conditions, "(occurred_at < ? OR (occurred_at = ? AND event_id < ?))")
		args = append(args, filter.AfterOccurredAt, filter.AfterOccurredAt, filter.AfterEventID)
	}
	query := `SELECT event_id, operation_id, action, actor, reason, target_json, outcome, phase, detail_json, occurred_at
FROM management_audit`
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += " ORDER BY occurred_at DESC, event_id DESC LIMIT ?"
	args = append(args, limit+1)
	values := make([]ManagementAudit, 0, limit)
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			value, err := scanManagementAuditRow(rows)
			if err != nil {
				return err
			}
			values = append(values, value)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, false, err
	}
	hasMore := len(values) > limit
	if hasMore {
		values = values[:limit]
	}
	return values, hasMore, nil
}

func scanManagementAuditRow(row scanner) (ManagementAudit, error) {
	var value ManagementAudit
	var operationID sql.NullString
	var target, detail sql.NullString
	if err := row.Scan(&value.EventID, &operationID, &value.Action, &value.Actor, &value.Reason, &target, &value.Outcome, &value.Phase, &detail, &value.OccurredAt); err != nil {
		return ManagementAudit{}, err
	}
	value.OperationID = nullableString(operationID)
	if !target.Valid {
		return ManagementAudit{}, errors.New("management audit target is null")
	}
	if err := json.Unmarshal([]byte(target.String), &value.Target); err != nil {
		return ManagementAudit{}, err
	}
	if detail.Valid && detail.String != "" {
		if err := json.Unmarshal([]byte(detail.String), &value.Detail); err != nil {
			return ManagementAudit{}, err
		}
	}
	return value, nil
}

// ListAllManagementAudit is used by the API boundary before applying its
// filters and bounded cursor page. It prevents a recent-record LIMIT from
// hiding older records that match an actor, target, or date filter.
func (s *Store) ListAllManagementAudit(ctx context.Context) ([]ManagementAudit, error) {
	values := make([]ManagementAudit, 0)
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `SELECT event_id, operation_id, action, actor, reason, target_json, outcome, phase, detail_json, occurred_at
FROM management_audit ORDER BY occurred_at DESC, event_id DESC`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var value ManagementAudit
			var operationID sql.NullString
			var target, detail sql.NullString
			if err := rows.Scan(&value.EventID, &operationID, &value.Action, &value.Actor, &value.Reason, &target, &value.Outcome, &value.Phase, &detail, &value.OccurredAt); err != nil {
				return err
			}
			value.OperationID = nullableString(operationID)
			if !target.Valid {
				return errors.New("management audit target is null")
			}
			if err := json.Unmarshal([]byte(target.String), &value.Target); err != nil {
				return err
			}
			if detail.Valid && detail.String != "" {
				if err := json.Unmarshal([]byte(detail.String), &value.Detail); err != nil {
					return err
				}
			}
			values = append(values, value)
		}
		return rows.Err()
	})
	return values, err
}

func jsonNullable(value map[string]any) (any, error) {
	if value == nil {
		return nil, nil
	}
	raw, err := json.Marshal(value)
	return string(raw), err
}

func decodeNullableJSON(value sql.NullString, target *map[string]any) error {
	if !value.Valid || value.String == "" {
		return nil
	}
	decoder := json.NewDecoder(strings.NewReader(value.String))
	decoder.UseNumber()
	return decoder.Decode(target)
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
