package lifecycle

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/config"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/native"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/protocol"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/state"
)

func TestMaintenanceTerminalizesDeadWorkerPendingOperation(t *testing.T) {
	cases := []struct {
		name          string
		worker        func(time.Time) map[string]any
		quiescenceErr error
		wantPending   bool
	}{
		{
			name: "finished",
			worker: func(now time.Time) map[string]any {
				return map[string]any{"state": "finished", "pid": int64(1 << 30), "process_group": int64(1 << 30), "start_time": "1", "finished_at": nowString(time.Now().Add(-time.Minute))}
			},
		},
		{
			name: "exited with observation",
			worker: func(now time.Time) map[string]any {
				return map[string]any{"state": "exited", "pid": int64(1 << 30), "process_group": int64(1 << 30), "start_time": "1", "observed_at": nowString(time.Now().Add(-time.Minute))}
			},
		},
		{
			name: "quiescence unproven",
			worker: func(now time.Time) map[string]any {
				return map[string]any{"state": "finished", "pid": int64(1 << 30), "process_group": int64(1 << 30), "start_time": "1", "finished_at": nowString(time.Now().Add(-time.Minute))}
			},
			quiescenceErr: fmt.Errorf("native work remains"),
			wantPending:   true,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
			store, err := state.OpenForTest(filepath.Join(t.TempDir(), "dead-worker.sqlite3"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			ctx := context.Background()
			lease := nowString(now.Add(time.Hour))
			task := state.Task{TaskID: "active-peer", SessionID: "active-peer", Generation: 2, State: stateActive, InstanceName: "instance-active-peer", LeaseExpiresAt: &lease, CreatedAt: nowString(now), UpdatedAt: nowString(now), ResourcesJSON: "{}", ResourceReservationJSON: "{}"}
			if err := store.InsertTask(ctx, task); err != nil {
				t.Fatal(err)
			}
			if err := store.UpsertPort(ctx, state.Port{TaskID: task.TaskID, Generation: task.Generation, PortName: "ssh", Protocol: "tcp", HostPort: 20000, VMPort: 22, DeviceName: "proxy-ssh-tcp", State: "active", CreatedAt: nowString(now)}); err != nil {
				t.Fatal(err)
			}
			operationID := "dead-worker-port-remove"
			request := protocol.Request{"protocol": protocol.Version, "action": "port-remove", "session_id": task.SessionID, "generation": task.Generation, "operation_id": operationID, "name": "ssh", "port_protocol": "tcp"}
			digest, err := protocol.Digest(request)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.RecordOperation(ctx, operationID, "port-remove", &task.SessionID, &task.Generation, map[string]any{"outcome": "pending", "_request": map[string]any(request), "_request_digest": digest, "worker": testCase.worker(now)}); err != nil {
				t.Fatal(err)
			}
			guest := &quiescentScopedGuest{scopedGuest: &scopedGuest{startupGuest: &startupGuest{}, tasks: map[string]state.Task{task.InstanceName: task}}, quiescenceErr: testCase.quiescenceErr}
			cfg := config.Defaults()
			cfg.StateDB = store.Path()
			cfg.Network = ""
			cfg.NetworkACL = ""
			service := New(store, cfg, Options{Guest: guest, Clock: func() time.Time { return now }, LockDir: t.TempDir(), Resident: true})
			service.MarkReady()
			roundErr := service.RunMaintenance(ctx, maintenanceReconcileLane)
			operation, err := store.GetOperation(ctx, operationID)
			if err != nil || operation == nil {
				t.Fatalf("operation = %#v, error = %v", operation, err)
			}
			if testCase.wantPending {
				if operation.Response["outcome"] != "pending" {
					t.Fatalf("outcome = %#v, want pending", operation.Response["outcome"])
				}
				if roundErr == nil {
					t.Fatal("round succeeded without quiescence")
				}
				if code := protocol.AsError(roundErr).Code; code != "startup_reconcile_required" {
					t.Fatalf("round error = %s, want startup_reconcile_required", code)
				}
				if err := service.maintenanceAdmission(ctx); err == nil {
					t.Fatal("admission reopened without quiescence")
				}
				return
			}
			if roundErr != nil {
				t.Fatalf("round = %v", roundErr)
			}
			if operation.Response["outcome"] != "error" {
				t.Fatalf("outcome = %#v, want error", operation.Response["outcome"])
			}
			control, ok := operation.Response["error"].(map[string]any)
			if !ok || control["code"] != "operation_outcome_unknown" {
				t.Fatalf("error = %#v", operation.Response["error"])
			}
			if operation.Response["_request"] == nil || operation.Response["worker"] == nil {
				t.Fatal("original request or worker evidence was lost")
			}
			pending, err := store.PendingOperations(ctx)
			if err != nil || len(pending) != 0 {
				t.Fatalf("pending = %#v, error = %v", pending, err)
			}
			if err := service.maintenanceAdmission(ctx); err != nil {
				t.Fatalf("admission = %v", err)
			}
			current, err := store.GetTask(ctx, map[string]any{"task_id": task.TaskID})
			if err != nil || current == nil || current.State != stateActive || current.LeaseExpiresAt == nil {
				t.Fatalf("task = %#v, error = %v", current, err)
			}
			ports, err := store.ListPorts(ctx, task.TaskID)
			if err != nil || len(ports) != 1 {
				t.Fatalf("ports = %#v, error = %v", ports, err)
			}
		})
	}
}

func TestMaintenanceKeepsTaskPageFailureWhenPendingRowResolves(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	store, err := state.OpenForTest(filepath.Join(t.TempDir(), "task-page-failure.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	lease := nowString(now.Add(time.Hour))
	active := state.Task{TaskID: "active-peer", SessionID: "active-peer", Generation: 2, State: stateActive, InstanceName: "instance-active-peer", LeaseExpiresAt: &lease, CreatedAt: nowString(now), UpdatedAt: nowString(now), ResourcesJSON: "{}", ResourceReservationJSON: "{}"}
	closing := state.Task{TaskID: "closing-peer", SessionID: "closing-peer", Generation: 1, State: stateClosing, InstanceName: "instance-closing-peer", CreatedAt: nowString(now), UpdatedAt: nowString(now), ResourcesJSON: "{}", ResourceReservationJSON: "{}"}
	for _, task := range []state.Task{active, closing} {
		if err := store.InsertTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		if err := store.UpsertPort(ctx, state.Port{TaskID: task.TaskID, Generation: task.Generation, PortName: "ssh", Protocol: "tcp", HostPort: 20000 + int64(len(task.TaskID)), VMPort: 22, DeviceName: "proxy-ssh-tcp", State: "active", CreatedAt: nowString(now)}); err != nil {
			t.Fatal(err)
		}
	}
	operationID := "dead-worker-port-remove"
	request := protocol.Request{"protocol": protocol.Version, "action": "port-remove", "session_id": active.SessionID, "generation": active.Generation, "operation_id": operationID, "name": "ssh", "port_protocol": "tcp"}
	digest, err := protocol.Digest(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordOperation(ctx, operationID, "port-remove", &active.SessionID, &active.Generation, map[string]any{"outcome": "pending", "_request": map[string]any(request), "_request_digest": digest, "worker": map[string]any{"state": "finished", "pid": int64(1 << 30), "process_group": int64(1 << 30), "start_time": "1", "finished_at": nowString(time.Now().Add(-time.Minute))}}); err != nil {
		t.Fatal(err)
	}
	guest := &quiescentScopedGuest{scopedGuest: &scopedGuest{startupGuest: &startupGuest{stopErr: fmt.Errorf("stop failed")}, tasks: map[string]state.Task{active.InstanceName: active, closing.InstanceName: closing}}}
	cfg := config.Defaults()
	cfg.StateDB = store.Path()
	cfg.Network = ""
	cfg.NetworkACL = ""
	service := New(store, cfg, Options{Guest: guest, Clock: func() time.Time { return now }, LockDir: t.TempDir(), Resident: true})
	service.MarkReady()
	roundErr := service.RunMaintenance(ctx, maintenanceReconcileLane)
	if roundErr == nil {
		t.Fatal("round succeeded despite a task-page failure")
	}
	operation, err := store.GetOperation(ctx, operationID)
	if err != nil || operation == nil || operation.Response["outcome"] != "error" {
		t.Fatalf("operation = %#v, error = %v", operation, err)
	}
	if err := service.maintenanceAdmission(ctx); err == nil {
		t.Fatal("admission reopened despite a task-page failure")
	}
}

func TestMaintenanceKeepsDeterministicMaintenanceRowsPending(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		action      string
		operationID func(string, int64) string
	}{
		{
			name:        "timer-expire",
			action:      "timer-expire",
			operationID: func(session string, _ int64) string { return "timer-expire-" + session },
		},
		{
			name:        "maintenance release",
			action:      "release",
			operationID: func(session string, generation int64) string { return maintenanceCleanupOperationID("release", session, generation) },
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
			store, err := state.OpenForTest(filepath.Join(t.TempDir(), "deterministic-maintenance.sqlite3"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			ctx := context.Background()
			lease := nowString(now.Add(time.Hour))
			task := state.Task{TaskID: "active-peer", SessionID: "active-peer", Generation: 2, State: stateActive, InstanceName: "instance-active-peer", LeaseExpiresAt: &lease, CreatedAt: nowString(now), UpdatedAt: nowString(now), ResourcesJSON: "{}", ResourceReservationJSON: "{}"}
			if err := store.InsertTask(ctx, task); err != nil {
				t.Fatal(err)
			}
			operationID := testCase.operationID(task.SessionID, task.Generation)
			if err := store.RecordOperation(ctx, operationID, testCase.action, &task.SessionID, &task.Generation, map[string]any{"outcome": "pending", "worker": map[string]any{"state": "finished", "pid": int64(1 << 30), "process_group": int64(1 << 30), "start_time": "1", "finished_at": nowString(time.Now().Add(-time.Minute))}}); err != nil {
				t.Fatal(err)
			}
			guest := &quiescentScopedGuest{scopedGuest: &scopedGuest{startupGuest: &startupGuest{}, tasks: map[string]state.Task{task.InstanceName: task}}}
			cfg := config.Defaults()
			cfg.StateDB = store.Path()
			cfg.Network = ""
			cfg.NetworkACL = ""
			service := New(store, cfg, Options{Guest: guest, Clock: func() time.Time { return now }, LockDir: t.TempDir(), Resident: true})
			service.MarkReady()
			_ = service.RunMaintenance(ctx, maintenanceReconcileLane)
			operation, err := store.GetOperation(ctx, operationID)
			if err != nil || operation == nil || operation.Response["outcome"] != "pending" {
				t.Fatalf("operation = %#v, error = %v; want the deterministic row to stay pending", operation, err)
			}
			if err := service.maintenanceAdmission(ctx); err == nil {
				t.Fatal("admission reopened with a deterministic maintenance row pending")
			}
		})
	}
}

func TestStartupReconcileTerminalizesDeadWorkerBeforeEarlyReturn(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	store, err := state.OpenForTest(filepath.Join(t.TempDir(), "startup-dead-worker.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	lease := nowString(now.Add(time.Hour))
	task := state.Task{TaskID: "cached-peer", SessionID: "cached-peer", Generation: 1, State: stateCached, InstanceName: "instance-cached-peer", LeaseExpiresAt: &lease, CreatedAt: nowString(now), UpdatedAt: nowString(now), ResourcesJSON: "{}", ResourceReservationJSON: "{}"}
	if err := store.InsertTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	operationID := "cached-release-uncertain"
	request := protocol.Request{"protocol": protocol.Version, "action": "release", "session_id": task.SessionID, "generation": task.Generation, "operation_id": operationID}
	digest, err := protocol.Digest(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordOperation(ctx, operationID, "release", &task.SessionID, &task.Generation, map[string]any{"outcome": "pending", "_request": map[string]any(request), "_request_digest": digest, "worker": map[string]any{"state": "finished", "pid": int64(1 << 30), "process_group": int64(1 << 30), "start_time": "1", "finished_at": nowString(time.Now().Add(-time.Minute))}}); err != nil {
		t.Fatal(err)
	}
	guest := &quiescentScopedGuest{scopedGuest: &scopedGuest{startupGuest: &startupGuest{}, tasks: map[string]state.Task{task.InstanceName: task}}}
	cfg := config.Defaults()
	cfg.StateDB = store.Path()
	cfg.Network = ""
	cfg.NetworkACL = ""
	service := New(store, cfg, Options{Guest: guest, Clock: func() time.Time { return now }, LockDir: t.TempDir(), Resident: true})
	service.MarkReady()
	startupErr := service.StartupReconcile(ctx)
	if startupErr != nil && protocol.AsError(startupErr).Code == "operation_unverified" {
		t.Fatalf("startup returned the cached-release placeholder instead of terminalizing: %v", startupErr)
	}
	operation, err := store.GetOperation(ctx, operationID)
	if err != nil || operation == nil || operation.Response["outcome"] != "error" {
		t.Fatalf("operation = %#v, error = %v", operation, err)
	}
	control, ok := operation.Response["error"].(map[string]any)
	if !ok || control["code"] != "operation_outcome_unknown" {
		t.Fatalf("error = %#v", operation.Response["error"])
	}
}

func TestMaintenanceUnverifiedJournalDoesNotStarveExpiry(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	session := "blocked"
	generation := int64(1)
	if err := f.store.RecordOperation(ctx, "blocked", "release", &session, &generation, map[string]any{"outcome": "pending", "worker": map[string]any{"state": "exited", "start_attempted": false}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		_ = f.service.RunMaintenance(ctx, maintenanceReconcileLane)
		f.now = f.now.Add(65 * time.Second)
	}
	for _, name := range []string{"target", "expired-peer"} {
		task, err := f.store.GetTask(ctx, map[string]any{"session_id": name})
		if err != nil || task.State != stateCached {
			t.Fatalf("expired task %s starved: %#v %v", name, task, err)
		}
	}
	peer, _ := f.store.GetTask(ctx, map[string]any{"session_id": "active-peer"})
	if peer.State != stateActive {
		t.Fatal("effective lease was changed")
	}
	pending, _ := f.store.GetOperation(ctx, "blocked")
	if pending.Response["outcome"] != "pending" {
		t.Fatal("unverified intent was discarded")
	}
}

func TestManualReconcileBadCachedAcquireDoesNotPreventExpiry(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	task := state.Task{TaskID: "bad-cache", SessionID: "bad-cache", Generation: 2, State: stateCached, InstanceName: "instance-bad-cache", CreatedAt: nowString(f.now), UpdatedAt: nowString(f.now), ResourcesJSON: "{}", ResourceReservationJSON: "{}"}
	if err := f.store.InsertTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	request := protocol.Request{"protocol": 4, "action": "acquire", "session_id": task.SessionID, "generation": int64(1), "operation_id": "bad-acquire"}
	digest, _ := protocol.Digest(request)
	old := int64(1)
	if err := f.store.RecordOperation(ctx, "bad-acquire", "acquire", &task.SessionID, &old, map[string]any{"outcome": "pending", "_request": map[string]any(request), "_request_digest": digest, "_task_generation": old, "_task_id": task.TaskID, "worker": map[string]any{"state": "exited", "start_attempted": false}}); err != nil {
		t.Fatal(err)
	}
	_, err := f.service.Dispatch(ctx, protocol.Request{"protocol": 4, "action": "admin-reconcile", "session_id": "operator", "generation": 0, "operation_id": "global-reconcile", "apply": true})
	if err == nil {
		t.Fatal("invalid binding was accepted")
	}
	current, _ := f.store.GetTask(ctx, map[string]any{"session_id": "target"})
	if current.State != stateCached {
		t.Fatalf("unrelated expired target was not closed: %s (%v)", current.State, err)
	}
}

func TestGlobalGarbageCollectionPreviewDoesNotRequireOperation(t *testing.T) {
	f := newScopedFixture(t)
	response, err := f.service.Dispatch(context.Background(), protocol.Request{
		"protocol": protocol.Version, "action": "admin-gc", "session_id": "operator", "generation": int64(0), "apply": false,
	})
	if err != nil {
		t.Fatalf("read-only admin gc preview failed: %v", err)
	}
	if response == nil {
		t.Fatal("read-only admin gc preview returned no response")
	}
}

func newCachedReleaseFixture(t *testing.T, mutations ...func(map[string]any)) *scopedFixture {
	f := newScopedFixture(t)
	ctx := context.Background()
	task := state.Task{TaskID: "cached-release", SessionID: "cached-release", Generation: 4, State: stateCached, InstanceName: "instance-cached-release", CreatedAt: nowString(f.now), UpdatedAt: nowString(f.now), ResourcesJSON: "{}", ResourceReservationJSON: "{}"}
	if err := f.store.InsertTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	f.guest.tasks[task.InstanceName] = task
	f.guest.stopped = append(f.guest.stopped, task.InstanceName)
	request := protocol.Request{"protocol": 4, "action": "release", "session_id": task.SessionID, "generation": task.Generation, "operation_id": "cached-release"}
	digest, _ := protocol.Digest(request)
	response := map[string]any{"outcome": "pending", "_request": map[string]any(request), "_request_digest": digest, "worker": map[string]any{"state": "finished", "pid": int64(2147483647), "process_group": int64(2147483647), "start_time": "original"}}
	for _, mutate := range mutations {
		mutate(response)
	}
	if err := f.store.RecordOperation(ctx, "cached-release", "release", &task.SessionID, &task.Generation, response); err != nil {
		t.Fatal(err)
	}

	return f
}

func TestMaintenanceFinalizesVerifiedCachedRelease(t *testing.T) {
	f := newCachedReleaseFixture(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		_ = f.service.RunMaintenance(ctx, maintenanceReconcileLane)
		f.now = f.now.Add(65 * time.Second)
	}
	op, _ := f.store.GetOperation(ctx, "cached-release")
	if op.Response["outcome"] == "pending" {
		t.Fatal("verified cached release journal remains pending")
	}
	worker, _ := op.Response["worker"].(map[string]any)
	if worker["start_time"] != "original" {
		t.Fatal("original worker evidence lost")
	}
}

func TestMaintenanceFailureClosesAdmissionAndKeepsRepairRunning(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	session := "blocked"
	generation := int64(1)
	if err := f.store.RecordOperation(ctx, "blocked", "release", &session, &generation, map[string]any{"outcome": "pending", "worker": map[string]any{"state": "exited", "start_attempted": false}}); err != nil {
		t.Fatal(err)
	}
	if err := f.service.RunMaintenance(ctx, maintenanceReconcileLane); err == nil {
		t.Fatal("unverified operation was hidden")
	}
	health, err := f.service.doctor(ctx)
	if err != nil || health["ready"] != false || !f.service.Ready() {
		t.Fatalf("health must fail without resetting scheduler startup: %#v %v", health, err)
	}
	metrics, err := f.service.adminMetrics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	doctor, ok := metrics["doctor"].(map[string]any)
	if !ok || doctor["ready"] != false {
		t.Fatalf("admin metrics doctor health ignored maintenance failure: %#v", metrics["doctor"])
	}
	_, err = f.service.acquire(ctx, protocol.Request{"session_id": "new", "generation": 0})
	if protocol.AsError(err).Code != "maintenance_unhealthy" {
		t.Fatalf("new admission was not fenced: %v", err)
	}
	_, err = f.service.restart(ctx, protocol.Request{"session_id": "active-peer", "generation": 2})
	if protocol.AsError(err).Code != "maintenance_unhealthy" {
		t.Fatalf("restart was not fenced: %v", err)
	}
	if _, err := f.service.status(ctx, "active-peer"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.renew(ctx, protocol.Request{"session_id": "active-peer", "generation": 2}); err != nil {
		t.Fatalf("maintenance failure blocked valid lease renewal: %v", err)
	}
	// An explicit, verified repair is simulated here; maintenance itself must
	// never discard the unverified record just to open admission.
	if err := f.store.RecordOperation(ctx, "blocked", "release", &session, &generation, map[string]any{"outcome": "error", "error": protocol.NewError("lease_released", "fixture repair", nil)}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		f.now = f.now.Add(65 * time.Second)
		_ = f.service.RunMaintenance(ctx, maintenanceReconcileLane)
	}
	if err := f.service.maintenanceAdmission(ctx); err != nil {
		t.Fatalf("clean repair cycles did not restore admission: %v", err)
	}
}

func TestMaintenanceAdmissionFencePreventsDispatchJournal(t *testing.T) {
	for _, testCase := range []struct {
		name       string
		action     string
		session    string
		generation int64
	}{
		{name: "acquire", action: "acquire", session: "new", generation: 0},
		{name: "restart", action: "restart", session: "active-peer", generation: 2},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			f := newScopedFixture(t)
			ctx := context.Background()
			cursor, err := f.store.MaintenanceCursor(ctx)
			if err != nil {
				t.Fatal(err)
			}
			cursor.Reconcile.LastErrorCode = "operation_unverified"
			cursor.Reconcile.LastErrorPhase = maintenanceReconcileLane
			cursor.Reconcile.CycleFailed = true
			if err := f.store.SetMaintenanceCursor(ctx, cursor); err != nil {
				t.Fatal(err)
			}

			operationID := "blocked-" + testCase.name
			request := protocol.Request{
				"protocol":     protocol.Version,
				"action":       testCase.action,
				"session_id":   testCase.session,
				"generation":   testCase.generation,
				"operation_id": operationID,
			}
			_, err = f.service.Dispatch(ctx, request)
			if protocol.AsError(err).Code != "maintenance_unhealthy" {
				t.Fatalf("dispatch error = %v", err)
			}
			operation, err := f.store.GetOperation(ctx, operationID)
			if err != nil {
				t.Fatal(err)
			}
			if operation != nil {
				t.Fatalf("maintenance fence claimed an operation: %#v", operation)
			}
		})
	}
}

func TestRecoveryFinalizesUnattemptedRestartBehindMaintenanceFence(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	cursor, err := f.store.MaintenanceCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cursor.Reconcile.LastErrorCode = "operation_unverified"
	cursor.Reconcile.LastErrorPhase = maintenanceReconcileLane
	cursor.Reconcile.CycleFailed = true
	if err := f.store.SetMaintenanceCursor(ctx, cursor); err != nil {
		t.Fatal(err)
	}

	session, generation, operationID := "active-peer", int64(2), "old-restart"
	request := protocol.Request{
		"protocol":     protocol.Version,
		"action":       "restart",
		"session_id":   session,
		"generation":   generation,
		"operation_id": operationID,
	}
	digest, err := protocol.Digest(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordOperation(ctx, operationID, "restart", &session, &generation, map[string]any{
		"outcome": "pending", "_request": map[string]any(request), "_request_digest": digest,
		"worker": map[string]any{"state": "starting", "start_attempted": false},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.service.reconcilePendingWorker(ctx, operationID); err != nil {
		t.Fatal(err)
	}
	pending, err := f.store.PendingOperations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.service.recoverPending(ctx, pending); err != nil {
		t.Fatal(err)
	}
	operation, err := f.store.GetOperation(ctx, operationID)
	if err != nil {
		t.Fatal(err)
	}
	if operation == nil || operation.Response["outcome"] != "error" {
		t.Fatalf("unattempted restart remained unresolved: %#v", operation)
	}
	control, ok := operation.Response["error"].(map[string]any)
	if !ok || control["code"] != "maintenance_unhealthy" {
		t.Fatalf("recovered restart error = %#v", operation.Response["error"])
	}
}

func TestResizeAllowRestartRollsBackReservationWhenMaintenanceIsUnhealthy(t *testing.T) {
	f := newScopedFixture(t)
	f.service.Config.StoragePath = ""
	ctx := context.Background()
	cursor, err := f.store.MaintenanceCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cursor.Reconcile.LastErrorCode = "operation_unverified"
	cursor.Reconcile.LastErrorPhase = maintenanceReconcileLane
	cursor.Reconcile.CycleFailed = true
	if err := f.store.SetMaintenanceCursor(ctx, cursor); err != nil {
		t.Fatal(err)
	}

	_, err = f.service.resize(ctx, protocol.Request{
		"session_id": "active-peer", "generation": int64(2), "allow_restart": true,
		"memory_mib": int64(10240),
	})
	if protocol.AsError(err).Code != "maintenance_unhealthy" {
		t.Fatalf("resize error = %v", err)
	}
	task, err := f.store.GetTask(ctx, map[string]any{"session_id": "active-peer"})
	if err != nil {
		t.Fatal(err)
	}
	if task.ResourceReservationJSON != "{}" || task.ReservationBytes != 0 {
		t.Fatalf("maintenance-fenced resize left reservation: %#v", task)
	}
}

func TestMaintenanceFenceAllowsExistingOperationReplay(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	cursor, err := f.store.MaintenanceCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cursor.Reconcile.LastErrorCode = "operation_unverified"
	cursor.Reconcile.LastErrorPhase = maintenanceReconcileLane
	cursor.Reconcile.CycleFailed = true
	if err := f.store.SetMaintenanceCursor(ctx, cursor); err != nil {
		t.Fatal(err)
	}
	request := protocol.Request{"protocol": protocol.Version, "action": "restart", "session_id": "active-peer", "generation": int64(2), "operation_id": "replay-restart"}
	digest, err := protocol.Digest(request)
	if err != nil {
		t.Fatal(err)
	}
	result := map[string]any{"task_id": "active-peer", "session_id": "active-peer", "generation": int64(2), "state": stateActive, "effective_lease": true}
	response := protocol.Success(request, result)
	response["_request"] = map[string]any(request)
	response["_request_digest"] = digest
	if err := f.store.RecordOperation(ctx, "replay-restart", "restart", stringPointer("active-peer"), generationPointer(2, true), response); err != nil {
		t.Fatal(err)
	}
	got, err := f.service.Dispatch(ctx, request)
	if err != nil {
		t.Fatalf("existing operation replay was fenced: %v", err)
	}
	if got["operation_id"] != "replay-restart" || got["outcome"] != "replayed" {
		t.Fatalf("unexpected replay response: %#v", got)
	}
}

func TestCachedReleaseRecoveryRejectsUnverifiedEvidence(t *testing.T) {
	for _, scenario := range []string{"digest", "binding", "request", "worker", "generation", "running", "lease", "reservation", "ports", "native-owner", "native-unavailable", "native-proxy"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			f := newCachedReleaseFixture(t, func(r map[string]any) {
				switch scenario {
				case "digest":
					r["_request_digest"] = "corrupt"
				case "binding":
					r["_task_id"] = "foreign"
				case "request":
					r["_request"].(map[string]any)["session_id"] = "foreign"
				case "worker":
					r["worker"] = map[string]any{"state": "starting", "start_attempted": true}
				}
			})
			updates := map[string]any{}
			switch scenario {
			case "generation":
				updates["generation"] = int64(5)
			case "running":
				f.guest.stopped = nil
			case "lease":
				updates["lease_expires_at"] = nowString(f.now.Add(time.Hour))
			case "reservation":
				updates["reservation_bytes"] = int64(1)
			case "ports":
				if err := f.store.UpsertPort(ctx, state.Port{TaskID: "cached-release", Generation: 4, PortName: "ssh", Protocol: "tcp", HostPort: 20010, VMPort: 22, DeviceName: "proxy-ssh-tcp", State: "active"}); err != nil {
					t.Fatal(err)
				}
			case "native-owner":
				task := f.guest.tasks["instance-cached-release"]
				task.Generation = 5
				f.guest.tasks[task.InstanceName] = task
			case "native-unavailable":
				f.service.Guest = nil
			case "native-proxy":
				f.service.Guest = &proxyCachedGuest{f.guest}
			}
			if len(updates) > 0 {
				if err := f.store.UpdateTask(ctx, "cached-release", updates); err != nil {
					t.Fatal(err)
				}
			}
			_ = f.service.reconcileCachedRelease(ctx, "cached-release")
			op, _ := f.store.GetOperation(ctx, "cached-release")
			if op.Response["outcome"] != "pending" {
				t.Fatalf("unsafe release was finalized: %#v", op.Response)
			}
		})
	}
}

func TestMaintenanceScansPastFullPageOfUnverifiedJournals(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	generation := int64(1)
	for i := 0; i < 8; i++ {
		session := fmt.Sprintf("blocked-%02d", i)
		if err := f.store.RecordOperation(ctx, session, "release", &session, &generation, map[string]any{"outcome": "pending", "worker": map[string]any{"state": "exited", "start_attempted": false}}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 8; i++ {
		_ = f.service.RunMaintenance(ctx, maintenanceReconcileLane)
		f.now = f.now.Add(65 * time.Second)
	}
	for _, session := range []string{"target", "expired-peer"} {
		task, _ := f.store.GetTask(ctx, map[string]any{"session_id": session})
		if task.State != stateCached {
			t.Fatalf("full pending page starved %s: %s", session, task.State)
		}
	}
	if f.service.maintenanceAdmission(ctx) == nil {
		t.Fatal("other successful pages hid unresolved maintenance failure")
	}
}

type proxyCachedGuest struct{ *scopedGuest }

func (g *proxyCachedGuest) Config(ctx context.Context, name string) (map[string]any, error) {
	info, err := g.scopedGuest.Config(ctx, name)
	if err == nil && name == "instance-cached-release" {
		info["expanded_devices"] = map[string]any{"foreign-proxy": map[string]any{"type": "proxy"}}
	}
	return info, err
}

// destroyedGuest reports native not-found for instances that are gone, the way
// a completed destroy leaves the host. missingInstanceError carries the
// project name the fixture sets below.
type destroyedGuest struct{ *scopedGuest }

func (g *destroyedGuest) Config(ctx context.Context, name string) (map[string]any, error) {
	if _, ok := g.tasks[name]; !ok {
		return nil, missingInstanceError(name)
	}
	return g.scopedGuest.Config(ctx, name)
}

func (g *destroyedGuest) Status(ctx context.Context, name string) (map[string]any, error) {
	if _, ok := g.tasks[name]; !ok {
		return nil, missingInstanceError(name)
	}
	return g.scopedGuest.Status(ctx, name)
}

// destroyedTargetFixture models the host state after the target VM is gone:
// the create that the scoped reconciliation was meant to roll back has already
// lost its task row and its native instance. stateAbsent keeps the row as an
// explicit tombstone instead of deleting it.
func destroyedTargetFixture(t *testing.T, state string) *scopedFixture {
	t.Helper()
	f := newScopedFixture(t)
	ctx := context.Background()
	f.service.Config.Project = "agents"
	f.service.Guest = &destroyedGuest{scopedGuest: f.guest}
	delete(f.guest.tasks, "instance-target")
	if err := f.store.DeletePort(ctx, "target", "ssh", "tcp"); err != nil {
		t.Fatal(err)
	}
	if state == stateAbsent {
		if err := f.store.UpdateTask(ctx, "target", map[string]any{"state": stateAbsent, "lease_expires_at": nil, "updated_at": nowString(f.now)}); err != nil {
			t.Fatal(err)
		}
	} else if err := f.store.DeleteTask(ctx, "target"); err != nil {
		t.Fatal(err)
	}
	return f
}

// pendingScopedReconcile journals the operator's scoped reconciliation of the
// pending acquire. recoveryAttempts models a row that recovery already tried
// once, which is the case that used to be skipped without any dispatch.
func pendingScopedReconcile(t *testing.T, f *scopedFixture, recoveryAttempts bool, worker map[string]any) {
	t.Helper()
	request := protocol.Request{
		"protocol": protocol.Version, "action": "admin-reconcile-session",
		"session_id": "target", "task_id": "target", "generation": int64(2),
		"pending_operation_id": "pending-target", "apply": true,
		"operation_id": "scoped-recovery",
	}
	digest, err := protocol.Digest(request)
	if err != nil {
		t.Fatal(err)
	}
	response := map[string]any{"outcome": "pending", "_request": map[string]any(request), "_request_digest": digest, "worker": worker}
	if recoveryAttempts {
		response["_recovery_attempts"] = int64(1)
	}
	if err := f.store.RecordOperation(context.Background(), "scoped-recovery", "admin-reconcile-session", stringPointer("target"), generationPointer(2, true), response); err != nil {
		t.Fatal(err)
	}
}

func unstartedWorker(f *scopedFixture) map[string]any {
	return map[string]any{
		"state": "exited", "start_attempted": false,
		"prepared_at": nowString(f.now.Add(-2 * time.Minute)),
		"observed_at": nowString(f.now.Add(-time.Minute)),
	}
}

// attemptedWorker models a start attempt that left no process identity, the
// shape WorkerStartFailed records when the spawn itself failed. Every recovery
// attempt re-dispatches it: the recorded `exited` state, not the attempt count,
// is what proves no process survives.
func attemptedWorker(f *scopedFixture) map[string]any {
	return map[string]any{
		"state": "exited", "start_attempted": true,
		"finished_at": nowString(f.now.Add(-time.Minute)),
	}
}

// A scoped reconciliation that the dispatch refuses deterministically must
// terminalize the journal row through the maintenance lane and reopen
// admission. Both refusal codes and both recovery-attempt states are covered,
// because the refusal is only observable if the retry is admitted first.
func TestMaintenanceTerminalizesRefusedScopedReconcile(t *testing.T) {
	for _, testCase := range []struct {
		name             string
		targetState      string
		recoveryAttempts bool
		worker           func(*scopedFixture) map[string]any
		wantCode         string
	}{
		{name: "deleted-target-retried", targetState: "deleted", recoveryAttempts: true, wantCode: "stale_target"},
		{name: "deleted-target-first-attempt", targetState: "deleted", wantCode: "stale_target"},
		{name: "absent-target-retried", targetState: stateAbsent, recoveryAttempts: true, wantCode: "task_transition"},
		{name: "absent-target-first-attempt", targetState: stateAbsent, wantCode: "task_transition"},
		{name: "attempted-worker-first-attempt", targetState: "deleted", worker: attemptedWorker, wantCode: "stale_target"},
		{name: "attempted-worker-retried", targetState: "deleted", recoveryAttempts: true, worker: attemptedWorker, wantCode: "stale_target"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			f := destroyedTargetFixture(t, testCase.targetState)
			ctx := context.Background()
			worker := unstartedWorker(f)
			if testCase.worker != nil {
				worker = testCase.worker(f)
			}
			pendingScopedReconcile(t, f, testCase.recoveryAttempts, worker)

			for range 4 {
				_ = f.service.RunMaintenance(ctx, maintenanceReconcileLane)
				f.now = f.now.Add(65 * time.Second)
			}

			operation, err := f.store.GetOperation(ctx, "scoped-recovery")
			if err != nil {
				t.Fatal(err)
			}
			if stringValue(operation.Response["outcome"]) != "error" {
				t.Fatalf("refused scoped reconcile stayed unresolved: %#v", operation.Response)
			}
			control, ok := operation.Response["error"].(map[string]any)
			if !ok || stringValue(control["code"]) != testCase.wantCode {
				t.Fatalf("terminal evidence = %#v, want code %s", operation.Response["error"], testCase.wantCode)
			}
			if err := f.service.maintenanceAdmission(ctx); err != nil {
				t.Fatalf("admission stayed closed after terminal journal: %v", err)
			}
		})
	}
}

// A scoped reconciliation that already spent its first recovery attempt is
// re-dispatched only on proven pre-spawn evidence. The decision reads the
// recorded evidence alone -- the explicit start_attempted flag and the absence
// of a process identity -- never whether the host can still see the process.
func TestMaintenanceKeepsScopedReconcileFencedWhileWorkerUnresolved(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		worker map[string]any
	}{
		{name: "running-with-recorded-identity", worker: map[string]any{"state": "running", "start_attempted": true, "pid": int64(1 << 30), "process_group": int64(1 << 30), "start_time": "1"}},
		{name: "starting-with-recorded-identity", worker: map[string]any{"state": "starting", "start_attempted": true, "pid": int64(1 << 30), "process_group": int64(1 << 30), "start_time": "1"}},
		{name: "pre-spawn-claim-with-recorded-identity", worker: map[string]any{"state": "exited", "start_attempted": false, "pid": int64(1 << 30), "process_group": int64(1 << 30), "start_time": "1"}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			f := destroyedTargetFixture(t, "deleted")
			ctx := context.Background()
			pendingScopedReconcile(t, f, true, testCase.worker)

			for range 4 {
				_ = f.service.RunMaintenance(ctx, maintenanceReconcileLane)
				f.now = f.now.Add(65 * time.Second)
			}

			operation, err := f.store.GetOperation(ctx, "scoped-recovery")
			if err != nil {
				t.Fatal(err)
			}
			if stringValue(operation.Response["outcome"]) != "pending" {
				t.Fatalf("an attempted worker was resolved speculatively: %#v", operation.Response)
			}
			// The scoped row itself must be the unresolved operation, so this
			// cannot be satisfied by an unrelated fixture row.
			if err := f.service.ensureMaintenanceOperationResolved(ctx, "scoped-recovery"); err == nil {
				t.Fatal("scoped row reported resolved while it is still pending")
			}
			if err := f.service.maintenanceAdmission(ctx); err == nil {
				t.Fatal("admission opened while a scoped worker remained unresolved")
			}
		})
	}
}

// A retry admitted on pre-spawn evidence performs the scoped cleanup and
// reopens admission: the retry decision only admits the attempt, the dispatch
// still re-validates the whole target fence itself.
func TestMaintenanceCompletesAdmittedScopedReconcileRetry(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	pendingScopedReconcile(t, f, true, unstartedWorker(f))

	for range 3 {
		_ = f.service.RunMaintenance(ctx, maintenanceReconcileLane)
		f.now = f.now.Add(65 * time.Second)
	}

	operation, err := f.store.GetOperation(ctx, "scoped-recovery")
	if err != nil {
		t.Fatal(err)
	}
	if stringValue(operation.Response["outcome"]) != "success" {
		t.Fatalf("admitted scoped retry did not complete: %#v", operation.Response)
	}
	acquire, err := f.store.GetOperation(ctx, "pending-target")
	if err != nil {
		t.Fatal(err)
	}
	if stringValue(acquire.Response["outcome"]) != "error" {
		t.Fatalf("scoped retry left the target acquire unresolved: %#v", acquire.Response)
	}
	if err := f.service.maintenanceAdmission(ctx); err != nil {
		t.Fatalf("admission stayed closed after a completed scoped retry: %v", err)
	}
}

// settleTargetAcquire journals the referenced acquire as already terminal. A
// terminal journal row is immutable, so a fence over it can never become
// viable again and the scoped row can only converge through a refusal.
func settleTargetAcquire(t *testing.T, f *scopedFixture) {
	t.Helper()
	err := f.store.RecordOperation(context.Background(), "pending-target", "acquire", stringPointer("target"), generationPointer(2, true), map[string]any{
		"outcome": "error",
		"error":   protocol.NewError("lease_released", "fixture: the target acquire is already settled", nil),
	})
	if err != nil {
		t.Fatal(err)
	}
}

// pinTarget freezes the target's lease deadline the way `pin` does, before any
// expiry transition can claim the task.
func pinTarget(t *testing.T, f *scopedFixture, reason string) {
	t.Helper()
	pinned, err := f.store.PinTaskIf(context.Background(), "target", state.TaskCondition{Generation: generationPointer(2, true), States: []string{stateActive}}, nowString(f.now.Add(-time.Hour)), reason)
	if err != nil || !pinned {
		t.Fatalf("pin target: pinned=%v err=%v", pinned, err)
	}
}

// A pinned session leaves the task in `active` past its frozen lease deadline,
// so the scoped row's dispatch is the only thing that can converge it. The
// referenced acquire is settled and immutable, so the deterministic refusal
// must terminalize the row as `error`, reopen admission and leave the pin
// semantics untouched.
func TestMaintenanceTerminalizesRefusedScopedReconcileForPinnedSession(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		leasePast   bool
		wantBlocker string
	}{
		{name: "frozen-expired-lease", leasePast: true, wantBlocker: "pending_acquire_settled"},
		{name: "unexpired-lease", wantBlocker: "lease_unexpired"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			f := newScopedFixture(t)
			ctx := context.Background()
			frozen := nowString(f.now.Add(-time.Minute))
			if !testCase.leasePast {
				frozen = nowString(f.now.Add(time.Hour))
				if err := f.store.UpdateTask(ctx, "target", map[string]any{"lease_expires_at": frozen, "updated_at": nowString(f.now)}); err != nil {
					t.Fatal(err)
				}
			}
			settleTargetAcquire(t, f)
			pinTarget(t, f, "issue 174")
			pendingScopedReconcile(t, f, false, unstartedWorker(f))

			for range 4 {
				_ = f.service.RunMaintenance(ctx, maintenanceReconcileLane)
				f.now = f.now.Add(65 * time.Second)
			}

			operation, err := f.store.GetOperation(ctx, "scoped-recovery")
			if err != nil {
				t.Fatal(err)
			}
			if stringValue(operation.Response["outcome"]) != "error" {
				t.Fatalf("pinned scoped reconcile stayed unresolved: %#v", operation.Response)
			}
			control, ok := operation.Response["error"].(map[string]any)
			if !ok || stringValue(control["code"]) != "stale_target" {
				t.Fatalf("terminal evidence = %#v, want code stale_target", operation.Response["error"])
			}
			detail, detailOK := control["detail"].(map[string]any)
			diagnosis, diagnosisOK := detail["diagnosis"].(map[string]any)
			if !detailOK || !diagnosisOK || diagnosis["recovery_allowed"] != false || stringValue(diagnosis["recovery_blocker"]) != testCase.wantBlocker {
				t.Fatalf("diagnosis = %#v, want blocker %s", control["detail"], testCase.wantBlocker)
			}
			if _, preserved := operation.Response["worker"]; !preserved {
				t.Fatal("terminal refusal discarded the recorded worker evidence")
			}
			if err := f.service.maintenanceAdmission(ctx); err != nil {
				t.Fatalf("admission stayed closed after terminal journal: %v", err)
			}
			task, err := f.store.GetTask(ctx, map[string]any{"session_id": "target"})
			if err != nil {
				t.Fatal(err)
			}
			if task.State != stateActive || task.PinnedAt == nil || task.LeaseExpiresAt == nil || *task.LeaseExpiresAt != frozen {
				t.Fatalf("pinned session was not left untouched: %#v, want frozen lease %s", task, frozen)
			}
		})
	}
}

// Terminalizing on a settled acquire requires the scoped operation's own
// recorded worker to prove that native work never started. Without that
// evidence the row keeps blocking admission, and an operator's fresh attempt at
// the same reconciliation still terminalizes its own row instead of leaving a
// second permanent pending row behind.
func TestMaintenanceKeepsPinnedScopedReconcileFencedWithoutPreSpawnEvidence(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		worker map[string]any
		strip  bool
	}{
		{name: "attempted-start-without-identity", worker: map[string]any{"state": "exited", "start_attempted": true}},
		{name: "identity-without-start-attempt", worker: map[string]any{"state": "exited", "start_attempted": false, "pid": int64(1 << 30), "process_group": int64(1 << 30), "start_time": "1"}},
		{name: "recorded-worker-identity", worker: map[string]any{"state": "running", "start_attempted": true, "pid": int64(1 << 30), "process_group": int64(1 << 30), "start_time": "1"}},
		{name: "no-worker-evidence", strip: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			f := newScopedFixture(t)
			ctx := context.Background()
			settleTargetAcquire(t, f)
			pinTarget(t, f, "issue 174")
			worker := unstartedWorker(f)
			if testCase.worker != nil {
				worker = testCase.worker
			}
			pendingScopedReconcile(t, f, false, worker)
			if testCase.strip {
				if err := f.store.UpdateOperationResponse(ctx, "scoped-recovery", func(response map[string]any) error {
					delete(response, "worker")
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}

			for range 4 {
				_ = f.service.RunMaintenance(ctx, maintenanceReconcileLane)
				f.now = f.now.Add(65 * time.Second)
			}

			operation, err := f.store.GetOperation(ctx, "scoped-recovery")
			if err != nil {
				t.Fatal(err)
			}
			// Every sub-case must reach the scoped fence itself; a row that was
			// skipped earlier would make the assertion below vacuous.
			if _, dispatched := operation.Response["_recovery_attempts"]; !dispatched {
				t.Fatal("the row never reached the scoped fence, so this sub-case proves nothing")
			}
			if stringValue(operation.Response["outcome"]) != "pending" {
				t.Fatalf("a scoped row without pre-spawn evidence was resolved speculatively: %#v", operation.Response)
			}
			if err := f.service.maintenanceAdmission(ctx); err == nil {
				t.Fatal("admission opened while the scoped pre-spawn state stayed unverified")
			}
		})
	}
}

// The operator path stays journal-preserving for a pinned session: a fresh apply
// with its own operation ID records the same deterministic refusal on its own
// journal row, so an operator retry never leaves a second permanent pending row.
func TestPinnedScopedReconcileFreshApplyTerminalizesOperatorRow(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	settleTargetAcquire(t, f)
	pinTarget(t, f, "issue 174")

	request := protocol.Request{
		"protocol": protocol.Version, "action": "admin-reconcile-session",
		"session_id": "target", "task_id": "target", "generation": int64(2),
		"pending_operation_id": "pending-target", "apply": true,
		"operation_id": "operator-recovery",
	}
	_, err := f.service.Dispatch(ctx, request)
	if err == nil {
		t.Fatal("operator attempt unexpectedly succeeded")
	}
	if code := stringValue(protocol.AsError(err).Code); code != "stale_target" {
		t.Fatalf("operator refusal = %v, want stale_target", err)
	}
	operation, err := f.store.GetOperation(ctx, "operator-recovery")
	if err != nil {
		t.Fatal(err)
	}
	if stringValue(operation.Response["outcome"]) != "error" {
		t.Fatalf("operator row stayed unresolved: %#v", operation.Response)
	}
	control, ok := operation.Response["error"].(map[string]any)
	detail, _ := control["detail"].(map[string]any)
	diagnosis, _ := detail["diagnosis"].(map[string]any)
	if !ok || stringValue(control["code"]) != "stale_target" || stringValue(diagnosis["recovery_blocker"]) != "pending_acquire_settled" {
		t.Fatalf("operator diagnosis = %#v, want stale_target with pending_acquire_settled", operation.Response["error"])
	}
	pending, err := f.store.PendingOperations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range pending {
		if row.Action == "admin-reconcile-session" {
			t.Fatalf("operator attempt left a pending scoped row behind: %s", row.OperationID)
		}
	}
}

// The referenced acquire row can also be absent entirely: a journal that names
// an operation which was never claimed. The refusal is the same deterministic
// one, because a missing row cannot appear later under this identity, and the
// pinned session still keeps its hold and its frozen lease deadline.
func TestMaintenanceTerminalizesScopedReconcileWithMissingAcquireRow(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	frozen := nowString(f.now.Add(-time.Minute))
	settleTargetAcquire(t, f)
	pinTarget(t, f, "issue 174")
	request := protocol.Request{
		"protocol": protocol.Version, "action": "admin-reconcile-session",
		"session_id": "target", "task_id": "target", "generation": int64(2),
		"pending_operation_id": "missing-acquire", "apply": true,
		"operation_id": "scoped-recovery",
	}
	digest, err := protocol.Digest(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordOperation(ctx, "scoped-recovery", "admin-reconcile-session", stringPointer("target"), generationPointer(2, true), map[string]any{
		"outcome":         "pending",
		"_request":        map[string]any(request),
		"_request_digest": digest,
		"worker":          unstartedWorker(f),
	}); err != nil {
		t.Fatal(err)
	}

	for range 4 {
		_ = f.service.RunMaintenance(ctx, maintenanceReconcileLane)
		f.now = f.now.Add(65 * time.Second)
	}

	operation, err := f.store.GetOperation(ctx, "scoped-recovery")
	if err != nil {
		t.Fatal(err)
	}
	control, ok := operation.Response["error"].(map[string]any)
	detail, _ := control["detail"].(map[string]any)
	diagnosis, _ := detail["diagnosis"].(map[string]any)
	if stringValue(operation.Response["outcome"]) != "error" || !ok || stringValue(control["code"]) != "stale_target" || stringValue(diagnosis["recovery_blocker"]) != "pending_acquire_settled" {
		t.Fatalf("a missing referenced acquire did not terminalize deterministically: %#v", operation.Response)
	}
	if err := f.service.maintenanceAdmission(ctx); err != nil {
		t.Fatalf("admission stayed closed after terminal journal: %v", err)
	}
	task, err := f.store.GetTask(ctx, map[string]any{"session_id": "target"})
	if err != nil {
		t.Fatal(err)
	}
	if task.State != stateActive || task.PinnedAt == nil || task.LeaseExpiresAt == nil || *task.LeaseExpiresAt != frozen {
		t.Fatalf("pinned session was not left untouched: %#v, want frozen lease %s", task, frozen)
	}
}

// quiescentScopedGuest adds the native quiescence proof to the scoped fixture
// guest, so a recovery boundary can run against a host that reports no
// surviving control child process and no Incus background operation.
type quiescentScopedGuest struct {
	*scopedGuest
	quiescenceErr error
}

func (guest *quiescentScopedGuest) VerifyRecoveryQuiescence(context.Context) error {
	return guest.quiescenceErr
}

// allowedStartWorker is the shape WorkerStartAllowed persists and then never
// follows with an outcome: an attempted start with no process identity. It is
// the evidence issue #179 leaves behind.
func allowedStartWorker(f *scopedFixture) map[string]any {
	return map[string]any{"state": "starting", "start_attempted": true, "prepared_at": nowString(f.now.Add(-time.Minute))}
}

// unrecordedStartFixture journals that shape for a pending acquire on a task
// that is still being prepared. The peer fixture rows are settled and removed so
// one maintenance round can be observed in isolation, and the rebuilt service
// carries the residency and the guest quiescence the terminal recovery requires.
func unrecordedStartFixture(t *testing.T, worker func(*scopedFixture) map[string]any, resident, quiescent bool, quiescenceErr error) *scopedFixture {
	t.Helper()
	ctx := context.Background()
	f := newScopedFixture(t)
	if err := f.store.RecordOperation(ctx, "pending-expired-peer", "acquire", stringPointer("expired-peer"), generationPointer(2, true), map[string]any{
		"outcome": "error",
		"error":   protocol.NewError("lease_released", "fixture: the peer journal row is already settled", nil),
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.DeletePort(ctx, "expired-peer", "ssh", "tcp"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.DeleteTask(ctx, "expired-peer"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpdateTask(ctx, "target", map[string]any{"state": statePreparing, "lease_expires_at": nowString(f.now.Add(time.Hour)), "updated_at": nowString(f.now)}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpdateOperationResponse(ctx, "pending-target", func(response map[string]any) error {
		response["worker"] = cloneMap(worker(f))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var guest native.Guest = f.guest
	if quiescent {
		guest = &quiescentScopedGuest{scopedGuest: f.guest, quiescenceErr: quiescenceErr}
	}
	f.service = New(f.store, f.service.Config, Options{Guest: guest, Resident: resident, Clock: func() time.Time { return f.now }, LockDir: f.service.lockDir})
	f.service.MarkReady()
	return f
}

// An allowed start that never recorded its outcome converges through the
// maintenance lane: once the host proves no worker process survives it, the row
// is terminalized as an unknown outcome with the evidence preserved, and
// admission reopens on the existing failure-free cycle rule.
func TestMaintenanceTerminalizesUnrecordedWorkerStart(t *testing.T) {
	f := unrecordedStartFixture(t, allowedStartWorker, true, true, nil)
	ctx := context.Background()

	for range 3 {
		_ = f.service.RunMaintenance(ctx, maintenanceReconcileLane)
		f.now = f.now.Add(65 * time.Second)
	}

	operation, err := f.store.GetOperation(ctx, "pending-target")
	if err != nil {
		t.Fatal(err)
	}
	if stringValue(operation.Response["outcome"]) != "error" {
		t.Fatalf("an allowed start without an outcome stayed unresolved: %#v", operation.Response)
	}
	control, ok := operation.Response["error"].(map[string]any)
	detail, detailOK := control["detail"].(map[string]any)
	if !ok || stringValue(control["code"]) != "operation_outcome_unknown" || !detailOK || detail["outcome_verified"] != false || detail["native_quiescence_verified"] != true {
		t.Fatalf("terminal evidence = %#v", operation.Response["error"])
	}
	worker, ok := operation.Response["worker"].(map[string]any)
	if !ok || stringValue(worker["state"]) != "starting" || worker["start_attempted"] != true {
		t.Fatalf("terminal write discarded the recorded worker evidence: %#v", operation.Response["worker"])
	}
	if _, reconciled := operation.Response["_historical_reconciled"]; reconciled {
		t.Fatal("the terminal write claimed an operator reconciliation it never had")
	}
	if err := f.service.maintenanceAdmission(ctx); err != nil {
		t.Fatalf("admission stayed closed after the terminal journal row: %v", err)
	}
	health, err := f.service.doctor(ctx)
	if err != nil || health["ready"] != true {
		t.Fatalf("doctor did not report readiness: %#v %v", health, err)
	}
	metrics, err := f.service.adminMetrics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pending, ok := metrics["pending_operations"].([]any)
	if !ok {
		t.Fatalf("admin metrics reported no pending operation list: %#v", metrics["pending_operations"])
	}
	for _, item := range pending {
		if row, ok := item.(map[string]any); ok && stringValue(row["session_id"]) == "target" {
			t.Fatalf("the slot still reports a pending operation, so deployd cannot stage: %#v", row)
		}
	}
	unknown, ok := metrics["historical_unknown_operations"].([]any)
	if !ok {
		t.Fatalf("admin metrics reported no historical unknown list: %#v", metrics["historical_unknown_operations"])
	}
	listed := false
	for _, item := range unknown {
		if row, ok := item.(map[string]any); ok && stringValue(row["operation_id"]) == "pending-target" {
			listed = true
		}
	}
	if !listed {
		t.Fatal("the terminal row was not retained as an unreconciled historical unknown")
	}
}

// The terminal recovery is fail-closed: a row that may own a live process -- any
// recorded identity, or a start whose process absence the host cannot prove --
// keeps the row pending and keeps admission closed.
func TestMaintenanceKeepsUnrecordedWorkerStartFenced(t *testing.T) {
	for _, testCase := range []struct {
		name          string
		worker        func(*scopedFixture) map[string]any
		resident      bool
		quiescent     bool
		quiescenceErr error
	}{
		{
			name: "recorded-identity", resident: true, quiescent: true,
			worker: func(*scopedFixture) map[string]any {
				return map[string]any{"state": "starting", "start_attempted": true, "pid": int64(1 << 30), "process_group": int64(1 << 30), "start_time": "1"}
			},
		},
		{
			name: "partial-identity", resident: true, quiescent: true,
			worker: func(*scopedFixture) map[string]any {
				return map[string]any{"state": "starting", "start_attempted": true, "pid": int64(1 << 30)}
			},
		},
		{name: "quiescence-unproven", worker: allowedStartWorker, resident: true, quiescent: true, quiescenceErr: fmt.Errorf("native background operations are not clear")},
		{name: "not-resident", worker: allowedStartWorker, quiescent: true},
		{name: "no-native-authority", worker: allowedStartWorker, resident: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			f := unrecordedStartFixture(t, testCase.worker, testCase.resident, testCase.quiescent, testCase.quiescenceErr)
			ctx := context.Background()

			// The unproven start must be what fails the round, not an unrelated
			// maintenance error, so the first attempt is asserted as well.
			for attempt := range 3 {
				roundErr := f.service.RunMaintenance(ctx, maintenanceReconcileLane)
				if attempt == 0 && (roundErr == nil || protocol.AsError(roundErr).Code != "state_unverified") {
					t.Fatalf("maintenance did not report the unproven start: %v", roundErr)
				}
				f.now = f.now.Add(65 * time.Second)
			}

			operation, err := f.store.GetOperation(ctx, "pending-target")
			if err != nil {
				t.Fatal(err)
			}
			if stringValue(operation.Response["outcome"]) != "pending" {
				t.Fatalf("an unproven start was resolved speculatively: %#v", operation.Response)
			}
			cursor, cursorErr := f.store.MaintenanceCursor(ctx)
			if cursorErr != nil {
				t.Fatal(cursorErr)
			}
			if cursor.Reconcile.LastErrorCode != "state_unverified" {
				t.Fatalf("the fenced round was not recorded: %#v", cursor.Reconcile)
			}
			if err := f.service.maintenanceAdmission(ctx); err == nil {
				t.Fatal("admission opened while the worker start stayed unproven")
			}
		})
	}
}

// unrecordedWorkerStart decides the only journal shape the terminal recovery
// accepts, and the predicate is pinned on both sides.
func TestUnrecordedWorkerStartShape(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		worker map[string]any
		want   bool
	}{
		{name: "allowed-start-without-identity", worker: map[string]any{"state": "starting", "start_attempted": true, "prepared_at": "2026-11-07T08:40:00Z"}, want: true},
		{name: "pre-spawn-claim", worker: map[string]any{"state": "starting", "start_attempted": false}},
		{name: "missing-start-attempt", worker: map[string]any{"state": "starting"}},
		{name: "failed-start-recorded-exited", worker: map[string]any{"state": "exited", "start_attempted": true}},
		{name: "running", worker: map[string]any{"state": "running", "start_attempted": true}},
		{name: "finished", worker: map[string]any{"state": "finished", "start_attempted": true}},
		{name: "recorded-pid", worker: map[string]any{"state": "starting", "start_attempted": true, "pid": int64(4)}},
		{name: "recorded-process-group", worker: map[string]any{"state": "starting", "start_attempted": true, "process_group": int64(4)}},
		{name: "recorded-start-time", worker: map[string]any{"state": "starting", "start_attempted": true, "start_time": "1"}},
		{name: "no-worker", worker: nil},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := unrecordedWorkerStart(testCase.worker); got != testCase.want {
				t.Fatalf("unrecordedWorkerStart(%#v) = %v, want %v", testCase.worker, got, testCase.want)
			}
		})
	}
}

// The terminal write is pinned directly: only a recovery boundary on a resident,
// quiescent host may close the row, and nothing else about the call may reach it.
func TestUnrecordedWorkerStartRecoveryEvidence(t *testing.T) {
	for _, testCase := range []struct {
		name         string
		resident     bool
		quiescent    bool
		fence        string
		dispatch     bool
		activeOp     bool
		wantTerminal bool
	}{
		{name: "maintenance-fenced", resident: true, quiescent: true, fence: "maintenance", wantTerminal: true},
		{name: "startup-fenced", resident: true, quiescent: true, fence: "startup", wantTerminal: true},
		{name: "not-fenced", resident: true, quiescent: true},
		{name: "not-resident", quiescent: true, fence: "maintenance"},
		{name: "no-quiescence-authority", resident: true, fence: "maintenance"},
		{name: "inside-another-dispatch", resident: true, quiescent: true, fence: "maintenance", dispatch: true},
		{name: "active-operation", resident: true, quiescent: true, fence: "maintenance", activeOp: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			f := unrecordedStartFixture(t, allowedStartWorker, testCase.resident, testCase.quiescent, nil)
			ctx := context.Background()
			switch testCase.fence {
			case "maintenance":
				ctx = context.WithValue(ctx, maintenanceRecoveryFenceContextKey{}, true)
			case "startup":
				ctx = context.WithValue(ctx, startupRecoveryFenceContextKey{}, true)
			}
			if testCase.dispatch {
				ctx = native.WithWorkerRecorder(ctx, "other-operation", f.service)
			}
			if testCase.activeOp {
				defer f.service.markOperationActive("other-operation")()
			}

			err := f.service.reconcilePendingWorker(ctx, "pending-target")
			operation, loadErr := f.store.GetOperation(ctx, "pending-target")
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			if !testCase.wantTerminal {
				if err == nil || protocol.AsError(err).Code != "state_unverified" || stringValue(operation.Response["outcome"]) != "pending" {
					t.Fatalf("an unproven start was closed: err=%v record=%#v", err, operation.Response)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			control, ok := operation.Response["error"].(map[string]any)
			if stringValue(operation.Response["outcome"]) != "error" || !ok || stringValue(control["code"]) != "operation_outcome_unknown" {
				t.Fatalf("terminal record = %#v", operation.Response)
			}
			worker, ok := operation.Response["worker"].(map[string]any)
			if !ok || stringValue(worker["state"]) != "starting" || worker["start_attempted"] != true {
				t.Fatalf("terminal record lost the worker evidence: %#v", operation.Response["worker"])
			}
		})
	}
}

// A destroy row keeps its own rearm path: at the startup boundary a deleting
// target is rearmed (evidence recorded, row still pending), while the
// maintenance boundary never claims it and records nothing.
func TestUnrecordedWorkerStartLeavesDestroyToItsRearmPath(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		fence       string
		targetState string
		rearmed     bool
	}{
		{name: "startup-boundary-rearms-the-destroy", fence: "startup", targetState: stateDeleting, rearmed: true},
		{name: "maintenance-boundary-never-claims-destroy", fence: "maintenance", targetState: stateDeleting},
		{name: "startup-boundary-keeps-a-non-deleting-target-pending", fence: "startup", targetState: statePreparing},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			f := unrecordedStartFixture(t, allowedStartWorker, true, true, nil)
			ctx := context.Background()
			if testCase.fence == "startup" {
				ctx = context.WithValue(ctx, startupRecoveryFenceContextKey{}, true)
			} else {
				ctx = context.WithValue(ctx, maintenanceRecoveryFenceContextKey{}, true)
			}
			if err := f.store.UpdateTask(ctx, "target", map[string]any{"state": testCase.targetState, "updated_at": nowString(f.now)}); err != nil {
				t.Fatal(err)
			}
			if err := f.store.SetMeta(ctx, "draining", "1"); err != nil {
				t.Fatal(err)
			}
			if err := f.store.SetMeta(ctx, "drain_owner", "release-fixture"); err != nil {
				t.Fatal(err)
			}
			request := protocol.Request{"protocol": protocol.Version, "action": "destroy", "session_id": "target", "generation": int64(2), "operation_id": "stuck-destroy"}
			digest, err := protocol.Digest(request)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.store.RecordOperation(ctx, "stuck-destroy", "destroy", stringPointer("target"), generationPointer(2, true), map[string]any{
				"outcome":         "pending",
				"_request":        map[string]any(request),
				"_request_digest": digest,
				"worker":          allowedStartWorker(f),
			}); err != nil {
				t.Fatal(err)
			}

			err = f.service.reconcilePendingWorker(ctx, "stuck-destroy")
			operation, loadErr := f.store.GetOperation(ctx, "stuck-destroy")
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			if testCase.rearmed {
				if err != nil {
					t.Fatalf("startup rearm failed: %v", err)
				}
				if operation.Response["_worker_recovery_evidence"] == nil {
					t.Fatal("rearm did not record its evidence")
				}
				worker, _ := operation.Response["worker"].(map[string]any)
				if stringValue(worker["state"]) != "exited" {
					t.Fatalf("rearm did not settle the worker evidence: %#v", worker)
				}
			} else {
				if err == nil || protocol.AsError(err).Code != "state_unverified" {
					t.Fatalf("%s: a destroy row that cannot be rearmed was handled: %v", testCase.name, err)
				}
				if operation.Response["_worker_recovery_evidence"] != nil {
					t.Fatal("rearm evidence was written for a target that cannot be rearmed")
				}
			}
			if stringValue(operation.Response["outcome"]) != "pending" {
				t.Fatalf("the destroy row was terminalized instead of rearmed: %#v", operation.Response)
			}
		})
	}
}

// The documented startup boundary closes the row through its own wiring, not
// only through the leaf reconciler the evidence test drives directly.
func TestStartupReconcileTerminalizesUnrecordedWorkerStart(t *testing.T) {
	f := unrecordedStartFixture(t, allowedStartWorker, true, true, nil)
	ctx := context.Background()

	if err := f.service.StartupReconcile(ctx); err != nil {
		t.Fatalf("startup recovery failed: %v", err)
	}

	operation, err := f.store.GetOperation(ctx, "pending-target")
	if err != nil {
		t.Fatal(err)
	}
	control, ok := operation.Response["error"].(map[string]any)
	if stringValue(operation.Response["outcome"]) != "error" || !ok || stringValue(control["code"]) != "operation_outcome_unknown" {
		t.Fatalf("startup recovery left the row unresolved: %#v", operation.Response)
	}
}

// An operator reason is text: the handler must count characters, like protocol
// validation does, not UTF-8 bytes.
func TestHistoricalCleanupCountsReasonInCharacters(t *testing.T) {
	f := unrecordedStartFixture(t, allowedStartWorker, true, true, nil)
	ctx := context.Background()
	if err := f.service.StartupReconcile(ctx); err != nil {
		t.Fatalf("startup recovery failed: %v", err)
	}
	request := func(reason string) protocol.Request {
		return protocol.Request{"operation_ids": []any{"pending-target"}, "reason": reason, "apply": false}
	}

	// 500 CJK characters are 1500 UTF-8 bytes; the documented limit is characters.
	result, err := f.service.reconcileHistoricalUnknown(ctx, request(strings.Repeat("心", 500)))
	if err != nil {
		t.Fatalf("a 500-character reason was rejected: %v", err)
	}
	if result["dry_run"] != true || result["native_quiescence_verified"] != true {
		t.Fatalf("unexpected preview result: %#v", result)
	}
	if _, err := f.service.reconcileHistoricalUnknown(ctx, request(strings.Repeat("心", 501))); err == nil || protocol.AsError(err).Code != "invalid_request" {
		t.Fatalf("an over-limit reason was accepted: %v", err)
	}
}

// The terminal write is action-agnostic apart from destroy, so a restart row with
// the same evidence shape converges the same way.
func TestUnrecordedWorkerStartTerminalizesNonAcquireActions(t *testing.T) {
	f := unrecordedStartFixture(t, allowedStartWorker, true, true, nil)
	ctx := context.WithValue(context.Background(), maintenanceRecoveryFenceContextKey{}, true)
	request := protocol.Request{"protocol": protocol.Version, "action": "restart", "session_id": "target", "generation": int64(2), "operation_id": "stuck-restart"}
	digest, err := protocol.Digest(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordOperation(ctx, "stuck-restart", "restart", stringPointer("target"), generationPointer(2, true), map[string]any{
		"outcome":         "pending",
		"_request":        map[string]any(request),
		"_request_digest": digest,
		"worker":          allowedStartWorker(f),
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.service.reconcilePendingWorker(ctx, "stuck-restart"); err != nil {
		t.Fatalf("restart recovery failed: %v", err)
	}
	operation, err := f.store.GetOperation(ctx, "stuck-restart")
	if err != nil {
		t.Fatal(err)
	}
	control, ok := operation.Response["error"].(map[string]any)
	if stringValue(operation.Response["outcome"]) != "error" || !ok || stringValue(control["code"]) != "operation_outcome_unknown" {
		t.Fatalf("restart row was not terminalized: %#v", operation.Response)
	}
}
