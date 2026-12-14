package webadmin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/config"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/management"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/native"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/observe"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/publicmetrics"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/state"
)

func publicMetricsCapacity(now time.Time) map[string]any {
	return map[string]any{
		"observed_at":            now.Add(-10 * time.Second).Format(time.RFC3339Nano),
		"up":                     true,
		"admission_ready":        true,
		"draining":               false,
		"observation_consistent": true,
		"default_admission": map[string]any{
			"ready":     true,
			"requested": map[string]any{"cpu": int64(2), "memory_mib": int64(4096), "disk_gib": int64(20)},
		},
		"resources": map[string]any{
			"allocated":       map[string]any{"cpu": int64(3), "memory_mib": int64(2048), "disk_gib": int64(40)},
			"reserved":        map[string]any{"cpu": int64(1), "memory_mib": int64(1024), "disk_gib": int64(10)},
			"limits":          map[string]any{"cpu": int64(8), "memory_mib": int64(32768), "disk_gib": int64(500)},
			"remaining":       map[string]any{"cpu": int64(4), "memory_mib": int64(29696), "disk_gib": int64(450)},
			"memory_pressure": false,
			"policy":          map[string]any{"cpu_startup_pressure_full_avg10_percent": float64(20)},
		},
		"ct_cpu": map[string]any{
			"capacity_vcpu": int64(16),
			"usage_cores":   float64(4.25),
			"pressure": map[string]any{
				"some": map[string]any{"avg10": float64(0)},
				"full": map[string]any{"avg10": float64(0)},
			},
			"startup_pressure": map[string]any{"verified": true, "startup_blocked": false, "threshold_full_avg10_percent": float64(20)},
		},
		"ct_memory":   map[string]any{"capacity_bytes": int64(68719476736), "current_bytes": int64(10737418240), "pressure": false},
		"task_states": completeTaskStates(3),
	}
}

func publicMetricsHostResources() native.HostResources {
	return native.HostResources{
		CPUTotalCores:    new(int64(12)),
		CPUUsedCores:     new(float64(3.5)),
		MemoryTotalBytes: new(int64(34359738368)),
		MemoryUsedBytes:  new(int64(17179869184)),
		SwapTotalBytes:   new(int64(8589934592)),
		SwapUsedBytes:    new(int64(1073741824)),
	}
}

func publicMetricsServer(t *testing.T, now time.Time, capacity map[string]any) (*UnifiedServer, *state.Store, config.ManagementConfig) {
	t.Helper()
	return publicMetricsServerWithHost(t, now, capacity, func(context.Context) (native.HostResources, error) {
		return publicMetricsHostResources(), nil
	})
}

func publicMetricsServerWithHost(t *testing.T, now time.Time, capacity map[string]any, host func(context.Context) (native.HostResources, error)) (*UnifiedServer, *state.Store, config.ManagementConfig) {
	t.Helper()
	authority, store, cfg := testAuthority(t)
	authority.Clock = func() time.Time { return now }
	authority.HostResources = host
	authority.Snapshots = observe.NewSnapshotStore(t.TempDir())
	if capacity != nil {
		if err := authority.Snapshots.Publish("capacity", capacity); err != nil {
			t.Fatal(err)
		}
	}
	server, err := NewUnifiedServer(UnifiedOptions{
		Config: cfg, Authority: authority, Store: store, Snapshots: authority.Snapshots,
		Assets: fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("index")}}, Clock: authority.Clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	return server, store, cfg
}

func publicMetricsRequest(t *testing.T, server *UnifiedServer, method, path string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, nil)
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	return recorder
}

func publicMetricsBody(t *testing.T, recorder *httptest.ResponseRecorder) map[string]json.RawMessage {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("public metrics status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var value map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func assertJSONKeys(t *testing.T, value map[string]json.RawMessage, expected ...string) {
	t.Helper()
	actual := make([]string, 0, len(value))
	for key := range value {
		actual = append(actual, key)
	}
	sort.Strings(actual)
	sort.Strings(expected)
	if strings.Join(actual, ",") != strings.Join(expected, ",") {
		t.Fatalf("keys=%v want=%v body=%v", actual, expected, value)
	}
}

func metricsJSONObject(t *testing.T, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var value map[string]json.RawMessage
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func decodeJSONValue(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestPublicMetricsContractIsExactAndAggregateOnly(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	server, _, _ := publicMetricsServer(t, now, publicMetricsCapacity(now))
	recorder := publicMetricsRequest(t, server, http.MethodGet, "/api/v1/public/metrics", nil)
	if got := recorder.Header().Get("Cache-Control"); got != publicMetricsCacheControl {
		t.Fatalf("cache-control=%q", got)
	}
	if got := recorder.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("unexpected CORS origin %q", got)
	}
	value := publicMetricsBody(t, recorder)
	assertJSONKeys(t, value, "primary", "resources", "pressure_24h", "active_sessions", "observed_at", "observation_state", "stale_after_seconds")

	primary := metricsJSONObject(t, value["primary"])
	assertJSONKeys(t, primary, "level", "reason")
	if got := string(primary["level"]); got != `"available"` {
		t.Fatalf("primary level=%s", got)
	}
	if got := string(primary["reason"]); got != `"capacity"` {
		t.Fatalf("primary reason=%s", got)
	}

	resources := metricsJSONObject(t, value["resources"])
	assertJSONKeys(t, resources, "cpu", "memory", "swap", "disk")
	cpu := metricsJSONObject(t, resources["cpu"])
	assertJSONKeys(t, cpu, "virtual_total_vcpu", "virtual_used_vcpu", "physical_total_cores", "physical_used_cores")
	if got := decodeJSONValue(t, cpu["virtual_total_vcpu"]); got != float64(16) {
		t.Fatalf("virtual_total_vcpu=%v", got)
	}
	if got := decodeJSONValue(t, cpu["virtual_used_vcpu"]); got != 4.25 {
		t.Fatalf("virtual_used_vcpu=%v", got)
	}
	if got := decodeJSONValue(t, cpu["physical_total_cores"]); got != float64(12) {
		t.Fatalf("physical_total_cores=%v", got)
	}
	if got := decodeJSONValue(t, cpu["physical_used_cores"]); got != 3.5 {
		t.Fatalf("physical_used_cores=%v", got)
	}
	memory := metricsJSONObject(t, resources["memory"])
	assertJSONKeys(t, memory, "virtual_total_bytes", "virtual_used_bytes", "physical_total_bytes", "physical_used_bytes")
	if got := decodeJSONValue(t, memory["virtual_total_bytes"]); got != float64(68719476736) {
		t.Fatalf("virtual memory total=%v", got)
	}
	if got := decodeJSONValue(t, memory["virtual_used_bytes"]); got != float64(10737418240) {
		t.Fatalf("virtual memory used=%v", got)
	}
	if got := decodeJSONValue(t, memory["physical_total_bytes"]); got != float64(34359738368) {
		t.Fatalf("physical memory total=%v", got)
	}
	if got := decodeJSONValue(t, memory["physical_used_bytes"]); got != float64(17179869184) {
		t.Fatalf("physical memory used=%v", got)
	}
	swap := metricsJSONObject(t, resources["swap"])
	assertJSONKeys(t, swap, "total_bytes", "used_bytes")
	if got := decodeJSONValue(t, swap["total_bytes"]); got != float64(8589934592) {
		t.Fatalf("swap total=%v", got)
	}
	if got := decodeJSONValue(t, swap["used_bytes"]); got != float64(1073741824) {
		t.Fatalf("swap used=%v", got)
	}
	disk := metricsJSONObject(t, resources["disk"])
	assertJSONKeys(t, disk, "total_bytes", "used_bytes")
	if got := decodeJSONValue(t, disk["total_bytes"]); got != float64(536870912000) {
		t.Fatalf("disk total=%v", got)
	}
	if got := decodeJSONValue(t, disk["used_bytes"]); got != float64(53687091200) {
		t.Fatalf("disk used=%v", got)
	}
	if got := decodeJSONValue(t, value["active_sessions"]); got != float64(3) {
		t.Fatalf("active_sessions=%v", got)
	}
	if got := decodeJSONValue(t, value["observation_state"]); got != "available" {
		t.Fatalf("observation_state=%v", got)
	}
	if got := decodeJSONValue(t, value["stale_after_seconds"]); got != float64(90) {
		t.Fatalf("stale_after_seconds=%v", got)
	}
	if got := decodeJSONValue(t, value["observed_at"]); got != now.Add(-10*time.Second).Format(time.RFC3339Nano) {
		t.Fatalf("observed_at=%v", got)
	}

	var buckets []map[string]json.RawMessage
	if err := json.Unmarshal(value["pressure_24h"], &buckets); err != nil {
		t.Fatal(err)
	}
	if len(buckets) != publicmetrics.BucketCount {
		t.Fatalf("pressure buckets=%d", len(buckets))
	}
	for index, bucket := range buckets {
		assertJSONKeys(t, bucket, "hour", "level")
		wantHour := publicmetrics.Hour(now.Add(-time.Duration(publicmetrics.BucketCount-1-index) * time.Hour))
		if got := string(bucket["hour"]); got != `"`+wantHour+`"` {
			t.Fatalf("bucket %d hour=%s want=%s", index, got, wantHour)
		}
	}
	if got := string(buckets[len(buckets)-1]["level"]); got != `"low"` {
		t.Fatalf("current hour level=%s", got)
	}

	body := recorder.Body.String()
	for _, forbidden := range []string{`"issuer"`, `"subject"`, `"capabilities"`, `"task_id"`, `"session_id"`, `"instance_name"`, `"host"`, `"hostname"`, `"pid"`, `"error"`, `"path"`, `"cpuinfo"`, `"meminfo"`, `"swaps"`, `"ct_cpu"`, `"ct_memory"`, `"capacity_vcpu"`, `"capacity_bytes"`, `"current_bytes"`, `"usage_cores"`, `"inventory"`, `"labels"`} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("public metrics leaked %s: %s", forbidden, body)
		}
	}
}

func TestPublicMetricsPrimaryPriority(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		mutate func(map[string]any)
		level  string
		reason string
	}{
		{"available", func(map[string]any) {}, "available", "capacity"},
		{"admission not ready", func(metrics map[string]any) { metrics["admission_ready"] = false }, "blocked", "draining"},
		{"default admission not ready", func(metrics map[string]any) {
			metrics["default_admission"].(map[string]any)["ready"] = false
		}, "blocked", "draining"},
		{"draining", func(metrics map[string]any) { metrics["draining"] = true }, "blocked", "draining"},
		{"native unavailable", func(metrics map[string]any) { metrics["up"] = false }, "blocked", "draining"},
		{"memory pressure", func(metrics map[string]any) {
			metrics["ct_memory"].(map[string]any)["pressure"] = true
		}, "degraded", "memory_pressure"},
		{"memory pressure from resources", func(metrics map[string]any) {
			metrics["resources"].(map[string]any)["memory_pressure"] = true
		}, "degraded", "memory_pressure"},
		{"cpu some at threshold", func(metrics map[string]any) {
			metrics["ct_cpu"].(map[string]any)["pressure"].(map[string]any)["some"].(map[string]any)["avg10"] = float64(20)
		}, "degraded", "cpu_pressure"},
		{"cpu full above threshold", func(metrics map[string]any) {
			metrics["ct_cpu"].(map[string]any)["pressure"].(map[string]any)["full"].(map[string]any)["avg10"] = float64(25)
		}, "degraded", "cpu_pressure"},
		{"cpu pressure from resources", func(metrics map[string]any) {
			metrics["resources"].(map[string]any)["cpu_pressure"] = map[string]any{"some": map[string]any{"avg10": float64(25)}, "full": map[string]any{"avg10": float64(0)}}
		}, "degraded", "cpu_pressure"},
		{"cpu pressure with zero threshold", func(metrics map[string]any) {
			metrics["resources"].(map[string]any)["policy"].(map[string]any)["cpu_startup_pressure_full_avg10_percent"] = float64(0)
			metrics["ct_cpu"].(map[string]any)["startup_pressure"].(map[string]any)["threshold_full_avg10_percent"] = float64(0)
			metrics["ct_cpu"].(map[string]any)["pressure"].(map[string]any)["some"].(map[string]any)["avg10"] = float64(5)
		}, "degraded", "cpu_pressure"},
		{"remaining cpu below request", func(metrics map[string]any) {
			metrics["resources"].(map[string]any)["remaining"].(map[string]any)["cpu"] = int64(1)
		}, "degraded", "capacity"},
		{"remaining memory below request", func(metrics map[string]any) {
			metrics["resources"].(map[string]any)["remaining"].(map[string]any)["memory_mib"] = int64(1024)
		}, "degraded", "capacity"},
		{"remaining disk below request", func(metrics map[string]any) {
			metrics["resources"].(map[string]any)["remaining"].(map[string]any)["disk_gib"] = int64(10)
		}, "degraded", "capacity"},
		{"inconsistent observation", func(metrics map[string]any) { metrics["observation_consistent"] = false }, "unknown", "observation"},
		{"malformed admission", func(metrics map[string]any) { metrics["admission_ready"] = "yes" }, "unknown", "observation"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			capacity := publicMetricsCapacity(now)
			testCase.mutate(capacity)
			server, _, _ := publicMetricsServer(t, now, capacity)
			recorder := publicMetricsRequest(t, server, http.MethodGet, "/api/v1/public/metrics", nil)
			value := publicMetricsBody(t, recorder)
			primary := metricsJSONObject(t, value["primary"])
			if got := decodeJSONValue(t, primary["level"]); got != testCase.level {
				t.Fatalf("level=%v want=%s body=%s", got, testCase.level, recorder.Body.String())
			}
			if got := decodeJSONValue(t, primary["reason"]); got != testCase.reason {
				t.Fatalf("reason=%v want=%s body=%s", got, testCase.reason, recorder.Body.String())
			}
		})
	}
}

func TestPublicMetricsStaleAndMissingObservation(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	t.Run("stale", func(t *testing.T) {
		capacity := publicMetricsCapacity(now)
		capacity["observed_at"] = now.Add(-2 * time.Minute).Format(time.RFC3339Nano)
		server, _, _ := publicMetricsServer(t, now, capacity)
		recorder := publicMetricsRequest(t, server, http.MethodGet, "/api/v1/public/metrics", nil)
		value := publicMetricsBody(t, recorder)
		primary := metricsJSONObject(t, value["primary"])
		if got := decodeJSONValue(t, primary["level"]); got != "unknown" {
			t.Fatalf("level=%v", got)
		}
		if got := decodeJSONValue(t, primary["reason"]); got != "observation" {
			t.Fatalf("reason=%v", got)
		}
		if got := decodeJSONValue(t, value["observation_state"]); got != "stale" {
			t.Fatalf("observation_state=%v", got)
		}
		if got := decodeJSONValue(t, value["active_sessions"]); got != nil {
			t.Fatalf("active_sessions=%v", got)
		}
		if got := decodeJSONValue(t, value["observed_at"]); got != now.Add(-2*time.Minute).Format(time.RFC3339Nano) {
			t.Fatalf("observed_at=%v", got)
		}
		assertNullResources(t, value["resources"])
	})
	t.Run("missing", func(t *testing.T) {
		server, _, _ := publicMetricsServer(t, now, nil)
		recorder := publicMetricsRequest(t, server, http.MethodGet, "/api/v1/public/metrics", nil)
		value := publicMetricsBody(t, recorder)
		primary := metricsJSONObject(t, value["primary"])
		if got := decodeJSONValue(t, primary["level"]); got != "unknown" {
			t.Fatalf("level=%v", got)
		}
		if got := decodeJSONValue(t, primary["reason"]); got != "observation" {
			t.Fatalf("reason=%v", got)
		}
		if got := decodeJSONValue(t, value["observation_state"]); got != "unverified" {
			t.Fatalf("observation_state=%v", got)
		}
		if got := decodeJSONValue(t, value["active_sessions"]); got != nil {
			t.Fatalf("active_sessions=%v", got)
		}
		if got := decodeJSONValue(t, value["observed_at"]); got != nil {
			t.Fatalf("observed_at=%v", got)
		}
		assertNullResources(t, value["resources"])
	})
	t.Run("future", func(t *testing.T) {
		capacity := publicMetricsCapacity(now)
		capacity["observed_at"] = now.Add(time.Minute).Format(time.RFC3339Nano)
		server, _, _ := publicMetricsServer(t, now, capacity)
		recorder := publicMetricsRequest(t, server, http.MethodGet, "/api/v1/public/metrics", nil)
		value := publicMetricsBody(t, recorder)
		if got := decodeJSONValue(t, value["observation_state"]); got != "unverified" {
			t.Fatalf("observation_state=%v", got)
		}
		if got := decodeJSONValue(t, value["observed_at"]); got != nil {
			t.Fatalf("observed_at=%v", got)
		}
	})
}

func assertNullResources(t *testing.T, raw json.RawMessage) {
	t.Helper()
	var resources map[string]map[string]any
	if err := json.Unmarshal(raw, &resources); err != nil {
		t.Fatal(err)
	}
	fields := map[string][]string{
		"cpu":    {"virtual_total_vcpu", "virtual_used_vcpu", "physical_total_cores", "physical_used_cores"},
		"memory": {"virtual_total_bytes", "virtual_used_bytes", "physical_total_bytes", "physical_used_bytes"},
		"swap":   {"total_bytes", "used_bytes"},
		"disk":   {"total_bytes", "used_bytes"},
	}
	for group, names := range fields {
		for _, field := range names {
			if value, ok := resources[group][field]; ok && value != nil {
				t.Fatalf("%s.%s=%v want null", group, field, value)
			}
		}
	}
}

func TestPublicMetricsNullPreservation(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		mutate func(map[string]any)
		want   map[string]map[string]any
	}{
		{
			name: "missing resources keeps CT virtual values",
			mutate: func(metrics map[string]any) {
				delete(metrics, "resources")
			},
			want: map[string]map[string]any{
				"cpu":    {"virtual_total_vcpu": float64(16), "virtual_used_vcpu": 4.25},
				"memory": {"virtual_total_bytes": float64(68719476736), "virtual_used_bytes": float64(10737418240)},
				"disk":   {"total_bytes": nil, "used_bytes": nil},
			},
		},
		{
			name: "logical cpu limit does not change CT virtual CPU",
			mutate: func(metrics map[string]any) {
				metrics["resources"].(map[string]any)["limits"].(map[string]any)["cpu"] = int64(99)
			},
			want: map[string]map[string]any{
				"cpu":    {"virtual_total_vcpu": float64(16), "virtual_used_vcpu": 4.25},
				"memory": {"virtual_total_bytes": float64(68719476736), "virtual_used_bytes": float64(10737418240)},
				"disk":   {"total_bytes": float64(536870912000), "used_bytes": float64(53687091200)},
			},
		},
		{
			name: "missing logical cpu limit does not change CT virtual CPU",
			mutate: func(metrics map[string]any) {
				delete(metrics["resources"].(map[string]any)["limits"].(map[string]any), "cpu")
			},
			want: map[string]map[string]any{
				"cpu":    {"virtual_total_vcpu": float64(16), "virtual_used_vcpu": 4.25},
				"memory": {"virtual_total_bytes": float64(68719476736), "virtual_used_bytes": float64(10737418240)},
				"disk":   {"total_bytes": float64(536870912000), "used_bytes": float64(53687091200)},
			},
		},
		{
			name: "missing CT CPU capacity keeps total null",
			mutate: func(metrics map[string]any) {
				delete(metrics["ct_cpu"].(map[string]any), "capacity_vcpu")
			},
			want: map[string]map[string]any{
				"cpu":    {"virtual_total_vcpu": nil, "virtual_used_vcpu": 4.25},
				"memory": {"virtual_total_bytes": float64(68719476736), "virtual_used_bytes": float64(10737418240)},
				"disk":   {"total_bytes": float64(536870912000), "used_bytes": float64(53687091200)},
			},
		},
		{
			name: "missing CT CPU usage keeps used null",
			mutate: func(metrics map[string]any) {
				delete(metrics["ct_cpu"].(map[string]any), "usage_cores")
			},
			want: map[string]map[string]any{
				"cpu":    {"virtual_total_vcpu": float64(16), "virtual_used_vcpu": nil},
				"memory": {"virtual_total_bytes": float64(68719476736), "virtual_used_bytes": float64(10737418240)},
				"disk":   {"total_bytes": float64(536870912000), "used_bytes": float64(53687091200)},
			},
		},
		{
			name: "CT memory capacity is used",
			mutate: func(metrics map[string]any) {
				delete(metrics["resources"].(map[string]any)["limits"].(map[string]any), "memory_mib")
				metrics["ct_memory"].(map[string]any)["capacity_bytes"] = int64(2048)
			},
			want: map[string]map[string]any{
				"cpu":    {"virtual_total_vcpu": float64(16), "virtual_used_vcpu": 4.25},
				"memory": {"virtual_total_bytes": float64(2048), "virtual_used_bytes": float64(10737418240)},
				"disk":   {"total_bytes": float64(536870912000), "used_bytes": float64(53687091200)},
			},
		},
		{
			name: "missing CT memory capacity keeps total null",
			mutate: func(metrics map[string]any) {
				delete(metrics["ct_memory"].(map[string]any), "capacity_bytes")
			},
			want: map[string]map[string]any{
				"cpu":    {"virtual_total_vcpu": float64(16), "virtual_used_vcpu": 4.25},
				"memory": {"virtual_total_bytes": nil, "virtual_used_bytes": float64(10737418240)},
				"disk":   {"total_bytes": float64(536870912000), "used_bytes": float64(53687091200)},
			},
		},
		{
			name: "missing CT memory current keeps used null",
			mutate: func(metrics map[string]any) {
				delete(metrics["ct_memory"].(map[string]any), "current_bytes")
			},
			want: map[string]map[string]any{
				"cpu":    {"virtual_total_vcpu": float64(16), "virtual_used_vcpu": 4.25},
				"memory": {"virtual_total_bytes": float64(68719476736), "virtual_used_bytes": nil},
				"disk":   {"total_bytes": float64(536870912000), "used_bytes": float64(53687091200)},
			},
		},
		{
			name: "CT virtual values ignore resource limits and allocation",
			mutate: func(metrics map[string]any) {
				resources := metrics["resources"].(map[string]any)
				resources["limits"].(map[string]any)["cpu"] = int64(99)
				resources["limits"].(map[string]any)["memory_mib"] = int64(999999)
				resources["allocated"].(map[string]any)["cpu"] = int64(90)
				resources["allocated"].(map[string]any)["memory_mib"] = int64(900000)
				resources["reserved"].(map[string]any)["cpu"] = int64(9)
				resources["reserved"].(map[string]any)["memory_mib"] = int64(90000)
			},
			want: map[string]map[string]any{
				"cpu":    {"virtual_total_vcpu": float64(16), "virtual_used_vcpu": 4.25},
				"memory": {"virtual_total_bytes": float64(68719476736), "virtual_used_bytes": float64(10737418240)},
			},
		},
		{
			name: "verified physical disk fallback",
			mutate: func(metrics map[string]any) {
				delete(metrics["resources"].(map[string]any)["limits"].(map[string]any), "disk_gib")
				metrics["capacity"] = map[string]any{"verified": true, "total_bytes": int64(123456)}
			},
			want: map[string]map[string]any{
				"cpu":    {"virtual_total_vcpu": float64(16), "virtual_used_vcpu": 4.25},
				"memory": {"virtual_total_bytes": float64(68719476736), "virtual_used_bytes": float64(10737418240)},
				"disk":   {"total_bytes": float64(123456), "used_bytes": float64(53687091200)},
			},
		},
		{
			name: "unverified physical disk stays null",
			mutate: func(metrics map[string]any) {
				delete(metrics["resources"].(map[string]any)["limits"].(map[string]any), "disk_gib")
				metrics["capacity"] = map[string]any{"verified": false, "total_bytes": int64(123456)}
			},
			want: map[string]map[string]any{
				"cpu":    {"virtual_total_vcpu": float64(16), "virtual_used_vcpu": 4.25},
				"memory": {"virtual_total_bytes": float64(68719476736), "virtual_used_bytes": float64(10737418240)},
				"disk":   {"total_bytes": nil, "used_bytes": float64(53687091200)},
			},
		},
		{
			name: "missing allocation only affects disk usage",
			mutate: func(metrics map[string]any) {
				delete(metrics["resources"].(map[string]any), "allocated")
			},
			want: map[string]map[string]any{
				"cpu":    {"virtual_total_vcpu": float64(16), "virtual_used_vcpu": 4.25},
				"memory": {"virtual_total_bytes": float64(68719476736), "virtual_used_bytes": float64(10737418240)},
				"disk":   {"total_bytes": float64(536870912000), "used_bytes": nil},
			},
		},
		{
			name: "missing limits and capacities",
			mutate: func(metrics map[string]any) {
				resources := metrics["resources"].(map[string]any)
				delete(resources, "limits")
				delete(metrics["ct_cpu"].(map[string]any), "capacity_vcpu")
				delete(metrics["ct_memory"].(map[string]any), "capacity_bytes")
			},
			want: map[string]map[string]any{
				"cpu":    {"virtual_total_vcpu": nil, "virtual_used_vcpu": 4.25},
				"memory": {"virtual_total_bytes": nil, "virtual_used_bytes": float64(10737418240)},
				"disk":   {"total_bytes": nil, "used_bytes": float64(53687091200)},
			},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			capacity := publicMetricsCapacity(now)
			testCase.mutate(capacity)
			server, _, _ := publicMetricsServer(t, now, capacity)
			recorder := publicMetricsRequest(t, server, http.MethodGet, "/api/v1/public/metrics", nil)
			value := publicMetricsBody(t, recorder)
			var resources map[string]map[string]any
			if err := json.Unmarshal(value["resources"], &resources); err != nil {
				t.Fatal(err)
			}
			for group, fields := range testCase.want {
				for field, expected := range fields {
					if got := resources[group][field]; got != expected {
						t.Fatalf("%s.%s=%v want=%v body=%s", group, field, got, expected, recorder.Body.String())
					}
				}
			}
		})
	}
}

func TestPublicMetricsHostResourcePreservation(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	allPhysicalNull := map[string]map[string]any{
		"cpu":    {"physical_total_cores": nil, "physical_used_cores": nil},
		"memory": {"physical_total_bytes": nil, "physical_used_bytes": nil},
		"swap":   {"total_bytes": nil, "used_bytes": nil},
	}
	cases := []struct {
		name string
		host func(context.Context) (native.HostResources, error)
		want map[string]map[string]any
	}{
		{"host observation unavailable", nil, allPhysicalNull},
		{"host observation error", func(context.Context) (native.HostResources, error) {
			return native.HostResources{}, errors.New("host observation unavailable")
		}, allPhysicalNull},
		{"fractional physical CPU usage", func(context.Context) (native.HostResources, error) {
			return native.HostResources{CPUTotalCores: new(int64(8)), CPUUsedCores: new(float64(2.75))}, nil
		}, map[string]map[string]any{
			"cpu": {"physical_total_cores": float64(8), "physical_used_cores": 2.75},
		}},
		{"physical CPU usage without total stays null", func(context.Context) (native.HostResources, error) {
			return native.HostResources{CPUUsedCores: new(float64(2))}, nil
		}, map[string]map[string]any{
			"cpu": {"physical_total_cores": nil, "physical_used_cores": nil},
		}},
		{"zero swap stays null", func(context.Context) (native.HostResources, error) {
			return native.HostResources{SwapTotalBytes: new(int64(0)), SwapUsedBytes: new(int64(0))}, nil
		}, map[string]map[string]any{
			"swap": {"total_bytes": nil, "used_bytes": nil},
		}},
		{"zero swap usage with nonzero total is a number", func(context.Context) (native.HostResources, error) {
			return native.HostResources{SwapTotalBytes: new(int64(100)), SwapUsedBytes: new(int64(0))}, nil
		}, map[string]map[string]any{
			"swap": {"total_bytes": float64(100), "used_bytes": float64(0)},
		}},
		{"partial physical memory keeps usage null", func(context.Context) (native.HostResources, error) {
			return native.HostResources{MemoryTotalBytes: new(int64(100))}, nil
		}, map[string]map[string]any{
			"memory": {"physical_total_bytes": float64(100), "physical_used_bytes": nil},
		}},
		{"inconsistent physical memory usage stays null", func(context.Context) (native.HostResources, error) {
			return native.HostResources{MemoryTotalBytes: new(int64(100)), MemoryUsedBytes: new(int64(120))}, nil
		}, map[string]map[string]any{
			"memory": {"physical_total_bytes": float64(100), "physical_used_bytes": nil},
		}},
		{"negative host values stay null", func(context.Context) (native.HostResources, error) {
			return native.HostResources{
				CPUTotalCores: new(int64(-1)), CPUUsedCores: new(float64(-1)),
				MemoryTotalBytes: new(int64(-5)), MemoryUsedBytes: new(int64(-2)),
				SwapTotalBytes: new(int64(-3)), SwapUsedBytes: new(int64(-1)),
			}, nil
		}, allPhysicalNull},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			server, _, _ := publicMetricsServerWithHost(t, now, publicMetricsCapacity(now), testCase.host)
			recorder := publicMetricsRequest(t, server, http.MethodGet, "/api/v1/public/metrics", nil)
			value := publicMetricsBody(t, recorder)
			var resources map[string]map[string]any
			if err := json.Unmarshal(value["resources"], &resources); err != nil {
				t.Fatal(err)
			}
			for group, fields := range testCase.want {
				for field, expected := range fields {
					if got := resources[group][field]; got != expected {
						t.Fatalf("%s.%s=%v want=%v body=%s", group, field, got, expected, recorder.Body.String())
					}
				}
			}
		})
	}
}

func TestPublicMetricsPressureHistoryIsConsecutiveAndDurable(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	root := t.TempDir()
	storePath := filepath.Join(root, "state.sqlite3")
	snapshotDir := filepath.Join(root, "snapshots")
	store, err := state.OpenForTest(storePath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	levels := map[int]publicmetrics.Level{
		-23: publicmetrics.LevelLow,
		-22: publicmetrics.LevelElevated,
		-21: publicmetrics.LevelHigh,
	}
	for offset, level := range levels {
		if err := store.RecordPublicPressureHour(ctx, publicmetrics.Hour(now.Add(time.Duration(offset)*time.Hour)), level, now.Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RecordPublicPressureHour(ctx, publicmetrics.Hour(now.Add(-30*time.Hour)), publicmetrics.LevelHigh, now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	newServer := func() *UnifiedServer {
		store, err := state.OpenForTest(storePath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { store.Close() })
		cfg := testManagementConfig(t)
		managementService := management.New(store, management.Options{})
		authority, err := NewAuthority(AuthorityOptions{Config: cfg, Management: managementService, Store: store, ProductVersion: "test"})
		if err != nil {
			t.Fatal(err)
		}
		authority.Clock = func() time.Time { return now }
		authority.Snapshots = observe.NewSnapshotStore(snapshotDir)
		if _, err := authority.Snapshots.Read("capacity"); err != nil {
			if err := authority.Snapshots.Publish("capacity", publicMetricsCapacity(now)); err != nil {
				t.Fatal(err)
			}
		}
		server, err := NewUnifiedServer(UnifiedOptions{
			Config: cfg, Authority: authority, Store: store, Snapshots: authority.Snapshots,
			Assets: fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("index")}}, Clock: authority.Clock,
		})
		if err != nil {
			t.Fatal(err)
		}
		return server
	}

	check := func(server *UnifiedServer) {
		recorder := publicMetricsRequest(t, server, http.MethodGet, "/api/v1/public/metrics", nil)
		value := publicMetricsBody(t, recorder)
		var buckets []map[string]json.RawMessage
		if err := json.Unmarshal(value["pressure_24h"], &buckets); err != nil {
			t.Fatal(err)
		}
		if len(buckets) != publicmetrics.BucketCount {
			t.Fatalf("buckets=%d", len(buckets))
		}
		for index, bucket := range buckets {
			wantHour := publicmetrics.Hour(now.Add(-time.Duration(publicmetrics.BucketCount-1-index) * time.Hour))
			if got := decodeJSONValue(t, bucket["hour"]); got != wantHour {
				t.Fatalf("bucket %d hour=%v want=%s", index, got, wantHour)
			}
			wantLevel := publicmetrics.LevelUnknown
			for offset, level := range levels {
				if publicmetrics.Hour(now.Add(time.Duration(offset)*time.Hour)) == wantHour {
					wantLevel = level
				}
			}
			if wantHour == publicmetrics.Hour(now) {
				wantLevel = publicmetrics.LevelLow
			}
			if got := decodeJSONValue(t, bucket["level"]); got != string(wantLevel) {
				t.Fatalf("bucket %s level=%v want=%s", wantHour, got, wantLevel)
			}
		}
	}
	check(newServer())
	check(newServer())
}

func TestPublicMetricsCORSAndMethods(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	authority, store, cfg := testAuthority(t)
	authority.Clock = func() time.Time { return now }
	authority.Snapshots = observe.NewSnapshotStore(t.TempDir())
	if err := authority.Snapshots.Publish("capacity", publicMetricsCapacity(now)); err != nil {
		t.Fatal(err)
	}
	cfg.PublicMetricsOrigins = []string{"https://blog.example", "https://console.example"}
	server, err := NewUnifiedServer(UnifiedOptions{
		Config: cfg, Authority: authority, Store: store, Snapshots: authority.Snapshots,
		Assets: fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("index")}}, Clock: authority.Clock,
	})
	if err != nil {
		t.Fatal(err)
	}

	allowed := publicMetricsRequest(t, server, http.MethodGet, "/api/v1/public/metrics", map[string]string{"Origin": "https://blog.example"})
	if got := allowed.Header().Get("Access-Control-Allow-Origin"); got != "https://blog.example" {
		t.Fatalf("allowed origin=%q", got)
	}
	if got := allowed.Header().Get("Vary"); !strings.Contains(got, "Origin") {
		t.Fatalf("vary=%q", got)
	}
	console := publicMetricsRequest(t, server, http.MethodGet, "/api/v1/public/metrics", map[string]string{"Origin": "https://console.example"})
	if got := console.Header().Get("Access-Control-Allow-Origin"); got != "https://console.example" {
		t.Fatalf("second allowed origin=%q", got)
	}
	other := publicMetricsRequest(t, server, http.MethodGet, "/api/v1/public/metrics", map[string]string{"Origin": "https://evil.example"})
	if got := other.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("other origin=%q", got)
	}
	none := publicMetricsRequest(t, server, http.MethodGet, "/api/v1/public/metrics", nil)
	if got := none.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("no origin=%q", got)
	}
	status := publicMetricsRequest(t, server, http.MethodGet, "/api/v1/public/status", map[string]string{"Origin": "https://blog.example"})
	if got := status.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("status CORS=%q", got)
	}

	preflight := publicMetricsRequest(t, server, http.MethodOptions, "/api/v1/public/metrics", map[string]string{"Origin": "https://blog.example"})
	if preflight.Code != http.StatusNoContent {
		t.Fatalf("preflight status=%d", preflight.Code)
	}
	if got := preflight.Header().Get("Access-Control-Allow-Origin"); got != "https://blog.example" {
		t.Fatalf("preflight origin=%q", got)
	}
	if got := preflight.Header().Get("Access-Control-Allow-Methods"); !strings.Contains(got, "GET") {
		t.Fatalf("preflight methods=%q", got)
	}
	preflightOther := publicMetricsRequest(t, server, http.MethodOptions, "/api/v1/public/metrics", map[string]string{"Origin": "https://evil.example"})
	if preflightOther.Code != http.StatusNoContent {
		t.Fatalf("preflight other status=%d", preflightOther.Code)
	}
	if got := preflightOther.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("preflight other origin=%q", got)
	}

	method := publicMetricsRequest(t, server, http.MethodPost, "/api/v1/public/metrics", nil)
	if method.Code != http.StatusMethodNotAllowed {
		t.Fatalf("post status=%d body=%s", method.Code, method.Body.String())
	}
}

func TestPublicMetricsCORSDeprecatedOrigin(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	authority, store, cfg := testAuthority(t)
	authority.Clock = func() time.Time { return now }
	authority.Snapshots = observe.NewSnapshotStore(t.TempDir())
	if err := authority.Snapshots.Publish("capacity", publicMetricsCapacity(now)); err != nil {
		t.Fatal(err)
	}
	cfg.PublicMetricsOrigins = nil
	cfg.PublicMetricsOrigin = "https://blog.example"
	server, err := NewUnifiedServer(UnifiedOptions{
		Config: cfg, Authority: authority, Store: store, Snapshots: authority.Snapshots,
		Assets: fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("index")}}, Clock: authority.Clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	legacy := publicMetricsRequest(t, server, http.MethodGet, "/api/v1/public/metrics", map[string]string{"Origin": "https://blog.example"})
	if got := legacy.Header().Get("Access-Control-Allow-Origin"); got != "https://blog.example" {
		t.Fatalf("deprecated origin=%q", got)
	}
	cfg.PublicMetricsOrigins = []string{"https://console.example"}
	if got := cfg.PublicMetricsAllowedOrigins(); len(got) != 1 || got[0] != "https://console.example" {
		t.Fatalf("list must win over the deprecated value: %v", got)
	}
}

func TestPublicMetricsOriginValidation(t *testing.T) {
	cfg := testManagementConfig(t)
	cfg.PublicMetricsOrigins = []string{"https://blog.example", "https://console.example"}
	if err := cfg.Validate(false); err != nil {
		t.Fatal(err)
	}
	cfg.PublicMetricsOrigins = []string{"https://blog.example", "http://console.example"}
	if err := cfg.Validate(false); err == nil {
		t.Fatal("accepted a non-HTTPS public metrics origin")
	}
	cfg.PublicMetricsOrigins = []string{"https://console.example/path"}
	if err := cfg.Validate(false); err == nil {
		t.Fatal("accepted a public metrics origin with a path")
	}
	cfg.PublicMetricsOrigins = nil
	cfg.PublicMetricsOrigin = "http://blog.example"
	if err := cfg.Validate(false); err == nil {
		t.Fatal("accepted a non-HTTPS deprecated public metrics origin")
	}
}
