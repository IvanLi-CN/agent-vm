package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/publicmetrics"
)

// publicPressureSchema is an additive observation ring. It is not part of the
// canonical core schema so older authorities can open before this table is
// created by EnsurePublicPressureSchema.
const publicPressureSchema = `CREATE TABLE IF NOT EXISTS public_pressure_hours (
  hour TEXT PRIMARY KEY,
  level TEXT NOT NULL,
  updated_at TEXT NOT NULL
);`

// EnsurePublicPressureSchema creates the additive public pressure ring.
// Schema repair is not a business mutation and must not rotate the observation
// epoch.
func (s *Store) EnsurePublicPressureSchema(ctx context.Context) error {
	if s.remote != nil {
		return s.remote.ensurePublicPressureSchema(ctx)
	}
	return s.withWrite(ctx, func(tx *Tx) error {
		if _, err := tx.conn.ExecContext(ctx, publicPressureSchema); err != nil {
			return err
		}
		tx.changed = false
		tx.authChanged = false
		return nil
	})
}

// RecordPublicPressureHour keeps the highest level observed in one clock hour
// and prunes buckets older than the rolling 24 hour window. Unknown samples are
// not persisted because a missing bucket already means unknown.
func (s *Store) RecordPublicPressureHour(ctx context.Context, hour string, level publicmetrics.Level, updatedAt string) error {
	if !publicmetrics.ValidHour(hour) {
		return fmt.Errorf("invalid public pressure hour")
	}
	if !level.Valid() {
		return fmt.Errorf("invalid public pressure level")
	}
	if level == publicmetrics.LevelUnknown {
		return nil
	}
	existing, err := s.PublicPressureHours(ctx, hour)
	if err != nil {
		return err
	}
	if current, ok := existing[hour]; ok && current.Rank() >= level.Rank() {
		return nil
	}
	parsedHour, err := time.Parse(time.RFC3339, hour)
	if err != nil {
		return fmt.Errorf("invalid public pressure hour")
	}
	cutoff := publicmetrics.Hour(parsedHour.Add(-time.Duration(publicmetrics.BucketCount-1) * time.Hour))
	return s.withWrite(ctx, func(tx *Tx) error {
		var current string
		err := tx.conn.QueryRowContext(ctx, "SELECT level FROM public_pressure_hours WHERE hour = ?", hour).Scan(&current)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			if parsed, ok := publicmetrics.ParseLevel(current); ok && parsed.Rank() >= level.Rank() {
				return nil
			}
		}
		if _, err := tx.execBookkeeping(`INSERT INTO public_pressure_hours(hour, level, updated_at) VALUES(?, ?, ?)
ON CONFLICT(hour) DO UPDATE SET level = excluded.level, updated_at = excluded.updated_at`, hour, string(level), updatedAt); err != nil {
			return err
		}
		_, err = tx.execBookkeeping("DELETE FROM public_pressure_hours WHERE hour < ?", cutoff)
		return err
	})
}

// PublicPressureHours returns the stored levels at or after one clock hour.
// Callers bound the requested window; the ring itself is capped at 24 rows.
func (s *Store) PublicPressureHours(ctx context.Context, sinceHour string) (map[string]publicmetrics.Level, error) {
	if !publicmetrics.ValidHour(sinceHour) {
		return nil, fmt.Errorf("invalid public pressure hour")
	}
	values := map[string]publicmetrics.Level{}
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, "SELECT hour, level FROM public_pressure_hours WHERE hour >= ? ORDER BY hour", sinceHour)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var hour, rawLevel string
			if err := rows.Scan(&hour, &rawLevel); err != nil {
				return err
			}
			level, ok := publicmetrics.ParseLevel(rawLevel)
			if !ok || !publicmetrics.ValidHour(hour) {
				continue
			}
			values[hour] = level
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return values, nil
}
