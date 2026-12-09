package state

import (
	"context"
	"path/filepath"
	"testing"
)

func TestListTasksPageSortsUpdatedAtAndLeaseWithStableCursor(t *testing.T) {
	store, err := OpenForTest(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	tasks := []Task{
		{TaskID: "a", SessionID: "session-a", Generation: 1, State: "active", InstanceName: "agent-vm-a", ImageFingerprint: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", ResourcesJSON: `{"cpu":2,"memory_mib":8192,"disk_gib":20}`, ResourceReservationJSON: `{}`, CreatedAt: "2026-12-09T00:00:00+00:00", UpdatedAt: "2026-12-09T01:00:00+00:00"},
		{TaskID: "b", SessionID: "session-b", Generation: 1, State: "active", InstanceName: "agent-vm-b", ImageFingerprint: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", ResourcesJSON: `{"cpu":2,"memory_mib":4096,"disk_gib":20}`, ResourceReservationJSON: `{}`, CreatedAt: "2026-12-09T00:00:00+00:00", UpdatedAt: "2026-12-09T03:00:00+00:00", LeaseExpiresAt: new("2026-12-10T01:00:00+00:00")},
		{TaskID: "c", SessionID: "session-c", Generation: 1, State: "active", InstanceName: "agent-vm-c", ImageFingerprint: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", ResourcesJSON: `{"cpu":2,"memory_mib":16384,"disk_gib":20}`, ResourceReservationJSON: `{}`, CreatedAt: "2026-12-09T00:00:00+00:00", UpdatedAt: "2026-12-09T02:00:00+00:00", LeaseExpiresAt: new("2026-12-11T01:00:00+00:00")},
		{TaskID: "d", SessionID: "session-d", Generation: 1, State: "active", InstanceName: "agent-vm-d", ImageFingerprint: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", ResourcesJSON: `{"cpu":2,"memory_mib":2048,"disk_gib":20}`, ResourceReservationJSON: `{}`, CreatedAt: "2026-12-09T00:00:00+00:00", UpdatedAt: "2026-12-09T04:00:00+00:00"},
	}
	for _, task := range tasks {
		if err := store.InsertTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}

	page, more, err := store.ListTasksPage(ctx, TaskPageFilter{Sort: "updated_at", Order: "desc", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if got := taskIDs(page); got != "d,b" || !more {
		t.Fatalf("updated_at desc first page = %s more=%v", got, more)
	}
	page, more, err = store.ListTasksPage(ctx, TaskPageFilter{Sort: "updated_at", Order: "desc", AfterSortValue: "2026-12-09T03:00:00+00:00", AfterTaskID: "b", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if got := taskIDs(page); got != "c,a" || more {
		t.Fatalf("updated_at desc second page = %s more=%v", got, more)
	}

	page, more, err = store.ListTasksPage(ctx, TaskPageFilter{Sort: "lease_expires_at", Order: "asc", Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	if got := taskIDs(page); got != "b,c,a" || !more {
		t.Fatalf("lease asc first page = %s more=%v", got, more)
	}
	page, more, err = store.ListTasksPage(ctx, TaskPageFilter{Sort: "lease_expires_at", Order: "asc", AfterNullRank: 1, AfterTaskID: "a", Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	if got := taskIDs(page); got != "d" || more {
		t.Fatalf("lease asc null page = %s more=%v", got, more)
	}

	page, more, err = store.ListTasksPage(ctx, TaskPageFilter{Sort: "lease_expires_at", Order: "desc", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if got := taskIDs(page); got != "c,b" || !more {
		t.Fatalf("lease desc first page = %s more=%v", got, more)
	}
	page, more, err = store.ListTasksPage(ctx, TaskPageFilter{Sort: "lease_expires_at", Order: "desc", AfterSortValue: "2026-12-10T01:00:00+00:00", AfterTaskID: "b", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if got := taskIDs(page); got != "d,a" || more {
		t.Fatalf("lease desc null page = %s more=%v", got, more)
	}

	page, more, err = store.ListTasksPage(ctx, TaskPageFilter{Sort: "memory", Order: "desc", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if got := taskIDs(page); got != "c,a" || !more {
		t.Fatalf("memory desc first page = %s more=%v", got, more)
	}
	page, more, err = store.ListTasksPage(ctx, TaskPageFilter{Sort: "memory", Order: "desc", AfterSortValue: "8192", AfterTaskID: "a", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if got := taskIDs(page); got != "b,d" || more {
		t.Fatalf("memory desc second page = %s more=%v", got, more)
	}
}

func taskIDs(tasks []Task) string {
	result := ""
	for index, task := range tasks {
		if index > 0 {
			result += ","
		}
		result += task.TaskID
	}
	return result
}

func TestTaskSortExpressionWhitelist(t *testing.T) {
	for _, key := range []string{"task_id", "session_id", "state", "updated_at", "lease_expires_at", "cpu", "memory", "disk"} {
		if _, _, ok := taskSortExpression(key); !ok {
			t.Fatalf("sort key %s is not allowed", key)
		}
	}
	if _, _, ok := taskSortExpression("resources_json"); ok {
		t.Fatal("unexpected sort key was allowed")
	}
	if _, _, err := taskPageCursorCondition("task_id", taskSortString, "asc", "", 0, "task"); err == nil {
		t.Fatal("empty cursor value was accepted")
	}
}
