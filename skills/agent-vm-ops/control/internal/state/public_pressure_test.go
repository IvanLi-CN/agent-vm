package state

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/publicmetrics"
)

func TestPublicPressureRingKeepsHighestLevelAndPrunes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite3")
	store, err := OpenForTest(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	base := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	record := func(offset time.Duration, level publicmetrics.Level) {
		t.Helper()
		hour := publicmetrics.Hour(base.Add(offset))
		if err := store.RecordPublicPressureHour(ctx, hour, level, base.Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	record(-23*time.Hour, publicmetrics.LevelLow)
	record(-22*time.Hour, publicmetrics.LevelElevated)
	record(-22*time.Hour, publicmetrics.LevelLow)
	record(-22*time.Hour, publicmetrics.LevelHigh)
	record(0, publicmetrics.LevelUnknown)
	record(-30*time.Hour, publicmetrics.LevelHigh)

	history, err := store.PublicPressureHours(ctx, publicmetrics.Hour(base.Add(-23*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 {
		t.Fatalf("ring size=%d history=%v", len(history), history)
	}
	if history[publicmetrics.Hour(base.Add(-22*time.Hour))] != publicmetrics.LevelHigh {
		t.Fatalf("ring did not keep the highest level: %v", history)
	}
	if _, ok := history[publicmetrics.Hour(base.Add(-30*time.Hour))]; ok {
		t.Fatalf("ring retained an hour outside the window: %v", history)
	}
	if _, ok := history[publicmetrics.Hour(base)]; ok {
		t.Fatalf("unknown sample was persisted: %v", history)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenForTest(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	history, err = reopened.PublicPressureHours(ctx, publicmetrics.Hour(base.Add(-23*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if history[publicmetrics.Hour(base.Add(-22*time.Hour))] != publicmetrics.LevelHigh {
		t.Fatalf("ring did not survive reopen: %v", history)
	}
}

func TestPublicPressureRingRejectsInvalidKeys(t *testing.T) {
	store, err := OpenForTest(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := store.RecordPublicPressureHour(ctx, "2026-12-10T10:30:00Z", publicmetrics.LevelLow, ""); err == nil {
		t.Fatal("accepted a non-hour key")
	}
	if err := store.RecordPublicPressureHour(ctx, "2026-12-10T10:00:00Z", "critical", ""); err == nil {
		t.Fatal("accepted an unknown level")
	}
}
