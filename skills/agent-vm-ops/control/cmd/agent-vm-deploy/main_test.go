package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallRequiresAllExplicitInputs(t *testing.T) {
	for _, args := range [][]string{{"install"}, {"install", "--apply"}, {"install", "--config", "/tmp/config", "--bundle", "/tmp/product"}} {
		if err := run(args); err == nil || !strings.Contains(err.Error(), "requires --config") {
			t.Fatalf("incomplete install accepted: %v", err)
		}
	}
}

func TestUpdateRequiresReleaseIdentity(t *testing.T) {
	for _, args := range [][]string{{"update"}, {"update", "--version", "1.4.22"}, {"update", "--source-revision", strings.Repeat("a", 40)}} {
		if err := run(args); err == nil || !strings.Contains(err.Error(), "update requires") {
			t.Fatalf("incomplete update accepted: %v", err)
		}
	}
}

func TestServeDispatchAndLazyCLI(t *testing.T) {
	if err := run([]string{"version"}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"serve", "--config", t.TempDir() + "/missing.json"}); err == nil || !strings.Contains(err.Error(), "deployd config missing") {
		t.Fatalf("serve dispatch = %v", err)
	}
	if err := run([]string{"status", "--socket", t.TempDir() + "/missing.sock", "--timeout", "1"}); err == nil || strings.Contains(err.Error(), "deployd config missing") {
		t.Fatalf("CLI started daemon resources: %v", err)
	}
}

func TestSummarizeRecoveryPointsCountsEligible(t *testing.T) {
	summary := summarizeRecoveryPoints(3, []bool{true, false, false})
	if summary["count"] != 3 || summary["eligible"] != 1 || summary["next_action"] != "agent-vm-deploy prune-recovery-points" {
		t.Fatalf("summary = %+v", summary)
	}
	empty := summarizeRecoveryPoints(0, nil)
	if empty["count"] != 0 || empty["budget"] != recoveryPointBudgetHint || empty["next_action"] != nil {
		t.Fatalf("empty summary = %+v", empty)
	}
	if _, ok := empty["next_action"]; ok {
		t.Fatal("empty summary advertises a prune action")
	}
}

// stagedDeployBinary writes a file whose bytes carry the version string a
// deploy binary self-reports, so the status computation can be exercised
// without building a release binary.
func stagedDeployBinary(t *testing.T, name, reported string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n# "+reported+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// The maintenance status must compare the release being deployed with the
// installed stable binary. Comparing this process instead always reported
// "current": the documented update entrypoint is that same stable file, so the
// resident deployd stayed a release behind without ever prompting the two
// documented host steps.
func TestMaintenanceStatusComparesTheStagedReleaseWithTheInstalledBinary(t *testing.T) {
	payload := []byte(`{"value":{"target_slot":"green"}}`)
	candidate := stagedDeployBinary(t, "candidate", "agent-vm-deploy/1.30.0")
	installed := stagedDeployBinary(t, "installed", "agent-vm-deploy/1.29.0")

	status := maintenanceStatus(payload, candidate, installed)
	if status["maintenance_binary"] != "pending" {
		t.Fatalf("maintenance_binary = %v, want pending", status["maintenance_binary"])
	}
	if action, _ := status["next_action"].(string); action == "" || action == "none" {
		t.Fatalf("pending maintenance reported next_action %v", status["next_action"])
	}
	if status["maintenance_binary_version"] != "agent-vm-deploy/1.29.0" {
		t.Fatalf("maintenance_binary_version = %v", status["maintenance_binary_version"])
	}
	if status["slot_binary_version"] != "agent-vm-deploy/1.30.0" {
		t.Fatalf("slot_binary_version = %v", status["slot_binary_version"])
	}
	if status["deployed_slot"] != "green" {
		t.Fatalf("deployed_slot = %v", status["deployed_slot"])
	}
	for _, key := range []string{"maintenance_binary", "next_action", "deployed_slot", "slot_binary_version", "recovery_points", "service_accounts_modified"} {
		if _, ok := status[key]; !ok {
			t.Fatalf("status line dropped key %q: %+v", key, status)
		}
	}

	// Identical bytes in two different files are the same release, so only a
	// real byte comparison can report current here; comparing paths or versions
	// would still say pending.
	identical := stagedDeployBinary(t, "identical", "agent-vm-deploy/1.30.0")
	current := maintenanceStatus(payload, candidate, identical)
	if current["maintenance_binary"] != "current" || current["next_action"] != "none" {
		t.Fatalf("identical release = %+v", current)
	}

	// The proof is the bytes, not the self-reported version: a resident binary
	// that reports the same version but was rebuilt is still stale.
	rebuilt := stagedDeployBinary(t, "rebuilt", "agent-vm-deploy/1.30.0 rebuilt")
	if stale := maintenanceStatus(payload, candidate, rebuilt); stale["maintenance_binary"] != "pending" {
		t.Fatalf("same version, different bytes = %+v", stale)
	}

	// A payload without a target slot names no deployment.
	if maintenanceStatus([]byte(`{"value":{}}`), candidate, installed) != nil {
		t.Fatal("payload without a target slot produced a status line")
	}

	// An unreadable candidate cannot prove the stable binary is installed, so
	// the operator keeps being prompted instead of reading a silent "current".
	absent := maintenanceStatus(payload, filepath.Join(t.TempDir(), "missing"), installed)
	if absent["maintenance_binary"] != "pending" {
		t.Fatalf("missing candidate = %+v", absent)
	}

	// A host without an installed stable binary cannot be current either; the
	// comparison reports an absent file rather than failing.
	uninstalled := maintenanceStatus(payload, candidate, filepath.Join(t.TempDir(), "absent"))
	if uninstalled["maintenance_binary"] != "pending" {
		t.Fatalf("missing installed binary = %+v", uninstalled)
	}
}
