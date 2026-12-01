package lifecycle

import (
	"context"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/native"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/protocol"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/state"
)

const (
	observationStaleAfterSeconds = 30
	observationNativeTimeout     = 2 * time.Second
	observationSampleTTL         = time.Minute
)

type observationCPUSample struct {
	generation int64
	usageNS    int64
	at         time.Time
}

// ObserveVM returns a point-in-time, bounded native observation for one task.
// It never substitutes zero for a missing metric and never turns a native
// failure into a healthy value.
func (s *Service) ObserveVM(ctx context.Context, taskID string) (map[string]any, error) {
	task, err := s.Store.GetTask(ctx, map[string]any{"task_id": taskID})
	if err != nil {
		return nil, s.sqliteError(err)
	}
	if task == nil {
		return nil, protocol.NewError("not_found", "the requested VM was not found", nil)
	}
	now := s.Clock().UTC()
	result := baseVMObservation(task)
	if task.State == stateAbsent {
		return markVMObservationMissing(result, now), nil
	}
	if s.Guest == nil {
		return result, nil
	}
	ownershipCtx, cancelOwnership := context.WithTimeout(ctx, observationNativeTimeout)
	_, ownershipErr := s.verifyOwnership(ownershipCtx, task)
	cancelOwnership()
	if ownershipErr != nil {
		control := protocol.AsError(ownershipErr)
		if detail, ok := control.Detail.(map[string]any); ok && detail["native_missing"] == true {
			return markVMObservationMissing(result, now), nil
		}
		return markVMObservationFailed(result, "ownership_unverified"), nil
	}
	statusCtx, cancelStatus := context.WithTimeout(ctx, observationNativeTimeout)
	status, statusErr := s.Guest.Status(statusCtx, task.InstanceName)
	cancelStatus()
	if statusErr != nil {
		if native.IsNotFound(statusErr, task.InstanceName, s.Config.Project) {
			return markVMObservationMissing(result, now), nil
		}
		return markVMObservationFailed(result, "native_unavailable"), nil
	}
	parsed, parseErr := native.ParseStateMetrics(status)
	if parseErr != nil {
		return markVMObservationFailed(result, "state_unverified"), nil
	}
	observedAt := s.Clock().UTC()
	observedAtValue := observedAt.Format(time.RFC3339Nano)
	nativeState := normalizeNativeState(parsed.Status)
	result["observation_state"] = "available"
	result["observed_at"] = observedAtValue
	result["native_state"] = nativeState
	result["safe_code"] = nil
	switch nativeState {
	case "running":
		result["guest_available"] = effective(task, observedAt)
	case "unknown", "transitional":
		result["guest_available"] = nil
	default:
		result["guest_available"] = false
	}
	metrics := emptyVMObservationMetrics()
	if parsed.MemoryUsageBytes != nil {
		metrics["memory_used_bytes"] = observedVMBytes(*parsed.MemoryUsageBytes, observedAtValue)
	}
	if parsed.MemoryPeakBytes != nil {
		metrics["memory_peak_bytes"] = observedVMBytes(*parsed.MemoryPeakBytes, observedAtValue)
	}
	if parsed.DiskRootUsageBytes != nil {
		metrics["disk_used_bytes"] = observedVMBytes(*parsed.DiskRootUsageBytes, observedAtValue)
	}
	if parsed.NetworkReceivedBytes != nil {
		metrics["network_received_bytes"] = observedVMBytes(*parsed.NetworkReceivedBytes, observedAtValue)
	}
	if parsed.NetworkSentBytes != nil {
		metrics["network_sent_bytes"] = observedVMBytes(*parsed.NetworkSentBytes, observedAtValue)
	}
	if parsed.ProcessCount != nil {
		metrics["process_count"] = observedVMNumber(*parsed.ProcessCount, observedAtValue)
	}
	if parsed.CPUUsageNS != nil && nativeState == "running" {
		if percent, ok := s.observeCPUPercent(task, observedAt, *parsed.CPUUsageNS); ok {
			metrics["cpu_usage_percent"] = observedVMNumber(percent, observedAtValue)
		}
	}
	result["metrics"] = metrics
	return result, nil
}

func baseVMObservation(task *state.Task) map[string]any {
	return map[string]any{
		"task_id":             task.TaskID,
		"generation":          strconv.FormatInt(task.Generation, 10),
		"observation_state":   "unverified",
		"observed_at":         nil,
		"stale_after_seconds": observationStaleAfterSeconds,
		"native_state":        "unknown",
		"guest_available":     nil,
		"safe_code":           "native_unverified",
		"metrics":             emptyVMObservationMetrics(),
	}
}

func emptyVMObservationMetrics() map[string]any {
	return map[string]any{
		"cpu_usage_percent":      unverifiedVMNumber(),
		"memory_used_bytes":      unverifiedVMBytes(),
		"memory_peak_bytes":      unverifiedVMBytes(),
		"disk_used_bytes":        unverifiedVMBytes(),
		"network_received_bytes": unverifiedVMBytes(),
		"network_sent_bytes":     unverifiedVMBytes(),
		"process_count":          unverifiedVMNumber(),
	}
}

func unverifiedVMNumber() map[string]any {
	return map[string]any{"state": "unverified", "value": nil, "observed_at": nil}
}

func unverifiedVMBytes() map[string]any {
	return map[string]any{"state": "unverified", "value_bytes": nil, "observed_at": nil}
}

func observedVMNumber(value any, observedAt string) map[string]any {
	return map[string]any{"state": "available", "value": value, "observed_at": observedAt}
}

func observedVMBytes(value int64, observedAt string) map[string]any {
	return map[string]any{"state": "available", "value_bytes": strconv.FormatInt(value, 10), "observed_at": observedAt}
}

func markVMObservationMissing(result map[string]any, now time.Time) map[string]any {
	result["observation_state"] = "missing"
	result["observed_at"] = now.Format(time.RFC3339Nano)
	result["native_state"] = "absent"
	result["guest_available"] = false
	result["safe_code"] = "native_missing"
	return result
}

func markVMObservationFailed(result map[string]any, code string) map[string]any {
	result["observation_state"] = "failed"
	result["safe_code"] = code
	return result
}

func normalizeNativeState(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running":
		return "running"
	case "stopped":
		return "stopped"
	case "starting", "stopping", "stopping...":
		return "transitional"
	default:
		return "unknown"
	}
}

func (s *Service) observeCPUPercent(task *state.Task, now time.Time, usageNS int64) (float64, bool) {
	s.observationMu.Lock()
	defer s.observationMu.Unlock()
	if s.observationSamples == nil {
		s.observationSamples = make(map[string]observationCPUSample)
	}
	next := observationCPUSample{generation: task.Generation, usageNS: usageNS, at: now}
	previous, ok := s.observationSamples[task.TaskID]
	if !ok || previous.generation != task.Generation || !now.After(previous.at) || now.Sub(previous.at) > observationSampleTTL {
		s.observationSamples[task.TaskID] = next
		s.pruneObservationSamples(now)
		return 0, false
	}
	elapsed := now.Sub(previous.at)
	if elapsed < time.Second {
		// Keep the earlier baseline so a later poll measures a real interval
		// instead of continually resetting it below the one-second floor.
		return 0, false
	}
	resources, err := decodeResourceMap(task.ResourcesJSON, "task resources", false)
	if err != nil || resources["cpu"] <= 0 {
		return 0, false
	}
	delta := usageNS - previous.usageNS
	if delta < 0 {
		s.observationSamples[task.TaskID] = next
		s.pruneObservationSamples(now)
		return 0, false
	}
	percent := float64(delta) / float64(elapsed.Nanoseconds()) / float64(resources["cpu"]) * 100
	if math.IsNaN(percent) || math.IsInf(percent, 0) || percent < 0 {
		s.observationSamples[task.TaskID] = next
		s.pruneObservationSamples(now)
		return 0, false
	}
	s.observationSamples[task.TaskID] = next
	s.pruneObservationSamples(now)
	return math.Round(percent*10) / 10, true
}

func (s *Service) pruneObservationSamples(now time.Time) {
	if len(s.observationSamples) <= 256 {
		return
	}
	for candidate, sample := range s.observationSamples {
		if now.Sub(sample.at) > 2*observationSampleTTL {
			delete(s.observationSamples, candidate)
		}
	}
}
