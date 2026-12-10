package native

import (
	"errors"
	"math"
	"strconv"
	"strings"
)

// HostResources is a verified host-level observation. Pointer fields are null
// when the host daemon could not read the corresponding /proc source; they are
// never synthesized from container limits or zero defaults.
type HostResources struct {
	CPUTotalCores    *int64   `json:"cpu_total_cores"`
	CPUUsedCores     *float64 `json:"cpu_used_cores"`
	MemoryTotalBytes *int64   `json:"memory_total_bytes"`
	MemoryUsedBytes  *int64   `json:"memory_used_bytes"`
	SwapTotalBytes   *int64   `json:"swap_total_bytes"`
	SwapUsedBytes    *int64   `json:"swap_used_bytes"`
}

// Validate rejects negative or internally inconsistent host observations. It
// does not require every field: a host may expose memory but not CPU topology.
func (resources HostResources) Validate() error {
	if resources.CPUTotalCores != nil && *resources.CPUTotalCores <= 0 {
		return errors.New("invalid host CPU total")
	}
	if resources.CPUUsedCores != nil {
		if math.IsNaN(*resources.CPUUsedCores) || math.IsInf(*resources.CPUUsedCores, 0) || *resources.CPUUsedCores < 0 {
			return errors.New("invalid host CPU usage")
		}
	}
	for _, value := range []*int64{resources.MemoryTotalBytes, resources.MemoryUsedBytes, resources.SwapTotalBytes, resources.SwapUsedBytes} {
		if value != nil && *value < 0 {
			return errors.New("invalid host byte count")
		}
	}
	if resources.MemoryTotalBytes != nil && *resources.MemoryTotalBytes == 0 {
		return errors.New("invalid host memory total")
	}
	if resources.MemoryTotalBytes != nil && resources.MemoryUsedBytes != nil && *resources.MemoryUsedBytes > *resources.MemoryTotalBytes {
		return errors.New("host memory usage exceeds total")
	}
	if resources.SwapTotalBytes == nil && resources.SwapUsedBytes != nil {
		return errors.New("host swap usage without total")
	}
	if resources.SwapTotalBytes != nil && resources.SwapUsedBytes != nil && *resources.SwapUsedBytes > *resources.SwapTotalBytes {
		return errors.New("host swap usage exceeds total")
	}
	return nil
}

type hostCPUStat struct {
	busy  uint64
	total uint64
}

// parsePhysicalCPUCores counts unique (physical package, core) pairs. Counting
// logical processors or container-visible CPUs would overstate physical cores.
func parsePhysicalCPUCores(text string) (int64, error) {
	seen := map[string]struct{}{}
	packageID, coreID := "", ""
	processors, mapped := 0, 0
	started := false
	flush := func() {
		if !started {
			return
		}
		processors++
		if packageID != "" && coreID != "" {
			mapped++
			seen[packageID+"\x00"+coreID] = struct{}{}
		}
		started = false
		packageID, coreID = "", ""
	}
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			flush()
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		switch strings.TrimSpace(parts[0]) {
		case "processor":
			flush()
			started = true
		case "physical id":
			packageID = strings.TrimSpace(parts[1])
		case "core id":
			coreID = strings.TrimSpace(parts[1])
		}
	}
	flush()
	if processors == 0 || mapped != processors || len(seen) == 0 {
		return 0, errors.New("physical CPU topology is unavailable")
	}
	return int64(len(seen)), nil
}

// parseHostMemInfo reads MemTotal, MemAvailable, SwapTotal and SwapFree. A
// missing or malformed source leaves the dependent fields nil. Swap with a zero
// or missing total is reported as no swap, not as zero usage.
func parseHostMemInfo(text string) (memoryTotal, memoryUsed, swapTotal, swapUsed *int64) {
	values := map[string]int64{}
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[2] != "kB" {
			continue
		}
		value, ok := parseMemInfoBytes(fields[1])
		if !ok {
			continue
		}
		values[strings.TrimSuffix(fields[0], ":")] = value
	}
	if total, ok := values["MemTotal"]; ok && total > 0 {
		memoryTotal = &total
		if available, ok := values["MemAvailable"]; ok && available >= 0 && available <= total {
			used := total - available
			memoryUsed = &used
		}
	}
	if total, ok := values["SwapTotal"]; ok && total > 0 {
		if free, ok := values["SwapFree"]; ok && free >= 0 && free <= total {
			swapTotal = &total
			used := total - free
			swapUsed = &used
		}
	}
	return memoryTotal, memoryUsed, swapTotal, swapUsed
}

func parseMemInfoBytes(raw string) (int64, bool) {
	value, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 63)
	if err != nil || value > math.MaxInt64/1024 {
		return 0, false
	}
	return int64(value) * 1024, true
}

// parseHostCPUStat reads the aggregate /proc/stat "cpu" line. Guest time is
// already included in user/nice, so only the first eight counters are summed.
func parseHostCPUStat(text string) (hostCPUStat, error) {
	for _, raw := range strings.Split(text, "\n") {
		fields := strings.Fields(raw)
		if len(fields) == 0 || fields[0] != "cpu" {
			continue
		}
		if len(fields) < 5 {
			return hostCPUStat{}, errors.New("aggregate CPU line is incomplete")
		}
		values := make([]uint64, 0, 8)
		for _, field := range fields[1:] {
			value, err := strconv.ParseUint(field, 10, 64)
			if err != nil {
				return hostCPUStat{}, errors.New("aggregate CPU line is invalid")
			}
			values = append(values, value)
			if len(values) == 8 {
				break
			}
		}
		var total uint64
		for _, value := range values {
			if total > ^uint64(0)-value {
				return hostCPUStat{}, errors.New("aggregate CPU counters overflow")
			}
			total += value
		}
		idle := values[3]
		var iowait uint64
		if len(values) > 4 {
			iowait = values[4]
		}
		if idle > total || iowait > total-idle {
			return hostCPUStat{}, errors.New("aggregate CPU counters are inconsistent")
		}
		return hostCPUStat{busy: total - idle - iowait, total: total}, nil
	}
	return hostCPUStat{}, errors.New("aggregate CPU line is missing")
}

// hostCPUUsedCores converts a two-sample busy ratio into fractional physical
// cores. A zero-length or backwards sample is unverifiable and returns nil.
func hostCPUUsedCores(totalCores int64, first, second hostCPUStat) (*float64, error) {
	if totalCores <= 0 {
		return nil, errors.New("physical CPU total is unavailable")
	}
	if second.total < first.total || second.busy < first.busy {
		return nil, errors.New("CPU counters moved backwards")
	}
	deltaTotal := second.total - first.total
	deltaBusy := second.busy - first.busy
	if deltaTotal == 0 {
		return nil, errors.New("CPU counters did not advance")
	}
	if deltaBusy > deltaTotal {
		return nil, errors.New("CPU busy counters exceed total")
	}
	used := float64(totalCores) * float64(deltaBusy) / float64(deltaTotal)
	if math.IsNaN(used) || math.IsInf(used, 0) || used < 0 {
		return nil, errors.New("CPU usage is invalid")
	}
	if used > float64(totalCores) {
		used = float64(totalCores)
	}
	return &used, nil
}
