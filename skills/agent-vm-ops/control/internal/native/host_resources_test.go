package native

import (
	"math"
	"testing"
)

func TestParsePhysicalCPUCoresCountsUniquePhysicalCores(t *testing.T) {
	text := `processor : 0
physical id : 0
core id : 0

processor : 1
physical id : 0
core id : 0

processor : 2
physical id : 0
core id : 1

processor : 3
physical id : 1
core id : 0
`
	total, err := parsePhysicalCPUCores(text)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 {
		t.Fatalf("physical cores=%d want=3", total)
	}
}

func TestParsePhysicalCPUCoresRejectsLogicalOnlyTopology(t *testing.T) {
	if _, err := parsePhysicalCPUCores("processor : 0\nprocessor : 1\n"); err == nil {
		t.Fatal("accepted a logical-only CPU topology")
	}
}

func TestParsePhysicalCPUCoresRejectsIncompleteTopology(t *testing.T) {
	text := `processor : 0
physical id : 0
core id : 0

processor : 1
`
	if _, err := parsePhysicalCPUCores(text); err == nil {
		t.Fatal("accepted an incomplete physical CPU topology")
	}
}

func TestParseHostMemInfo(t *testing.T) {
	memoryTotal, memoryUsed, swapTotal, swapUsed := parseHostMemInfo(`MemTotal:       16384000 kB
MemAvailable:    8192000 kB
SwapTotal:       2048000 kB
SwapFree:        1024000 kB
`)
	if memoryTotal == nil || *memoryTotal != 16384000*1024 {
		t.Fatalf("memory total=%v", memoryTotal)
	}
	if memoryUsed == nil || *memoryUsed != (16384000-8192000)*1024 {
		t.Fatalf("memory used=%v", memoryUsed)
	}
	if swapTotal == nil || *swapTotal != 2048000*1024 {
		t.Fatalf("swap total=%v", swapTotal)
	}
	if swapUsed == nil || *swapUsed != 1024000*1024 {
		t.Fatalf("swap used=%v", swapUsed)
	}
}

func TestParseHostMemInfoNoSwap(t *testing.T) {
	memoryTotal, memoryUsed, swapTotal, swapUsed := parseHostMemInfo(`MemTotal:       16384000 kB
MemAvailable:    8192000 kB
SwapTotal:             0 kB
SwapFree:              0 kB
`)
	if memoryTotal == nil || memoryUsed == nil {
		t.Fatalf("memory total/used=%v/%v", memoryTotal, memoryUsed)
	}
	if swapTotal != nil || swapUsed != nil {
		t.Fatalf("zero swap was reported as total/used=%v/%v", swapTotal, swapUsed)
	}
}

func TestParseHostMemInfoMissingAvailableKeepsMemoryUsageNull(t *testing.T) {
	memoryTotal, memoryUsed, _, _ := parseHostMemInfo(`MemTotal:       16384000 kB
SwapTotal:             0 kB
SwapFree:              0 kB
`)
	if memoryTotal == nil || *memoryTotal != 16384000*1024 {
		t.Fatalf("memory total=%v", memoryTotal)
	}
	if memoryUsed != nil {
		t.Fatalf("memory used=%v want null", memoryUsed)
	}
}

func TestParseHostMemInfoRejectsMalformedValues(t *testing.T) {
	memoryTotal, memoryUsed, swapTotal, swapUsed := parseHostMemInfo(`MemTotal:       not-a-number kB
MemAvailable:   also-bad kB
SwapTotal:      bad kB
SwapFree:       worse kB
`)
	if memoryTotal != nil || memoryUsed != nil || swapTotal != nil || swapUsed != nil {
		t.Fatalf("malformed meminfo produced values: %v %v %v %v", memoryTotal, memoryUsed, swapTotal, swapUsed)
	}
}

func TestParseHostCPUStatAndFractionalUsage(t *testing.T) {
	first, err := parseHostCPUStat("cpu  100 0 100 800 0 0 0 0 0 0\ncpu0 50 0 50 400 0 0 0 0 0 0\n")
	if err != nil {
		t.Fatal(err)
	}
	if first.busy != 200 || first.total != 1000 {
		t.Fatalf("first sample=%+v", first)
	}
	second, err := parseHostCPUStat("cpu  200 0 200 1600 0 0 0 0 0 0\n")
	if err != nil {
		t.Fatal(err)
	}
	used, err := hostCPUUsedCores(4, first, second)
	if err != nil {
		t.Fatal(err)
	}
	if used == nil || math.Abs(*used-0.8) > 1e-9 {
		t.Fatalf("used cores=%v want=0.8", used)
	}
}

func TestHostCPUUsedCoresRejectsStalledCounters(t *testing.T) {
	sample := hostCPUStat{busy: 10, total: 100}
	if _, err := hostCPUUsedCores(4, sample, sample); err == nil {
		t.Fatal("accepted stalled CPU counters")
	}
}

func TestHostResourcesValidate(t *testing.T) {
	valid := HostResources{
		CPUTotalCores:    new(int64(8)),
		CPUUsedCores:     new(float64(2.5)),
		MemoryTotalBytes: new(int64(1024)),
		MemoryUsedBytes:  new(int64(512)),
		SwapTotalBytes:   new(int64(256)),
		SwapUsedBytes:    new(int64(0)),
	}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	negative := valid
	negative.CPUTotalCores = new(int64(-1))
	if err := negative.Validate(); err == nil {
		t.Fatal("accepted a negative CPU total")
	}
	inconsistent := valid
	inconsistent.MemoryUsedBytes = new(int64(2048))
	if err := inconsistent.Validate(); err == nil {
		t.Fatal("accepted memory usage above total")
	}
	orphanSwap := valid
	orphanSwap.SwapTotalBytes = nil
	if err := orphanSwap.Validate(); err == nil {
		t.Fatal("accepted swap usage without a total")
	}
}

func TestHostObservationRequestAcceptsHostResources(t *testing.T) {
	request := HostObservationRequest{Slot: "blue", Operation: "host-resources"}
	if err := request.Validate(); err != nil {
		t.Fatal(err)
	}
}
