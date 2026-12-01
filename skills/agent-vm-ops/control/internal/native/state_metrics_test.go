package native

import (
	"encoding/json"
	"testing"
)

func TestParseStateMetricsReadsBoundedRuntimeValues(t *testing.T) {
	value := map[string]any{
		"status": "Running",
		"cpu":    map[string]any{"usage": float64(1_500_000_000)},
		"memory": map[string]any{"usage": float64(1_073_741_824), "usage_peak": float64(2_147_483_648)},
		"disk":   map[string]any{"root": map[string]any{"usage": float64(5_368_709_120)}},
		"network": map[string]any{
			"eth0": map[string]any{"counters": map[string]any{"bytes_received": float64(100), "bytes_sent": float64(50)}},
			"eth1": map[string]any{"counters": map[string]any{"bytes_received": float64(25), "bytes_sent": float64(10)}},
			"lo":   map[string]any{"counters": map[string]any{"bytes_received": float64(1000), "bytes_sent": float64(500)}},
		},
		"processes": float64(17),
	}
	parsed, err := ParseStateMetrics(value)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Status != "Running" {
		t.Fatalf("status = %q", parsed.Status)
	}
	for name, got := range map[string]*int64{
		"cpu":      parsed.CPUUsageNS,
		"memory":   parsed.MemoryUsageBytes,
		"peak":     parsed.MemoryPeakBytes,
		"disk":     parsed.DiskRootUsageBytes,
		"received": parsed.NetworkReceivedBytes,
		"sent":     parsed.NetworkSentBytes,
		"process":  parsed.ProcessCount,
	} {
		if got == nil {
			t.Fatalf("%s value is missing", name)
		}
	}
	if *parsed.NetworkReceivedBytes != 125 || *parsed.NetworkSentBytes != 60 {
		t.Fatalf("network totals = %d/%d", *parsed.NetworkReceivedBytes, *parsed.NetworkSentBytes)
	}
}

func TestParseStateMetricsKeepsMissingValuesNil(t *testing.T) {
	parsed, err := ParseStateMetrics(map[string]any{"status": "Stopped"})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.CPUUsageNS != nil || parsed.MemoryUsageBytes != nil || parsed.MemoryPeakBytes != nil || parsed.DiskRootUsageBytes != nil || parsed.NetworkReceivedBytes != nil || parsed.NetworkSentBytes != nil || parsed.ProcessCount != nil {
		t.Fatalf("missing values were materialized: %#v", parsed)
	}
}

func TestParseStateMetricsRejectsMalformedState(t *testing.T) {
	for name, value := range map[string]map[string]any{
		"missing-status": {},
		"empty-status":   {"status": ""},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseStateMetrics(value); err == nil {
				t.Fatal("malformed state was accepted")
			}
		})
	}
}

func TestParseStateMetricsKeepsInvalidNegativeValueNil(t *testing.T) {
	parsed, err := ParseStateMetrics(map[string]any{"status": "Running", "cpu": map[string]any{"usage": float64(-1)}})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.CPUUsageNS != nil {
		t.Fatalf("negative CPU usage was accepted: %d", *parsed.CPUUsageNS)
	}
}

func TestParseStateMetricsAcceptsJSONNumbers(t *testing.T) {
	var value map[string]any
	if err := json.Unmarshal([]byte(`{"status":"Running","cpu":{"usage":42},"memory":{"usage":7,"usage_peak":9},"processes":3}`), &value); err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseStateMetrics(value)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.CPUUsageNS == nil || *parsed.CPUUsageNS != 42 || parsed.ProcessCount == nil || *parsed.ProcessCount != 3 {
		t.Fatalf("parsed values = %#v", parsed)
	}
}
