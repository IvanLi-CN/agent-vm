// Package publicmetrics owns the aggregate-only public metrics policy. It is
// deliberately independent of the management API so the durable pressure ring
// and the anonymous response share one level vocabulary.
package publicmetrics

import (
	"encoding/json"
	"math"
	"time"
)

const (
	// StaleAfterSeconds is the public metrics freshness bound. The existing
	// public status keeps its own 60 second bound.
	StaleAfterSeconds = 90
	// BucketCount is the number of consecutive clock-hour buckets returned by
	// the public metrics endpoint.
	BucketCount = 24
	// HourLayout is the UTC clock-hour representation used by the ring.
	HourLayout = "2006-01-02T15:00:00Z"
)

// Level is one hourly pressure classification. Unknown is used for missing or
// unverifiable samples and never replaces a known level for the same hour.
type Level string

const (
	LevelUnknown  Level = "unknown"
	LevelLow      Level = "low"
	LevelElevated Level = "elevated"
	LevelHigh     Level = "high"
)

// Valid reports whether the level belongs to the public contract.
func (level Level) Valid() bool {
	switch level {
	case LevelUnknown, LevelLow, LevelElevated, LevelHigh:
		return true
	default:
		return false
	}
}

// Rank orders levels so a ring update keeps the highest pressure observed in
// one hour. Unknown ranks below every known level.
func (level Level) Rank() int {
	switch level {
	case LevelLow:
		return 1
	case LevelElevated:
		return 2
	case LevelHigh:
		return 3
	default:
		return 0
	}
}

// ParseLevel converts a stored value into a known level.
func ParseLevel(value string) (Level, bool) {
	level := Level(value)
	return level, level.Valid()
}

// Hour returns the UTC clock-hour key for a timestamp.
func Hour(value time.Time) string {
	return value.UTC().Truncate(time.Hour).Format(HourLayout)
}

// ValidHour reports whether a value is a canonical UTC clock-hour key.
func ValidHour(value string) bool {
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return false
	}
	return parsed.UTC().Format(HourLayout) == value
}

// Classify derives one hourly level from the service's own capacity snapshot.
// A snapshot that is stale, unverified or inconsistent is unknown. Missing CPU
// or memory pressure evidence is also unknown rather than low, so an outage is
// never rendered as a healthy hour.
func Classify(metrics map[string]any, trustworthy bool) Level {
	if !trustworthy || metrics == nil {
		return LevelUnknown
	}
	memoryPressure, memoryOK := memoryPressureValue(metrics)
	some, someOK, full, fullOK := cpuPressureValues(metrics)
	threshold, thresholdOK := pressureThreshold(metrics)
	if !memoryOK || !someOK || !fullOK || !thresholdOK {
		return LevelUnknown
	}
	if memoryPressure {
		return LevelHigh
	}
	if threshold > 0 && (some >= threshold || full >= threshold) {
		return LevelHigh
	}
	if threshold == 0 && (some > 0 || full > 0) {
		return LevelHigh
	}
	if some > 0 || full > 0 {
		return LevelElevated
	}
	return LevelLow
}

// MemoryPressure reports a verified memory pressure flag. A missing flag is
// not pressure; callers that need proof of a healthy hour use Classify.
func MemoryPressure(metrics map[string]any) bool {
	value, ok := memoryPressureValue(metrics)
	return ok && value
}

// CPUAboveThreshold reports whether some or full CPU PSI avg10 has reached a
// positive configured startup threshold. A zero threshold only fires on
// positive pressure so an idle system is not marked degraded.
func CPUAboveThreshold(metrics map[string]any) bool {
	some, someOK, full, fullOK := cpuPressureValues(metrics)
	threshold, ok := pressureThreshold(metrics)
	if !ok || (!someOK && !fullOK) {
		return false
	}
	if threshold <= 0 {
		return (someOK && some > 0) || (fullOK && full > 0)
	}
	return (someOK && some >= threshold) || (fullOK && full >= threshold)
}

func memoryPressureValue(metrics map[string]any) (bool, bool) {
	ctMemory, ctOK := nestedBool(metrics, "ct_memory", "pressure")
	resources, resourcesOK := nestedBool(metrics, "resources", "memory_pressure")
	if !ctOK && !resourcesOK {
		return false, false
	}
	return (ctOK && ctMemory) || (resourcesOK && resources), true
}

func cpuPressureValues(metrics map[string]any) (some float64, someOK bool, full float64, fullOK bool) {
	some, someOK = pressureAvg(metrics, "some")
	full, fullOK = pressureAvg(metrics, "full")
	return some, someOK, full, fullOK
}

func pressureAvg(metrics map[string]any, scope string) (float64, bool) {
	ctValue, ctOK := nonNegativeFloat(nestedValue(metrics, "ct_cpu", "pressure", scope, "avg10"))
	resourcesValue, resourcesOK := nonNegativeFloat(nestedValue(metrics, "resources", "cpu_pressure", scope, "avg10"))
	if ctOK && resourcesOK {
		if resourcesValue > ctValue {
			return resourcesValue, true
		}
		return ctValue, true
	}
	if ctOK {
		return ctValue, true
	}
	return resourcesValue, resourcesOK
}

func pressureThreshold(metrics map[string]any) (float64, bool) {
	policy, policyOK := nonNegativeFloat(nestedValue(metrics, "resources", "policy", "cpu_startup_pressure_full_avg10_percent"))
	startup, startupOK := nonNegativeFloat(nestedValue(metrics, "ct_cpu", "startup_pressure", "threshold_full_avg10_percent"))
	policyOK = policyOK && policy <= 100
	startupOK = startupOK && startup <= 100
	if policyOK && startupOK {
		if startup > policy {
			return startup, true
		}
		return policy, true
	}
	if policyOK {
		return policy, true
	}
	if startupOK {
		return startup, true
	}
	return 0, false
}

func nestedBool(root map[string]any, keys ...string) (bool, bool) {
	value, ok := nestedValue(root, keys...).(bool)
	return value, ok
}

func nestedValue(root map[string]any, keys ...string) any {
	var current any = root
	for _, key := range keys {
		object, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = object[key]
	}
	return current
}

func nonNegativeFloat(value any) (float64, bool) {
	var parsed float64
	switch typed := value.(type) {
	case int:
		parsed = float64(typed)
	case int64:
		parsed = float64(typed)
	case float64:
		parsed = typed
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
