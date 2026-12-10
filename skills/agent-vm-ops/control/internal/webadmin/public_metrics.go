package webadmin

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"time"

	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/native"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/publicmetrics"
)

const publicMetricsCacheControl = "public, max-age=15, stale-while-revalidate=45"

const (
	publicHostResourcesCacheTTL = 15 * time.Second
	publicHostResourcesTimeout  = 2 * time.Second
)

const (
	publicMetricsLevelAvailable = "available"
	publicMetricsLevelDegraded  = "degraded"
	publicMetricsLevelBlocked   = "blocked"
	publicMetricsLevelUnknown   = "unknown"

	publicMetricsReasonCapacity       = "capacity"
	publicMetricsReasonCPUPressure    = "cpu_pressure"
	publicMetricsReasonMemoryPressure = "memory_pressure"
	publicMetricsReasonDraining       = "draining"
	publicMetricsReasonObservation    = "observation"
)

const (
	defaultRequestCPUVCPU   int64 = 2
	defaultRequestMemoryMiB int64 = 4096
	defaultRequestDiskGiB   int64 = 20
)

type publicMetricsResponse struct {
	Primary           publicMetricsPrimary          `json:"primary"`
	Resources         publicMetricsResources        `json:"resources"`
	Pressure24h       []publicMetricsPressureBucket `json:"pressure_24h"`
	ActiveSessions    any                           `json:"active_sessions"`
	ObservedAt        any                           `json:"observed_at"`
	ObservationState  string                        `json:"observation_state"`
	StaleAfterSeconds int                           `json:"stale_after_seconds"`
}

type publicMetricsPrimary struct {
	Level  string `json:"level"`
	Reason string `json:"reason"`
}

type publicMetricsResources struct {
	CPU    publicMetricsCPU    `json:"cpu"`
	Memory publicMetricsMemory `json:"memory"`
	Swap   publicMetricsBytes  `json:"swap"`
	Disk   publicMetricsBytes  `json:"disk"`
}

type publicMetricsCPU struct {
	VirtualTotalVCPU   any `json:"virtual_total_vcpu"`
	VirtualUsedVCPU    any `json:"virtual_used_vcpu"`
	PhysicalTotalCores any `json:"physical_total_cores"`
	PhysicalUsedCores  any `json:"physical_used_cores"`
}

type publicMetricsMemory struct {
	VirtualTotalBytes  any `json:"virtual_total_bytes"`
	VirtualUsedBytes   any `json:"virtual_used_bytes"`
	PhysicalTotalBytes any `json:"physical_total_bytes"`
	PhysicalUsedBytes  any `json:"physical_used_bytes"`
}

type publicMetricsBytes struct {
	TotalBytes any `json:"total_bytes"`
	UsedBytes  any `json:"used_bytes"`
}

type publicMetricsPressureBucket struct {
	Hour  string `json:"hour"`
	Level string `json:"level"`
}

func (authority *Authority) getPublicMetrics(writer http.ResponseWriter, request *http.Request) {
	if err := rejectUnknownQueryKeys(request.URL.Query(), map[string]bool{}); err != nil {
		writeProblem(writer, invalidRequest(err.Error()))
		return
	}
	now := authority.Clock().UTC()
	response := publicMetricsResponse{
		Primary:           publicMetricsPrimary{Level: publicMetricsLevelUnknown, Reason: publicMetricsReasonObservation},
		Resources:         nullPublicMetricsResources(),
		ActiveSessions:    nil,
		ObservedAt:        nil,
		ObservationState:  "unverified",
		StaleAfterSeconds: publicmetrics.StaleAfterSeconds,
	}
	metrics, err := authority.readPublicCapacityMetrics()
	if err != nil {
		response.Pressure24h = authority.publicPressureBuckets(request.Context(), now, nil, false)
	} else {
		fresh, unverified, observedAt := publicMetricsObservation(metrics, now)
		trustworthy := fresh && !unverified
		response.Primary = publicMetricsPrimaryFor(metrics, fresh, unverified)
		if trustworthy {
			hostCtx, cancel := context.WithTimeout(request.Context(), publicHostResourcesTimeout)
			response.Resources = publicMetricsResourcesFrom(metrics, authority.readPublicHostResources(hostCtx))
			cancel()
		}
		if fresh && validTaskStates(metrics["task_states"]) {
			response.ActiveSessions = int64Value(metricsMapValue(metrics, "task_states", "active"))
		}
		response.ObservationState = publicObservationStateFromMetrics(metrics, fresh, unverified)
		if !validTaskStates(metrics["task_states"]) {
			response.ObservationState = "unverified"
		}
		if observedAt != "" {
			response.ObservedAt = observedAt
		}
		response.Pressure24h = authority.publicPressureBuckets(request.Context(), now, metrics, trustworthy)
	}
	writer.Header().Set("Cache-Control", publicMetricsCacheControl)
	writeJSON(writer, http.StatusOK, response)
}

// RecordPublicPressureSample lets the scheduler persist one clock-hour sample
// without depending on a public request. Unknown samples are ignored by the
// ring and never replace a known level.
func (authority *Authority) RecordPublicPressureSample(ctx context.Context, capacity map[string]any) {
	if authority == nil || authority.Store == nil || capacity == nil {
		return
	}
	now := authority.Clock().UTC()
	fresh, unverified, _ := publicMetricsObservation(capacity, now)
	level := publicmetrics.Classify(capacity, fresh && !unverified)
	_ = authority.Store.RecordPublicPressureHour(ctx, publicmetrics.Hour(now), level, now.Format(time.RFC3339Nano))
}

func publicMetricsObservation(metrics map[string]any, now time.Time) (fresh, unverified bool, observedAt string) {
	observedAt = stringValue(metrics["observed_at"])
	parsed, err := time.Parse(time.RFC3339Nano, observedAt)
	if observedAt == "" || err != nil || parsed.After(now) {
		return false, true, ""
	}
	fresh, unverified = capacityObservationWithin(metrics, now, parsed, time.Duration(publicmetrics.StaleAfterSeconds)*time.Second)
	return fresh, unverified, observedAt
}

func publicMetricsPrimaryFor(metrics map[string]any, fresh, unverified bool) publicMetricsPrimary {
	unknown := publicMetricsPrimary{Level: publicMetricsLevelUnknown, Reason: publicMetricsReasonObservation}
	if !fresh || unverified {
		return unknown
	}
	ready, ok := metrics["admission_ready"].(bool)
	if !ok {
		return unknown
	}
	draining, ok := metrics["draining"].(bool)
	if !ok {
		return unknown
	}
	up, ok := metrics["up"].(bool)
	if !ok {
		return unknown
	}
	defaultAdmission, ok := metrics["default_admission"].(map[string]any)
	if !ok {
		return unknown
	}
	defaultReady, ok := defaultAdmission["ready"].(bool)
	if !ok {
		return unknown
	}
	if !ready || !defaultReady || draining || !up {
		return publicMetricsPrimary{Level: publicMetricsLevelBlocked, Reason: publicMetricsReasonDraining}
	}
	if publicmetrics.MemoryPressure(metrics) {
		return publicMetricsPrimary{Level: publicMetricsLevelDegraded, Reason: publicMetricsReasonMemoryPressure}
	}
	if publicmetrics.CPUAboveThreshold(metrics) {
		return publicMetricsPrimary{Level: publicMetricsLevelDegraded, Reason: publicMetricsReasonCPUPressure}
	}
	if publicMetricsRemainingBelowDefault(metrics) {
		return publicMetricsPrimary{Level: publicMetricsLevelDegraded, Reason: publicMetricsReasonCapacity}
	}
	return publicMetricsPrimary{Level: publicMetricsLevelAvailable, Reason: publicMetricsReasonCapacity}
}

func publicMetricsRemainingBelowDefault(metrics map[string]any) bool {
	remaining, ok := nestedNumber(metrics, "resources", "remaining").(map[string]any)
	if !ok {
		return false
	}
	requested, _ := nestedNumber(metrics, "default_admission", "requested").(map[string]any)
	for _, dimension := range []struct {
		key      string
		fallback int64
	}{
		{"cpu", defaultRequestCPUVCPU},
		{"memory_mib", defaultRequestMemoryMiB},
		{"disk_gib", defaultRequestDiskGiB},
	} {
		remainingValue, remainingOK := nonNegativeInt64(remaining[dimension.key])
		requestedValue, requestedOK := nonNegativeInt64(requested[dimension.key])
		if !requestedOK || requestedValue <= 0 {
			requestedValue = dimension.fallback
			requestedOK = true
		}
		if remainingOK && requestedOK && remainingValue < requestedValue {
			return true
		}
	}
	return false
}

func nullPublicMetricsResources() publicMetricsResources {
	return publicMetricsResources{
		CPU: publicMetricsCPU{
			VirtualTotalVCPU: nil, VirtualUsedVCPU: nil,
			PhysicalTotalCores: nil, PhysicalUsedCores: nil,
		},
		Memory: publicMetricsMemory{
			VirtualTotalBytes: nil, VirtualUsedBytes: nil,
			PhysicalTotalBytes: nil, PhysicalUsedBytes: nil,
		},
		Swap: publicMetricsBytes{TotalBytes: nil, UsedBytes: nil},
		Disk: publicMetricsBytes{TotalBytes: nil, UsedBytes: nil},
	}
}

func publicMetricsResourcesFrom(metrics map[string]any, host native.HostResources) publicMetricsResources {
	result := nullPublicMetricsResources()
	if metrics == nil {
		return result
	}
	resources, _ := metrics["resources"].(map[string]any)
	if resources == nil {
		resources = map[string]any{}
	}
	if total, ok := positiveInt64(nestedNumber(metrics, "ct_cpu", "capacity_vcpu")); ok {
		result.CPU.VirtualTotalVCPU = total
	}
	if used, ok := nonNegativeFloatValue(nestedNumber(metrics, "ct_cpu", "usage_cores")); ok {
		result.CPU.VirtualUsedVCPU = used
	}
	if total, ok := positiveInt64(nestedNumber(metrics, "ct_memory", "capacity_bytes")); ok {
		result.Memory.VirtualTotalBytes = total
	}
	if used, ok := nonNegativeInt64(nestedNumber(metrics, "ct_memory", "current_bytes")); ok {
		result.Memory.VirtualUsedBytes = used
	}
	if host.CPUTotalCores != nil && *host.CPUTotalCores > 0 {
		result.CPU.PhysicalTotalCores = *host.CPUTotalCores
		if host.CPUUsedCores != nil && *host.CPUUsedCores >= 0 && !math.IsNaN(*host.CPUUsedCores) && !math.IsInf(*host.CPUUsedCores, 0) {
			result.CPU.PhysicalUsedCores = *host.CPUUsedCores
		}
	}
	if host.MemoryTotalBytes != nil && *host.MemoryTotalBytes > 0 {
		result.Memory.PhysicalTotalBytes = *host.MemoryTotalBytes
		if host.MemoryUsedBytes != nil && *host.MemoryUsedBytes >= 0 && *host.MemoryUsedBytes <= *host.MemoryTotalBytes {
			result.Memory.PhysicalUsedBytes = *host.MemoryUsedBytes
		}
	}
	if host.SwapTotalBytes != nil && *host.SwapTotalBytes > 0 {
		result.Swap.TotalBytes = *host.SwapTotalBytes
		if host.SwapUsedBytes != nil && *host.SwapUsedBytes >= 0 && *host.SwapUsedBytes <= *host.SwapTotalBytes {
			result.Swap.UsedBytes = *host.SwapUsedBytes
		}
	}
	// Disk remains the logical admission view committed in the public contract;
	// the contract has no physical disk fields.
	if total, ok := positiveInt64(nestedNumber(resources, "limits", "disk_gib")); ok {
		if bytes, ok := multiplyInt64(total, bytesPerGiB); ok {
			result.Disk.TotalBytes = bytes
		}
	} else if verified, _ := nestedNumber(metrics, "capacity", "verified").(bool); verified {
		if capacity, ok := positiveInt64(nestedNumber(metrics, "capacity", "total_bytes")); ok {
			result.Disk.TotalBytes = capacity
		}
	}
	if used, ok := allocatedPlusReserved(resources, "disk_gib"); ok {
		if bytes, ok := multiplyInt64(used, bytesPerGiB); ok {
			result.Disk.UsedBytes = bytes
		}
	}
	return result
}

func allocatedPlusReserved(resources map[string]any, key string) (int64, bool) {
	allocated, allocatedOK := nonNegativeInt64(nestedNumber(resources, "allocated", key))
	reserved, reservedOK := nonNegativeInt64(nestedNumber(resources, "reserved", key))
	if !allocatedOK || !reservedOK {
		return 0, false
	}
	return addInt64(allocated, reserved)
}

func positiveInt64(value any) (int64, bool) {
	parsed, ok := nonNegativeInt64(value)
	return parsed, ok && parsed > 0
}

func nonNegativeFloatValue(value any) (float64, bool) {
	var parsed float64
	switch typed := value.(type) {
	case int:
		parsed = float64(typed)
	case int64:
		parsed = float64(typed)
	case float64:
		parsed = typed
	case *float64:
		if typed == nil {
			return 0, false
		}
		parsed = *typed
	case json.Number:
		value, err := typed.Float64()
		if err != nil {
			return 0, false
		}
		parsed = value
	default:
		return 0, false
	}
	if math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed < 0 {
		return 0, false
	}
	return parsed, true
}

func multiplyInt64(value, multiplier int64) (int64, bool) {
	if value < 0 || multiplier < 0 || (value != 0 && multiplier > math.MaxInt64/value) {
		return 0, false
	}
	return value * multiplier, true
}

func addInt64(left, right int64) (int64, bool) {
	if left < 0 || right < 0 || left > math.MaxInt64-right {
		return 0, false
	}
	return left + right, true
}

// readPublicHostResources caches the host observation briefly so a public
// request does not sample host CPU twice on every call. A failed observation is
// cached as an all-null value, never as zero capacity.
func (authority *Authority) readPublicHostResources(ctx context.Context) native.HostResources {
	if authority == nil || authority.HostResources == nil {
		return native.HostResources{}
	}
	now := authority.Clock().UTC()
	authority.hostResourcesMu.Lock()
	defer authority.hostResourcesMu.Unlock()
	if authority.hostResourcesOK && now.Sub(authority.hostResourcesAt) >= 0 && now.Sub(authority.hostResourcesAt) < publicHostResourcesCacheTTL {
		return authority.hostResourcesValue
	}
	value, err := authority.HostResources(ctx)
	authority.hostResourcesAt = now
	authority.hostResourcesOK = true
	if err != nil {
		authority.hostResourcesValue = native.HostResources{}
		return authority.hostResourcesValue
	}
	authority.hostResourcesValue = value
	return value
}

func (authority *Authority) publicPressureBuckets(ctx context.Context, now time.Time, metrics map[string]any, trustworthy bool) []publicMetricsPressureBucket {
	windowStart := now.Add(-time.Duration(publicmetrics.BucketCount-1) * time.Hour)
	history := map[string]publicmetrics.Level{}
	if authority.Store != nil {
		if stored, err := authority.Store.PublicPressureHours(ctx, publicmetrics.Hour(windowStart)); err == nil {
			history = stored
		}
	}
	if trustworthy && metrics != nil && authority.Store != nil {
		hour := publicmetrics.Hour(now)
		level := publicmetrics.Classify(metrics, true)
		if level != publicmetrics.LevelUnknown && history[hour].Rank() < level.Rank() {
			if err := authority.Store.RecordPublicPressureHour(ctx, hour, level, now.Format(time.RFC3339Nano)); err == nil {
				history[hour] = level
			}
		}
	}
	buckets := make([]publicMetricsPressureBucket, 0, publicmetrics.BucketCount)
	for offset := -(publicmetrics.BucketCount - 1); offset <= 0; offset++ {
		hour := publicmetrics.Hour(now.Add(time.Duration(offset) * time.Hour))
		level := publicmetrics.LevelUnknown
		if stored, ok := history[hour]; ok && stored.Valid() {
			level = stored
		}
		buckets = append(buckets, publicMetricsPressureBucket{Hour: hour, Level: string(level)})
	}
	return buckets
}
