package lifecycle

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/config"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/native"
)

// TestIncusVerificationReclaimIntegration proves the reclaim path on real
// Incus: a verification instance created by this plane survives an omitted
// cleanup, stays attributable through its marker, and is removed by one sweep.
// It must run in an explicitly authorized Incus operations environment with a
// project that holds no unrelated workloads.
func TestIncusVerificationReclaimIntegration(t *testing.T) {
	project := os.Getenv("AGENT_VM_TEST_INCUS_PROJECT")
	if project == "" {
		t.Skip("set AGENT_VM_TEST_INCUS_PROJECT for authorized Incus validation")
	}
	pool, profile := os.Getenv("AGENT_VM_TEST_INCUS_POOL"), os.Getenv("AGENT_VM_TEST_INCUS_PROFILE")
	fingerprints := os.Getenv("AGENT_VM_TEST_IMAGE_FINGERPRINTS")
	if pool == "" || profile == "" || fingerprints == "" {
		t.Fatal("explicit AGENT_VM_TEST_INCUS_POOL, AGENT_VM_TEST_INCUS_PROFILE and AGENT_VM_TEST_IMAGE_FINGERPRINTS are required")
	}
	fingerprint := strings.Split(fingerprints, ",")[0]
	client := native.NewIncusClient(native.NewRunner(), project, native.ClientOptions{Pool: pool, Profile: profile})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := "agent-vm-image-check-" + hex.EncodeToString(suffix[:])
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		if err := client.Delete(cleanupCtx, name); err != nil && !native.IsInstanceGone(err, name) {
			t.Errorf("verification cleanup: %v", err)
		}
	})

	if err := client.InitVerification(ctx, fingerprint, name); err != nil {
		t.Fatal(err)
	}
	instance, err := client.Config(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	settings, ok := instance["config"].(map[string]any)
	if !ok || settings["user.agent-vm.image-check"] != fingerprint {
		t.Fatalf("verification instance carries no ownership marker: %#v", instance["config"])
	}
	if instance["ephemeral"] != true {
		t.Fatalf("verification instance is not ephemeral: %#v", instance["ephemeral"])
	}

	// This instance was never deleted: it is the leftover a failed deferred
	// cleanup would have produced.
	leaked, err := client.ScanVerificationInstances(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if findCandidate(leaked, name) == nil {
		t.Fatalf("the leftover is not attributable: %#v", leaked)
	}

	cfg := config.Defaults()
	cfg.Project = project
	service := New(nil, cfg, Options{Guest: client, LockDir: t.TempDir()})
	// The sweep refuses instances younger than its minimum age, so advance the
	// clock instead of waiting fifteen minutes.
	if reclaimed := service.sweepVerificationInstances(ctx, time.Now().UTC().Add(verificationSweepMinAge)); reclaimed != 1 {
		t.Fatalf("reclaimed = %d, want 1", reclaimed)
	}

	after, err := client.ScanVerificationInstances(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if findCandidate(after, name) != nil {
		t.Fatalf("the leftover survived the sweep: %#v", after)
	}
}

func findCandidate(scan native.VerificationScan, name string) *native.VerificationInstance {
	for index := range scan.Candidates {
		if scan.Candidates[index].Name == name {
			return &scan.Candidates[index]
		}
	}
	return nil
}
