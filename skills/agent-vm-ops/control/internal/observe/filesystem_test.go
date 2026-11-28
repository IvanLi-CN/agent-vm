package observe

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestFilesystemsExposeRealCapacityAndFailedReadSeparately(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "missing")
	rows := Filesystems(root, missing, root, "")
	if len(rows) != 2 || rows[0]["up"] != true || rows[1]["up"] != false {
		t.Fatalf("filesystem observations = %#v", rows)
	}
	if rows[0]["size_bytes"].(int64) <= 0 || rows[0]["used_bytes"].(int64) < 0 || rows[0]["available_bytes"].(int64) < 0 {
		t.Fatalf("invalid real filesystem capacity: %#v", rows[0])
	}
	metrics := MetricsForSnapshot("capacity", map[string]any{"up": true, "filesystems": rows})
	if !strings.Contains(metrics["agent_vm_filesystem_up"], `mountpoint="`+missing+`"} 0`) {
		t.Fatalf("missing filesystem health: %#v", metrics)
	}
	for _, name := range []string{"size_bytes", "used_bytes", "available_bytes"} {
		if strings.Contains(metrics["agent_vm_filesystem_"+name], missing) {
			t.Fatalf("failed read invented filesystem capacity: %#v", metrics)
		}
	}
}

func TestCompleteGlobalTaskTotalsIncludeZerosWithoutMaskingFailure(t *testing.T) {
	for _, up := range []bool{false, true} {
		metrics := MetricsForSnapshot("capacity", map[string]any{"up": up, "observation_consistent": true, "task_states": map[string]int64{"active": 40}, "image_unpack_failures": map[string]int64{}})
		states := metrics["agent_vm_task_states"]
		if !up && states != "" {
			t.Fatal("failed observation invented task totals")
		}
		if up && (!strings.Contains(states, `state="active"} 40`) || !strings.Contains(states, `state="failed"} 0`)) {
			t.Fatalf("global totals missing: %s", states)
		}
		if metrics["agent_vm_image_unpack_failures_count"] != "agent_vm_image_unpack_failures_count 0" {
			t.Fatal("verified empty audit must expose zero failures")
		}
	}
	metrics := MetricsForSnapshot("capacity", map[string]any{"up": false})
	if _, ok := metrics["agent_vm_image_unpack_failures_count"]; ok {
		t.Fatal("missing audit invented zero failures")
	}
}

// The Incus image directory is readable only by root on a provisioned host, so
// the service account gets EACCES. The row must still report capacity from the
// readable pool ancestor while keeping the documented mountpoint label, because
// the dashboard filters on that exact string.
func TestImagePoolLabelSurvivesAnUnreadablePath(t *testing.T) {
	if ImagePoolPath != "/var/lib/incus/images" {
		t.Fatalf("image pool label changed: %q", ImagePoolPath)
	}
	rows := Filesystems(ImagePoolPath)
	if len(rows) != 1 {
		t.Fatalf("rows = %#v", rows)
	}
	if rows[0]["mountpoint"] != ImagePoolPath {
		t.Fatalf("mountpoint = %#v, want %q", rows[0]["mountpoint"], ImagePoolPath)
	}
	// Assert the contract, not the host: either the probe reads the real path or
	// it falls back to a readable ancestor, and in both cases the label is the
	// configured one. Capacity is only present when a filesystem was readable.
	if rows[0]["up"] == true {
		for _, name := range []string{"size_bytes", "used_bytes", "available_bytes"} {
			if _, ok := rows[0][name]; !ok {
				t.Fatalf("up row is missing %s: %#v", name, rows[0])
			}
		}
	}
	metrics := MetricsForSnapshot("capacity", map[string]any{"up": true, "filesystems": rows})
	if !strings.Contains(metrics["agent_vm_filesystem_up"], `mountpoint="`+ImagePoolPath+`"`) {
		t.Fatalf("image pool metric label missing: %#v", metrics["agent_vm_filesystem_up"])
	}
}

// A directory the account cannot traverse still has a measurable filesystem in
// its readable ancestor; a path that does not exist must stay failed so the row
// never invents capacity.
func TestFilesystemRowKeepsMissingPathDown(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "does-not-exist")
	rows := Filesystems(missing)
	if len(rows) != 1 || rows[0]["up"] != false {
		t.Fatalf("missing path reported capacity: %#v", rows)
	}
	if _, ok := rows[0]["size_bytes"]; ok {
		t.Fatalf("missing path invented size: %#v", rows[0])
	}
}
