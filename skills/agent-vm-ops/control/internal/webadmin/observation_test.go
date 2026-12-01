package webadmin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/config"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/lifecycle"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/native"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/state"
)

type webObservationGuest struct {
	config    map[string]any
	status    map[string]any
	statusErr error
}

func (guest *webObservationGuest) Init(context.Context, string, string, map[string]string) error {
	return nil
}
func (guest *webObservationGuest) ConfigSet(context.Context, string, string, string) error {
	return nil
}
func (guest *webObservationGuest) DeviceSet(context.Context, string, string, string, string) error {
	return nil
}
func (guest *webObservationGuest) DeviceAdd(context.Context, string, string, string, map[string]string) error {
	return nil
}
func (guest *webObservationGuest) DeviceRemove(context.Context, string, string) error { return nil }
func (guest *webObservationGuest) Start(context.Context, string) error                { return nil }
func (guest *webObservationGuest) Stop(context.Context, string) error                 { return nil }
func (guest *webObservationGuest) Delete(context.Context, string) error               { return nil }
func (guest *webObservationGuest) Exec(context.Context, string, []string, []byte) (native.Result, error) {
	return native.Result{}, nil
}
func (guest *webObservationGuest) Config(context.Context, string) (map[string]any, error) {
	return guest.config, nil
}
func (guest *webObservationGuest) Status(context.Context, string) (map[string]any, error) {
	if guest.statusErr != nil {
		return nil, guest.statusErr
	}
	return guest.status, nil
}

func webObservationTask(t *testing.T, store *state.Store, now time.Time) state.Task {
	t.Helper()
	lease := now.Add(time.Hour).Format(time.RFC3339Nano)
	task := state.Task{
		TaskID: "observation-task", SessionID: "observation-session", Generation: 1, State: "active",
		InstanceName: "agent-vm-observation-task", ImageFingerprint: strings.Repeat("a", 64),
		ResourcesJSON: `{"cpu":2,"memory_mib":4096,"disk_gib":20}`, ResourceReservationJSON: `{}`,
		LeaseExpiresAt: &lease, CreatedAt: now.Format(time.RFC3339Nano), UpdatedAt: now.Format(time.RFC3339Nano),
	}
	if err := store.InsertTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	return task
}

func TestVMObservationEndpointReturnsNativeMetrics(t *testing.T) {
	authority, store, cfg := testAuthority(t)
	now := time.Now().UTC()
	task := webObservationTask(t, store, now)
	guest := &webObservationGuest{
		config: map[string]any{
			"config": map[string]any{
				"user.agent-vm.managed":    "native-v1",
				"user.agent-vm.task":       task.TaskID,
				"user.agent-vm.session":    task.SessionID,
				"user.agent-vm.generation": "1",
			},
			"devices":          map[string]any{},
			"expanded_devices": map[string]any{},
		},
		status: map[string]any{
			"status": "Running",
			"cpu":    map[string]any{"usage": float64(1_000_000_000)},
			"memory": map[string]any{"usage": float64(1 << 30), "usage_peak": float64(2 << 30)},
			"disk":   map[string]any{"root": map[string]any{"usage": float64(3 << 30)}},
			"network": map[string]any{
				"eth0": map[string]any{"counters": map[string]any{"bytes_received": float64(11), "bytes_sent": float64(7)}},
			},
			"processes": float64(9),
		},
	}
	authority.Lifecycle = lifecycle.New(store, config.Config{Project: "agents"}, lifecycle.Options{Guest: guest, Clock: authority.Clock})

	request := httptest.NewRequest(http.MethodGet, "/internal/v1/management/vms/"+task.TaskID+"/observation", nil)
	request = request.WithContext(WithPeerUID(request.Context(), cfg.WebUID))
	request.Header.Set(forwardedActorHeader, "admin@example")
	recorder := httptest.NewRecorder()
	authority.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("observation status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var value map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	if value["observation_state"] != "available" || value["native_state"] != "running" || value["guest_available"] != true {
		t.Fatalf("observation = %#v", value)
	}
	metrics := value["metrics"].(map[string]any)
	if metrics["memory_used_bytes"].(map[string]any)["value_bytes"] != "1073741824" {
		t.Fatalf("memory = %#v", metrics["memory_used_bytes"])
	}
	if metrics["process_count"].(map[string]any)["value"] != float64(9) {
		t.Fatalf("processes = %#v", metrics["process_count"])
	}
}

func TestVMInventoryFiltersHeldAndUnheld(t *testing.T) {
	authority, store, cfg := testAuthority(t)
	now := time.Now().UTC()
	held := webObservationTask(t, store, now)
	lease := now.Add(time.Hour).Format(time.RFC3339Nano)
	unheld := state.Task{
		TaskID: "unheld-task", SessionID: "unheld-session", Generation: 1, State: "active",
		InstanceName: "agent-vm-unheld-task", ImageFingerprint: strings.Repeat("a", 64),
		ResourcesJSON: `{"cpu":1,"memory_mib":2048,"disk_gib":10}`, ResourceReservationJSON: `{}`,
		LeaseExpiresAt: &lease, CreatedAt: now.Format(time.RFC3339Nano), UpdatedAt: now.Format(time.RFC3339Nano),
	}
	if err := store.InsertTask(context.Background(), unheld); err != nil {
		t.Fatal(err)
	}
	if changed, err := store.PinTaskIf(context.Background(), held.TaskID, state.TaskCondition{States: []string{"active"}, NoHold: true}, now.Format(time.RFC3339Nano), "owner review"); err != nil || !changed {
		t.Fatalf("pin changed=%v err=%v", changed, err)
	}
	request := func(query string) []string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/internal/v1/management/vms"+query, nil)
		req = req.WithContext(WithPeerUID(req.Context(), cfg.WebUID))
		req.Header.Set(forwardedActorHeader, "admin@example")
		recorder := httptest.NewRecorder()
		authority.Handler().ServeHTTP(recorder, req)
		if recorder.Code != http.StatusOK {
			t.Fatalf("list status=%d body=%s", recorder.Code, recorder.Body.String())
		}
		var page struct {
			Items []struct {
				TaskID string `json:"task_id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			ids = append(ids, item.TaskID)
		}
		return ids
	}
	if ids := request("?hold=held"); len(ids) != 1 || ids[0] != held.TaskID {
		t.Fatalf("held results = %#v", ids)
	}
	if ids := request("?hold=unheld"); len(ids) != 1 || ids[0] != unheld.TaskID {
		t.Fatalf("unheld results = %#v", ids)
	}
}

func TestVMObservationEndpointRejectsUnknownAndUnavailable(t *testing.T) {
	authority, store, cfg := testAuthority(t)
	now := time.Now().UTC()
	task := webObservationTask(t, store, now)
	request := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req = req.WithContext(WithPeerUID(req.Context(), cfg.WebUID))
		req.Header.Set(forwardedActorHeader, "admin@example")
		recorder := httptest.NewRecorder()
		authority.Handler().ServeHTTP(recorder, req)
		return recorder
	}
	if response := request("/internal/v1/management/vms/missing-task/observation"); response.Code != http.StatusNotFound {
		t.Fatalf("missing task status=%d body=%s", response.Code, response.Body.String())
	}
	if response := request("/internal/v1/management/vms/" + task.TaskID + "/observation"); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable observation status=%d body=%s", response.Code, response.Body.String())
	}
}
