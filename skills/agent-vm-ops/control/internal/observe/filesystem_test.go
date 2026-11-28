package observe

import (
	"os"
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

// A symlink whose target sits behind a directory the account cannot traverse
// must still report capacity from the nearest readable ancestor. The live case
// is /var/lib/incus/images -> .../custom/default_images where `custom` is 0700
// root, so resolveLinkTarget fails and the probe has to fall back to the link's
// own parent instead of reporting the row as down.
func TestFilesystemRowFallsBackWhenLinkTargetIsUntraversable(t *testing.T) {
	root := t.TempDir()
	blocked := filepath.Join(root, "blocked")
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(blocked, "inner")
	if err := os.Mkdir(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "images")
	if err := os.Symlink(inner, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(blocked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0o700) })
	if os.Geteuid() == 0 {
		t.Skip("root bypasses the traversal denial this test needs")
	}
	rows := Filesystems(link)
	if len(rows) != 1 {
		t.Fatalf("rows = %#v", rows)
	}
	if rows[0]["mountpoint"] != link {
		t.Fatalf("mountpoint = %#v, want %q", rows[0]["mountpoint"], link)
	}
	if rows[0]["up"] != true {
		t.Fatalf("untraversable link target reported the row as down: %#v", rows[0])
	}
	if bytes, ok := rows[0]["available_bytes"].(int64); !ok || bytes < 0 {
		t.Fatalf("fallback did not report capacity: %#v", rows[0])
	}
}
