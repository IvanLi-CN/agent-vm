package native

import (
	"errors"
	"math"
	"strings"
)

// StateMetrics is the bounded subset of Incus instance state used by the
// management console. Missing values remain nil so callers never turn an
// unobserved metric into zero.
type StateMetrics struct {
	Status               string
	CPUUsageNS           *int64
	MemoryUsageBytes     *int64
	MemoryPeakBytes      *int64
	DiskRootUsageBytes   *int64
	NetworkReceivedBytes *int64
	NetworkSentBytes     *int64
	ProcessCount         *int64
}

func ParseStateMetrics(value map[string]any) (StateMetrics, error) {
	status, ok := value["status"].(string)
	if !ok || strings.TrimSpace(status) == "" {
		return StateMetrics{}, errors.New("incus status is missing")
	}
	result := StateMetrics{Status: status}
	if cpu := nestedMap(value, "cpu"); cpu != nil {
		if parsed, ok := nonNegativeInteger(cpu["usage"]); ok {
			result.CPUUsageNS = &parsed
		}
	}
	if memory := nestedMap(value, "memory"); memory != nil {
		if parsed, ok := nonNegativeInteger(memory["usage"]); ok {
			result.MemoryUsageBytes = &parsed
		}
		if parsed, ok := nonNegativeInteger(memory["usage_peak"]); ok {
			result.MemoryPeakBytes = &parsed
		}
	}
	if disk := nestedMap(value, "disk"); disk != nil {
		if root := nestedMap(disk, "root"); root != nil {
			if parsed, ok := nonNegativeInteger(root["usage"]); ok {
				result.DiskRootUsageBytes = &parsed
			}
		}
	}
	if network := nestedMap(value, "network"); network != nil {
		var received, sent int64
		var hasReceived, hasSent bool
		for name, raw := range network {
			if strings.EqualFold(name, "lo") {
				continue
			}
			device, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			counters := nestedMap(device, "counters")
			if counters == nil {
				continue
			}
			if parsed, ok := nonNegativeInteger(counters["bytes_received"]); ok {
				if received > math.MaxInt64-parsed {
					return StateMetrics{}, errors.New("incus network counters exceed supported range")
				}
				received += parsed
				hasReceived = true
			}
			if parsed, ok := nonNegativeInteger(counters["bytes_sent"]); ok {
				if sent > math.MaxInt64-parsed {
					return StateMetrics{}, errors.New("incus network counters exceed supported range")
				}
				sent += parsed
				hasSent = true
			}
		}
		if hasReceived {
			result.NetworkReceivedBytes = &received
		}
		if hasSent {
			result.NetworkSentBytes = &sent
		}
	}
	if parsed, ok := nonNegativeInteger(value["processes"]); ok {
		result.ProcessCount = &parsed
	}
	return result, nil
}

func nonNegativeInteger(value any) (int64, bool) {
	parsed, ok := integerValue(value)
	return parsed, ok && parsed >= 0
}
