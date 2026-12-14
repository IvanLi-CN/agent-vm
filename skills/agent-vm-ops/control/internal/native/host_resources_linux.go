//go:build linux

package native

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var hostCPUSampleInterval = 100 * time.Millisecond

// readHostResources runs only on the host observation daemon, never inside a
// managed CT. Every unreadable source stays nil so the public response can
// preserve null instead of exposing container-limited or guessed values.
func readHostResources(ctx context.Context) (HostResources, error) {
	var result HostResources
	if total, err := hostPhysicalCPUCores(); err == nil {
		result.CPUTotalCores = &total
	}
	result.MemoryTotalBytes, result.MemoryUsedBytes, result.SwapTotalBytes, result.SwapUsedBytes = hostMemoryResources()
	if result.CPUTotalCores != nil {
		if used, err := hostCPUUsedCoresFromProc(ctx, *result.CPUTotalCores); err == nil {
			result.CPUUsedCores = used
		}
	}
	return result, nil
}

func hostPhysicalCPUCores() (int64, error) {
	if raw, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		if total, err := parsePhysicalCPUCores(string(raw)); err == nil {
			return total, nil
		}
	}
	return sysfsPhysicalCPUCores()
}

func sysfsPhysicalCPUCores() (int64, error) {
	directories, err := filepath.Glob("/sys/devices/system/cpu/cpu[0-9]*/topology")
	if err != nil || len(directories) == 0 {
		return 0, errors.New("physical CPU topology is unavailable")
	}
	seen := map[string]struct{}{}
	for _, directory := range directories {
		packageID, packageErr := os.ReadFile(filepath.Join(directory, "physical_package_id"))
		coreID, coreErr := os.ReadFile(filepath.Join(directory, "core_id"))
		if packageErr != nil || coreErr != nil {
			continue
		}
		packageValue := strings.TrimSpace(string(packageID))
		coreValue := strings.TrimSpace(string(coreID))
		if _, err := strconv.ParseInt(packageValue, 10, 64); err != nil {
			continue
		}
		if _, err := strconv.ParseInt(coreValue, 10, 64); err != nil {
			continue
		}
		seen[packageValue+"\x00"+coreValue] = struct{}{}
	}
	if len(seen) == 0 {
		return 0, errors.New("physical CPU topology is unavailable")
	}
	return int64(len(seen)), nil
}

func hostMemoryResources() (memoryTotal, memoryUsed, swapTotal, swapUsed *int64) {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return nil, nil, nil, nil
	}
	return parseHostMemInfo(string(raw))
}

func hostCPUUsedCoresFromProc(ctx context.Context, totalCores int64) (*float64, error) {
	first, err := readHostCPUStat()
	if err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(hostCPUSampleInterval):
	}
	second, err := readHostCPUStat()
	if err != nil {
		return nil, err
	}
	return hostCPUUsedCores(totalCores, first, second)
}

func readHostCPUStat() (hostCPUStat, error) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return hostCPUStat{}, err
	}
	return parseHostCPUStat(string(raw))
}
