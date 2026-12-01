package lifecycle

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/config"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/state"
)

type observationGuest struct {
	startupGuest
	statusValue map[string]any
	statusErr   error
}

func (guest *observationGuest) Config(context.Context, string) (map[string]any, error) {
	return guest.config, nil
}

func (guest *observationGuest) Status(context.Context, string) (map[string]any, error) {
	if guest.statusErr != nil {
		return nil, guest.statusErr
	}
	return guest.statusValue, nil
}

func observationOwnership(taskID, session string) map[string]any {
	return map[string]any{
		"config": map[string]any{
			"user.agent-vm.managed":    "native-v1",
			"user.agent-vm.task":       taskID,
			"user.agent-vm.session":    session,
			"user.agent-vm.generation": "1",
		},
		"devices":          map[string]any{},
		"expanded_devices": map[string]any{},
	}
}

func TestObserveVMReturnsBoundedMetricsAndSamplesCPU(t *testing.T) {
	store, err := state.OpenForTest(t.TempDir() + "/state.sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	lease := now.Add(30 * time.Minute).Format(time.RFC3339Nano)
	task := state.Task{
		TaskID: "observation-task", SessionID: "observation-session", Generation: 1, State: stateActive,
		InstanceName: "agent-vm-observation-task", ImageFingerprint: strings.Repeat("a", 64),
		ResourcesJSON: `{"cpu":2,"memory_mib":4096,"disk_gib":20}`, ResourceReservationJSON: `{}`,
		LeaseExpiresAt: &lease, CreatedAt: now.Format(time.RFC3339Nano), UpdatedAt: now.Format(time.RFC3339Nano),
	}
	if err := store.InsertTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	guest := &observationGuest{
		startupGuest: startupGuest{config: observationOwnership(task.TaskID, task.SessionID)},
		statusValue: map[string]any{
			"status": "Running",
			"cpu":    map[string]any{"usage": float64(1_000_000_000)},
			"memory": map[string]any{"usage": float64(1 << 30), "usage_peak": float64(2 << 30)},
			"disk":   map[string]any{"root": map[string]any{"usage": float64(5 << 30)}},
			"network": map[string]any{
				"eth0": map[string]any{"counters": map[string]any{"bytes_received": float64(100), "bytes_sent": float64(50)}},
			},
			"processes": float64(17),
		},
	}
	service := New(store, config.Config{Project: "agents"}, Options{Guest: guest, Clock: func() time.Time { return now }})

	first, err := service.ObserveVM(context.Background(), task.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if first["observation_state"] != "available" || first["native_state"] != "running" || first["guest_available"] != true {
		t.Fatalf("first observation = %#v", first)
	}
	firstMetrics := first["metrics"].(map[string]any)
	if firstMetrics["cpu_usage_percent"].(map[string]any)["state"] != "unverified" {
		t.Fatalf("first CPU sample was not unverified: %#v", firstMetrics["cpu_usage_percent"])
	}
	if firstMetrics["memory_used_bytes"].(map[string]any)["value_bytes"] != "1073741824" {
		t.Fatalf("memory = %#v", firstMetrics["memory_used_bytes"])
	}
	if firstMetrics["network_received_bytes"].(map[string]any)["value_bytes"] != "100" {
		t.Fatalf("network = %#v", firstMetrics["network_received_bytes"])
	}

	now = now.Add(10 * time.Second)
	guest.statusValue["cpu"] = map[string]any{"usage": float64(3_000_000_000)}
	second, err := service.ObserveVM(context.Background(), task.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	cpu := second["metrics"].(map[string]any)["cpu_usage_percent"].(map[string]any)
	if cpu["state"] != "available" || cpu["value"] != float64(10) {
		t.Fatalf("sampled CPU = %#v", cpu)
	}
}

func TestObserveVMKeepsMissingAndFailedStatesExplicit(t *testing.T) {
	store, err := state.OpenForTest(t.TempDir() + "/state.sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	task := state.Task{
		TaskID: "missing-task", SessionID: "missing-session", Generation: 1, State: stateAbsent,
		InstanceName: "agent-vm-missing-task", ImageFingerprint: strings.Repeat("a", 64),
		ResourcesJSON: `{"cpu":2,"memory_mib":4096,"disk_gib":20}`, ResourceReservationJSON: `{}`,
		CreatedAt: now.Format(time.RFC3339Nano), UpdatedAt: now.Format(time.RFC3339Nano),
	}
	if err := store.InsertTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	service := New(store, config.Config{Project: "agents"}, Options{Guest: &observationGuest{}, Clock: func() time.Time { return now }})
	missing, err := service.ObserveVM(context.Background(), task.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if missing["observation_state"] != "missing" || missing["native_state"] != "absent" || missing["guest_available"] != false || missing["safe_code"] != "native_missing" {
		t.Fatalf("missing observation = %#v", missing)
	}

	task.State = stateActive
	task.TaskID = "failed-task"
	task.SessionID = "failed-session"
	task.InstanceName = "agent-vm-failed-task"
	lease := now.Add(30 * time.Minute).Format(time.RFC3339Nano)
	task.LeaseExpiresAt = &lease
	if err := store.InsertTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	failedGuest := &observationGuest{startupGuest: startupGuest{config: observationOwnership(task.TaskID, task.SessionID)}, statusErr: errors.New("native query failed")}
	service = New(store, config.Config{Project: "agents"}, Options{Guest: failedGuest, Clock: func() time.Time { return now }})
	failed, err := service.ObserveVM(context.Background(), task.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if failed["observation_state"] != "failed" || failed["safe_code"] != "native_unavailable" {
		t.Fatalf("failed observation = %#v", failed)
	}
}

func TestObserveCPUPercentKeepsSubSecondBaseline(t *testing.T) {
	service := &Service{}
	task := &state.Task{TaskID: "cpu-task", Generation: 1, ResourcesJSON: `{"cpu":2,"memory_mib":4096,"disk_gib":20}`}
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if _, ok := service.observeCPUPercent(task, now, 1_000_000_000); ok {
		t.Fatal("first sample was accepted")
	}
	if _, ok := service.observeCPUPercent(task, now.Add(500*time.Millisecond), 2_000_000_000); ok {
		t.Fatal("sub-second sample overwrote the baseline")
	}
	percent, ok := service.observeCPUPercent(task, now.Add(10*time.Second), 3_000_000_000)
	if !ok || percent != 10 {
		t.Fatalf("sampled CPU = %v ok=%v", percent, ok)
	}
}

func TestObserveCPUPercentInvalidatesOnGenerationAndTTL(t *testing.T) {
	service := &Service{}
	task := &state.Task{TaskID: "cpu-task", Generation: 1, ResourcesJSON: `{"cpu":2,"memory_mib":4096,"disk_gib":20}`}
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	service.observeCPUPercent(task, now, 1_000_000_000)
	if percent, ok := service.observeCPUPercent(task, now.Add(10*time.Second), 3_000_000_000); !ok || percent != 10 {
		t.Fatalf("initial sample = %v ok=%v", percent, ok)
	}
	task.Generation = 2
	if _, ok := service.observeCPUPercent(task, now.Add(11*time.Second), 4_000_000_000); ok {
		t.Fatal("generation change reused the old baseline")
	}
	if percent, ok := service.observeCPUPercent(task, now.Add(21*time.Second), 6_000_000_000); !ok || percent != 10 {
		t.Fatalf("post-generation sample = %v ok=%v", percent, ok)
	}
	if _, ok := service.observeCPUPercent(task, now.Add(82*time.Second), 8_000_000_000); ok {
		t.Fatal("expired sample was reused")
	}
	if percent, ok := service.observeCPUPercent(task, now.Add(92*time.Second), 10_000_000_000); !ok || percent != 10 {
		t.Fatalf("post-TTL sample = %v ok=%v", percent, ok)
	}
}

func TestObserveVMReportsOwnershipFailure(t *testing.T) {
	store, err := state.OpenForTest(t.TempDir() + "/state.sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	lease := now.Add(30 * time.Minute).Format(time.RFC3339Nano)
	task := state.Task{
		TaskID: "ownership-task", SessionID: "ownership-session", Generation: 1, State: stateActive,
		InstanceName: "agent-vm-ownership-task", ImageFingerprint: strings.Repeat("a", 64),
		ResourcesJSON: `{"cpu":2,"memory_mib":4096,"disk_gib":20}`, ResourceReservationJSON: `{}`,
		LeaseExpiresAt: &lease, CreatedAt: now.Format(time.RFC3339Nano), UpdatedAt: now.Format(time.RFC3339Nano),
	}
	if err := store.InsertTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	guest := &observationGuest{startupGuest: startupGuest{config: observationOwnership("different-task", task.SessionID)}}
	service := New(store, config.Config{Project: "agents"}, Options{Guest: guest, Clock: func() time.Time { return now }})
	observation, err := service.ObserveVM(context.Background(), task.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if observation["observation_state"] != "failed" || observation["safe_code"] != "ownership_unverified" {
		t.Fatalf("ownership failure = %#v", observation)
	}
}
