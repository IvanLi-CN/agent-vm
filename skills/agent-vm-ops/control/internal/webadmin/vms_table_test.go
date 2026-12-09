package webadmin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/state"
)

type fakeVMUsageObserver struct {
	mu     sync.Mutex
	calls  map[string]int
	values map[string]map[string]any
	errs   map[string]error
}

func (observer *fakeVMUsageObserver) ObserveVM(_ context.Context, taskID string) (map[string]any, error) {
	observer.mu.Lock()
	defer observer.mu.Unlock()
	observer.calls[taskID]++
	if err := observer.errs[taskID]; err != nil {
		return nil, err
	}
	if value := observer.values[taskID]; value != nil {
		return value, nil
	}
	return nil, errors.New("unexpected observation")
}

func (observer *fakeVMUsageObserver) callCount(taskID string) int {
	observer.mu.Lock()
	defer observer.mu.Unlock()
	return observer.calls[taskID]
}

func seedVMTableTask(t *testing.T, store *state.Store, taskID, stateValue string, cpu, memory, disk int64, updatedAt string, lease *string) {
	t.Helper()
	task := state.Task{
		TaskID:                  taskID,
		SessionID:               "session-" + taskID,
		Generation:              1,
		State:                   stateValue,
		InstanceName:            "agent-vm-" + taskID,
		ImageFingerprint:        strings.Repeat("a", 64),
		ResourcesJSON:           fmt.Sprintf(`{"cpu":%d,"memory_mib":%d,"disk_gib":%d}`, cpu, memory, disk),
		ResourceReservationJSON: "{}",
		CreatedAt:               "2026-12-09T00:00:00+00:00",
		UpdatedAt:               updatedAt,
		LeaseExpiresAt:          lease,
	}
	if err := store.InsertTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
}

func seedVMTableTaskWithResources(t *testing.T, store *state.Store, taskID, resources string) {
	t.Helper()
	task := state.Task{
		TaskID:                  taskID,
		SessionID:               "session-" + taskID,
		Generation:              1,
		State:                   "active",
		InstanceName:            "agent-vm-" + taskID,
		ImageFingerprint:        strings.Repeat("a", 64),
		ResourcesJSON:           resources,
		ResourceReservationJSON: "{}",
		CreatedAt:               "2026-12-09T00:00:00+00:00",
		UpdatedAt:               "2026-12-09T01:00:00+00:00",
	}
	if err := store.InsertTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
}

func availableVMUsage(taskID string, observedAt time.Time) map[string]any {
	observed := observedAt.Format(time.RFC3339Nano)
	return map[string]any{
		"task_id": taskID, "generation": "1",
		"observation_state": "available", "observed_at": observed, "stale_after_seconds": 30,
		"native_state": "running", "guest_available": true, "safe_code": nil,
		"metrics": map[string]any{
			"cpu_usage_percent": map[string]any{"state": "available", "value": 37.5, "observed_at": observed},
			"memory_used_bytes": map[string]any{"state": "available", "value_bytes": "1073741824", "observed_at": observed},
			"disk_used_bytes":   map[string]any{"state": "available", "value_bytes": "2147483648", "observed_at": observed},
		},
	}
}

type vmPagePayload struct {
	Items []struct {
		TaskID string         `json:"task_id"`
		Usage  map[string]any `json:"usage"`
	} `json:"items"`
	Page struct {
		NextCursor *string `json:"next_cursor"`
	} `json:"page"`
	UsagePartial     bool `json:"usage_partial"`
	UsageUnavailable bool `json:"usage_unavailable"`
}

func requestVMPage(t *testing.T, authority *Authority, target string) (int, vmPagePayload) {
	t.Helper()
	recorder := httptest.NewRecorder()
	authority.listVMs(recorder, httptest.NewRequest(http.MethodGet, target, nil))
	var payload vmPagePayload
	if recorder.Code == http.StatusOK {
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode response: %v body=%s", err, recorder.Body.String())
		}
	}
	return recorder.Code, payload
}

func TestListVMsSortsAndIncludesBoundedUsage(t *testing.T) {
	authority, store, _ := testAuthority(t)
	now := time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC)
	authority.Clock = func() time.Time { return now }
	lease := "2026-12-10T02:00:00+00:00"
	seedVMTableTask(t, store, "task-a", "active", 4, 8192, 40, "2026-12-09T01:00:00+00:00", nil)
	seedVMTableTask(t, store, "task-b", "active", 2, 4096, 20, "2026-12-09T02:00:00+00:00", &lease)
	seedVMTableTask(t, store, "task-c", "cached", 1, 2048, 10, "2026-12-09T03:00:00+00:00", nil)
	seedVMTableTask(t, store, "task-d", "active", 8, 16384, 60, "2026-12-09T04:00:00+00:00", nil)

	observer := &fakeVMUsageObserver{
		calls:  map[string]int{},
		values: map[string]map[string]any{"task-a": availableVMUsage("task-a", now), "task-b": availableVMUsage("task-b", now)},
		errs:   map[string]error{"task-d": errors.New("native read failed")},
	}
	authority.usageObserver = observer

	status, first := requestVMPage(t, authority, "/internal/v1/management/vms?include=usage&sort=memory&order=desc&limit=2")
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if len(first.Items) != 2 || first.Items[0].TaskID != "task-d" || first.Items[1].TaskID != "task-a" {
		t.Fatalf("unexpected first page: %#v", first.Items)
	}
	if first.Items[0].Usage["state"] != "unverified" || first.Items[0].Usage["safe_code"] != "observation_failed" {
		t.Fatalf("failed usage was not honest: %#v", first.Items[0].Usage)
	}
	if first.Items[1].Usage["state"] != "available" {
		t.Fatalf("available usage = %#v", first.Items[1].Usage)
	}
	if !first.UsagePartial || first.UsageUnavailable {
		t.Fatalf("usage flags = partial %v unavailable %v", first.UsagePartial, first.UsageUnavailable)
	}
	if first.Page.NextCursor == nil || *first.Page.NextCursor == "" {
		t.Fatal("missing next cursor")
	}
	if observer.callCount("task-c") != 0 {
		t.Fatal("cached task was observed")
	}

	status, second := requestVMPage(t, authority, "/internal/v1/management/vms?include=usage&sort=memory&order=desc&limit=2&cursor="+*first.Page.NextCursor)
	if status != http.StatusOK {
		t.Fatalf("second status = %d", status)
	}
	if len(second.Items) != 2 || second.Items[0].TaskID != "task-b" || second.Items[1].TaskID != "task-c" {
		t.Fatalf("unexpected second page: %#v", second.Items)
	}
	if second.Items[0].Usage["state"] != "available" {
		t.Fatalf("second page available usage = %#v", second.Items[0].Usage)
	}
	if second.Items[1].Usage["state"] != "unavailable" || second.Items[1].Usage["safe_code"] != "not_active" {
		t.Fatalf("cached usage = %#v", second.Items[1].Usage)
	}
	if second.UsagePartial {
		t.Fatal("cached task should not make the page partial")
	}
	if observer.callCount("task-c") != 0 {
		t.Fatal("cached task was observed on the second page")
	}

	before := observer.callCount("task-a")
	status, _ = requestVMPage(t, authority, "/internal/v1/management/vms?include=usage&sort=memory&order=desc&limit=2")
	if status != http.StatusOK || observer.callCount("task-a") != before {
		t.Fatalf("usage cache was not used: status=%d calls=%d before=%d", status, observer.callCount("task-a"), before)
	}
	now = now.Add(6 * time.Second)
	status, _ = requestVMPage(t, authority, "/internal/v1/management/vms?include=usage&sort=memory&order=desc&limit=2")
	if status != http.StatusOK || observer.callCount("task-a") != before+1 {
		t.Fatalf("usage cache did not expire: status=%d calls=%d", status, observer.callCount("task-a"))
	}

	status, plain := requestVMPage(t, authority, "/internal/v1/management/vms?sort=memory&order=desc&limit=2")
	if status != http.StatusOK || plain.Items[0].Usage != nil {
		t.Fatalf("usage was included without include=usage: %#v", plain.Items)
	}
}

func TestListVMsRejectsInvalidSortCursor(t *testing.T) {
	authority, store, _ := testAuthority(t)
	seedVMTableTask(t, store, "task-a", "active", 2, 4096, 20, "2026-12-09T01:00:00+00:00", nil)
	for _, target := range []string{
		"/internal/v1/management/vms?sort=unknown",
		"/internal/v1/management/vms?order=sideways",
		"/internal/v1/management/vms?include=unknown",
		"/internal/v1/management/vms?cursor=not-base64",
	} {
		if status, _ := requestVMPage(t, authority, target); status != http.StatusBadRequest {
			t.Fatalf("%s status = %d", target, status)
		}
	}
}

func TestListVMsRejectsCursorWithoutValue(t *testing.T) {
	authority, store, _ := testAuthority(t)
	seedVMTableTask(t, store, "task-a", "active", 2, 4096, 20, "2026-12-09T01:00:00+00:00", nil)
	raw, err := json.Marshal(vmCursor{Sort: "cpu", Order: "asc", TaskID: "task-a"})
	if err != nil {
		t.Fatal(err)
	}
	cursor := base64.RawURLEncoding.EncodeToString(raw)
	if status, _ := requestVMPage(t, authority, "/internal/v1/management/vms?sort=cpu&order=asc&cursor="+cursor); status != http.StatusBadRequest {
		t.Fatalf("status = %d", status)
	}
}

func TestListVMsRejectsMistypedCursorValues(t *testing.T) {
	authority, store, _ := testAuthority(t)
	seedVMTableTask(t, store, "task-a", "active", 2, 4096, 20, "2026-12-09T01:00:00+00:00", nil)
	for _, cursor := range []vmCursor{
		{Sort: "cpu", Order: "asc", Value: "two", TaskID: "task-a"},
		{Sort: "updated_at", Order: "asc", Value: "not-a-time", TaskID: "task-a"},
	} {
		raw, err := json.Marshal(cursor)
		if err != nil {
			t.Fatal(err)
		}
		encoded := base64.RawURLEncoding.EncodeToString(raw)
		if status, _ := requestVMPage(t, authority, "/internal/v1/management/vms?sort="+cursor.Sort+"&order=asc&cursor="+encoded); status != http.StatusBadRequest {
			t.Fatalf("%s cursor status = %d", cursor.Sort, status)
		}
	}
}

func TestListVMsPaginatesNonCanonicalLeaseCursor(t *testing.T) {
	authority, store, _ := testAuthority(t)
	first := "2026-12-10 01:00:00 +00:00"
	second := "2026-12-11T01:00:00+00:00"
	seedVMTableTask(t, store, "task-a", "active", 2, 4096, 20, "2026-12-09T01:00:00+00:00", &first)
	seedVMTableTask(t, store, "task-b", "active", 2, 4096, 20, "2026-12-09T02:00:00+00:00", &second)
	status, page := requestVMPage(t, authority, "/internal/v1/management/vms?sort=lease_expires_at&order=asc&limit=1")
	if status != http.StatusOK || len(page.Items) != 1 || page.Items[0].TaskID != "task-a" || page.Page.NextCursor == nil {
		t.Fatalf("first page status=%d payload=%#v", status, page)
	}
	status, page = requestVMPage(t, authority, "/internal/v1/management/vms?sort=lease_expires_at&order=asc&limit=1&cursor="+*page.Page.NextCursor)
	if status != http.StatusOK || len(page.Items) != 1 || page.Items[0].TaskID != "task-b" {
		t.Fatalf("second page status=%d payload=%#v", status, page)
	}
}

func TestListVMsSortsMissingResourceKeys(t *testing.T) {
	authority, store, _ := testAuthority(t)
	seedVMTableTaskWithResources(t, store, "task-a", `{"cpu":2,"memory_mib":4096,"disk_gib":20}`)
	seedVMTableTaskWithResources(t, store, "task-b", `{}`)
	seedVMTableTaskWithResources(t, store, "task-c", `{"cpu":1,"memory_mib":8192,"disk_gib":10}`)
	seedVMTableTaskWithResources(t, store, "task-d", `{}`)

	status, first := requestVMPage(t, authority, "/internal/v1/management/vms?sort=memory&order=desc&limit=3")
	if status != http.StatusOK {
		t.Fatalf("first status = %d", status)
	}
	if len(first.Items) != 3 || first.Items[0].TaskID != "task-c" || first.Items[1].TaskID != "task-a" || first.Items[2].TaskID != "task-d" {
		t.Fatalf("unexpected first page: %#v", first.Items)
	}
	if first.Page.NextCursor == nil || *first.Page.NextCursor == "" {
		t.Fatal("missing next cursor")
	}
	status, second := requestVMPage(t, authority, "/internal/v1/management/vms?sort=memory&order=desc&limit=3&cursor="+*first.Page.NextCursor)
	if status != http.StatusOK {
		t.Fatalf("second status = %d", status)
	}
	if len(second.Items) != 1 || second.Items[0].TaskID != "task-b" || second.Page.NextCursor != nil {
		t.Fatalf("unexpected second page: %#v cursor=%v", second.Items, second.Page.NextCursor)
	}

	status, first = requestVMPage(t, authority, "/internal/v1/management/vms?sort=memory&order=desc&limit=2")
	if status != http.StatusOK {
		t.Fatalf("first status = %d", status)
	}
	status, second = requestVMPage(t, authority, "/internal/v1/management/vms?sort=memory&order=desc&limit=2&cursor="+*first.Page.NextCursor)
	if status != http.StatusOK {
		t.Fatalf("second status = %d", status)
	}
	if len(second.Items) != 2 || second.Items[0].TaskID != "task-d" || second.Items[1].TaskID != "task-b" {
		t.Fatalf("unexpected null page: %#v", second.Items)
	}
}

type cancelingVMUsageObserver struct {
	cancel context.CancelFunc
	calls  int
}

func (observer *cancelingVMUsageObserver) ObserveVM(context.Context, string) (map[string]any, error) {
	observer.calls++
	observer.cancel()
	return nil, context.Canceled
}

func TestListVMsDoesNotCacheCanceledUsage(t *testing.T) {
	authority, store, _ := testAuthority(t)
	seedVMTableTask(t, store, "task-a", "active", 2, 4096, 20, "2026-12-09T01:00:00+00:00", nil)
	tasks, _, err := store.ListTasksPage(context.Background(), state.TaskPageFilter{Limit: 25})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	firstObserver := &cancelingVMUsageObserver{cancel: cancel}
	authority.usageObserver = firstObserver
	summaries, partial, unavailable := authority.vmUsageSummaries(ctx, tasks)
	if !partial || !unavailable {
		t.Fatalf("partial=%v unavailable=%v", partial, unavailable)
	}
	if summaries["task-a"]["state"] != "unverified" || summaries["task-a"]["safe_code"] != "observation_canceled" {
		t.Fatalf("canceled usage = %#v", summaries["task-a"])
	}
	if firstObserver.calls != 1 {
		t.Fatalf("first observer calls = %d", firstObserver.calls)
	}

	secondObserver := &fakeVMUsageObserver{calls: map[string]int{}, values: map[string]map[string]any{"task-a": availableVMUsage("task-a", time.Now())}}
	authority.usageObserver = secondObserver
	summaries, _, _ = authority.vmUsageSummaries(context.Background(), tasks)
	if secondObserver.callCount("task-a") != 1 || summaries["task-a"]["state"] != "available" {
		t.Fatalf("canceled usage was cached: calls=%d usage=%#v", secondObserver.callCount("task-a"), summaries["task-a"])
	}
}

func TestListVMsUsageUnavailableWithoutObserver(t *testing.T) {
	authority, store, _ := testAuthority(t)
	seedVMTableTask(t, store, "task-a", "active", 2, 4096, 20, "2026-12-09T01:00:00+00:00", nil)
	status, payload := requestVMPage(t, authority, "/internal/v1/management/vms?include=usage")
	if status != http.StatusOK || !payload.UsageUnavailable {
		t.Fatalf("status=%d payload=%#v", status, payload)
	}
	if payload.Items[0].Usage["state"] != "unavailable" || payload.Items[0].Usage["safe_code"] != "native_unavailable" {
		t.Fatalf("unavailable usage = %#v", payload.Items[0].Usage)
	}
}

func TestListVMsUsageAllFailIsUnavailable(t *testing.T) {
	authority, store, _ := testAuthority(t)
	seedVMTableTask(t, store, "task-a", "active", 2, 4096, 20, "2026-12-09T01:00:00+00:00", nil)
	authority.usageObserver = &fakeVMUsageObserver{calls: map[string]int{}, errs: map[string]error{"task-a": errors.New("native read failed")}}
	status, payload := requestVMPage(t, authority, "/internal/v1/management/vms?include=usage")
	if status != http.StatusOK || !payload.UsagePartial || !payload.UsageUnavailable {
		t.Fatalf("status=%d partial=%v unavailable=%v", status, payload.UsagePartial, payload.UsageUnavailable)
	}
	if payload.Items[0].Usage["state"] != "unverified" || payload.Items[0].Usage["safe_code"] != "observation_failed" {
		t.Fatalf("failed usage = %#v", payload.Items[0].Usage)
	}
}

func TestListVMsUsageStaleIsPartial(t *testing.T) {
	authority, store, _ := testAuthority(t)
	now := time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC)
	authority.Clock = func() time.Time { return now }
	seedVMTableTask(t, store, "task-a", "active", 2, 4096, 20, "2026-12-09T01:00:00+00:00", nil)
	authority.usageObserver = &fakeVMUsageObserver{calls: map[string]int{}, values: map[string]map[string]any{"task-a": availableVMUsage("task-a", now.Add(-31*time.Second))}}
	status, payload := requestVMPage(t, authority, "/internal/v1/management/vms?include=usage")
	if status != http.StatusOK || !payload.UsagePartial || payload.UsageUnavailable {
		t.Fatalf("status=%d partial=%v unavailable=%v", status, payload.UsagePartial, payload.UsageUnavailable)
	}
	if payload.Items[0].Usage["state"] != "available" {
		t.Fatalf("stale usage state = %#v", payload.Items[0].Usage)
	}
}

func TestListVMsUsageNullMetricIsPartial(t *testing.T) {
	authority, store, _ := testAuthority(t)
	now := time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC)
	authority.Clock = func() time.Time { return now }
	seedVMTableTask(t, store, "task-a", "active", 2, 4096, 20, "2026-12-09T01:00:00+00:00", nil)
	value := availableVMUsage("task-a", now)
	metrics := value["metrics"].(map[string]any)
	metrics["cpu_usage_percent"].(map[string]any)["value"] = nil
	authority.usageObserver = &fakeVMUsageObserver{calls: map[string]int{}, values: map[string]map[string]any{"task-a": value}}
	status, payload := requestVMPage(t, authority, "/internal/v1/management/vms?include=usage")
	if status != http.StatusOK || !payload.UsagePartial || payload.UsageUnavailable {
		t.Fatalf("status=%d partial=%v unavailable=%v", status, payload.UsagePartial, payload.UsageUnavailable)
	}
	if payload.Items[0].Usage["state"] != "available" {
		t.Fatalf("null-metric usage state = %#v", payload.Items[0].Usage)
	}
}

type blockingVMUsageObserver struct {
	started chan<- string
	release <-chan struct{}
	mu      sync.Mutex
	active  int
	maximum int
}

func (observer *blockingVMUsageObserver) ObserveVM(ctx context.Context, taskID string) (map[string]any, error) {
	observer.mu.Lock()
	observer.active++
	if observer.active > observer.maximum {
		observer.maximum = observer.active
	}
	observer.mu.Unlock()
	defer func() {
		observer.mu.Lock()
		observer.active--
		observer.mu.Unlock()
	}()
	select {
	case observer.started <- taskID:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case <-observer.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return availableVMUsage(taskID, time.Now()), nil
}

func TestListVMsUsageFanOutIsBounded(t *testing.T) {
	authority, store, _ := testAuthority(t)
	for index := range 10 {
		seedVMTableTask(t, store, fmt.Sprintf("task-%02d", index), "active", 2, 4096, 20, "2026-12-09T01:00:00+00:00", nil)
	}
	started := make(chan string, 10)
	release := make(chan struct{})
	observer := &blockingVMUsageObserver{started: started, release: release}
	authority.usageObserver = observer
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/internal/v1/management/vms?include=usage&sort=task_id&order=asc&limit=25", nil)
	done := make(chan struct{})
	go func() {
		authority.listVMs(recorder, request)
		close(done)
	}()
	for range 8 {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("bounded usage fan-out did not start eight observations")
		}
	}
	select {
	case taskID := <-started:
		t.Fatalf("bounded usage fan-out started a ninth observation: %s", taskID)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-done
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	var payload vmPagePayload
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v body=%s", err, recorder.Body.String())
	}
	observer.mu.Lock()
	maximum := observer.maximum
	observer.mu.Unlock()
	if maximum != 8 {
		t.Fatalf("maximum concurrent observations = %d, want 8", maximum)
	}
	if len(payload.Items) != 10 || payload.UsagePartial || payload.UsageUnavailable {
		t.Fatalf("items=%d partial=%v unavailable=%v", len(payload.Items), payload.UsagePartial, payload.UsageUnavailable)
	}
}

type timeoutVMUsageObserver struct{}

func (timeoutVMUsageObserver) ObserveVM(ctx context.Context, _ string) (map[string]any, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestListVMsUsageObservationTimeoutIsHonest(t *testing.T) {
	authority, store, _ := testAuthority(t)
	seedVMTableTask(t, store, "task-a", "active", 2, 4096, 20, "2026-12-09T01:00:00+00:00", nil)
	authority.usageObserver = timeoutVMUsageObserver{}
	started := time.Now()
	status, payload := requestVMPage(t, authority, "/internal/v1/management/vms?include=usage")
	if elapsed := time.Since(started); elapsed < 1900*time.Millisecond || elapsed > 4*time.Second {
		t.Fatalf("observation timeout took %s", elapsed)
	}
	if status != http.StatusOK || !payload.UsagePartial || !payload.UsageUnavailable {
		t.Fatalf("status=%d partial=%v unavailable=%v", status, payload.UsagePartial, payload.UsageUnavailable)
	}
	if payload.Items[0].Usage["state"] != "unverified" || payload.Items[0].Usage["safe_code"] != "observation_timeout" {
		t.Fatalf("timeout usage = %#v", payload.Items[0].Usage)
	}
}
