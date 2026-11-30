package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"testing"
	"time"

	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/config"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/native"
)

type sweepGuest struct {
	*startupGuest
	scan        native.VerificationScan
	scanErr     error
	deleteErr   map[string]error
	deleted     []string
	deleteCalls int
}

func (guest *sweepGuest) ScanVerificationInstances(context.Context) (native.VerificationScan, error) {
	return guest.scan, guest.scanErr
}

func (guest *sweepGuest) Delete(ctx context.Context, name string) error {
	guest.deleteCalls++
	if err := guest.deleteErr[name]; err != nil {
		return err
	}
	guest.deleted = append(guest.deleted, name)
	return nil
}

func verificationCandidate(name string, age time.Duration, now time.Time) native.VerificationInstance {
	return native.VerificationInstance{Name: name, Fingerprint: "fingerprint", Status: "Stopped", CreatedAt: now.Add(-age)}
}

func newSweepService(t *testing.T, guest *sweepGuest, lockDir string) *Service {
	t.Helper()
	cfg := config.Defaults()
	cfg.Project = "agents"
	return New(nil, cfg, Options{Guest: guest, LockDir: lockDir})
}

func TestVerificationSweepReclaimsOnlyAgedCandidates(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	guest := &sweepGuest{startupGuest: &startupGuest{}, scan: native.VerificationScan{
		Candidates: []native.VerificationInstance{
			verificationCandidate("agent-vm-image-check-old", 3*time.Hour, now),
			verificationCandidate("agent-vm-image-check-young", time.Minute, now),
		},
		Unattributed: []string{"agent-vm-image-check-unproven"},
	}}
	service := newSweepService(t, guest, t.TempDir())

	service.sweepVerificationInstances(context.Background(), now)

	if len(guest.deleted) != 1 || guest.deleted[0] != "agent-vm-image-check-old" {
		t.Fatalf("deleted = %#v", guest.deleted)
	}
}

func TestVerificationSweepLeavesEveryInstanceWhenTheImageFenceIsBusy(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	lockDir := t.TempDir()
	holder := newSweepService(t, &sweepGuest{startupGuest: &startupGuest{}}, lockDir)
	unlock, err := holder.lockNamedActionWithContext(context.Background(), "management-resource:image-storage")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	guest := &sweepGuest{startupGuest: &startupGuest{}, scan: native.VerificationScan{
		Candidates: []native.VerificationInstance{verificationCandidate("agent-vm-image-check-old", 3*time.Hour, now)},
	}}
	service := newSweepService(t, guest, lockDir)

	service.sweepVerificationInstances(context.Background(), now)

	if guest.deleteCalls != 0 {
		t.Fatalf("a busy image fence still deleted %#v", guest.deleted)
	}
	if !service.verificationSweptAt.IsZero() {
		t.Fatal("a fenced sweep consumed its hourly attempt")
	}
}

func TestVerificationSweepNeverTouchesAnUnattributedInstance(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	guest := &sweepGuest{startupGuest: &startupGuest{}, scan: native.VerificationScan{
		Unattributed: []string{"agent-vm-image-check-unproven", "instance-session"},
	}}
	service := newSweepService(t, guest, t.TempDir())

	service.sweepVerificationInstances(context.Background(), now)

	if guest.deleteCalls != 0 {
		t.Fatalf("unproven instances were deleted: %#v", guest.deleted)
	}
}

func TestVerificationSweepTreatsADeletedInstanceAsReclaimed(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	guest := &sweepGuest{
		startupGuest: &startupGuest{},
		scan: native.VerificationScan{Candidates: []native.VerificationInstance{
			verificationCandidate("agent-vm-image-check-gone", 3*time.Hour, now),
			verificationCandidate("agent-vm-image-check-blocked", 3*time.Hour, now),
		}},
		deleteErr: map[string]error{
			"agent-vm-image-check-gone":    missingDeleteError("agent-vm-image-check-gone"),
			"agent-vm-image-check-blocked": errors.New("incus daemon unavailable"),
		},
	}
	service := newSweepService(t, guest, t.TempDir())

	if reclaimed := service.sweepVerificationInstances(context.Background(), now); reclaimed != 1 {
		t.Fatalf("reclaimed = %d, want 1: only the vanished instance is reclaimed", reclaimed)
	}

	if guest.deleteCalls != 2 {
		t.Fatalf("delete calls = %d", guest.deleteCalls)
	}
	if !service.verificationSweptAt.Equal(now) {
		t.Fatal("a completed inventory read must record the attempt")
	}
}

func TestVerificationSweepStopsAtItsPerRoundLimit(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	guest := &sweepGuest{startupGuest: &startupGuest{}}
	for index := range verificationSweepLimit + 3 {
		guest.scan.Candidates = append(guest.scan.Candidates, verificationCandidate(fmt.Sprintf("agent-vm-image-check-%02d", index), 3*time.Hour, now))
	}
	service := newSweepService(t, guest, t.TempDir())

	service.sweepVerificationInstances(context.Background(), now)

	if len(guest.deleted) != verificationSweepLimit {
		t.Fatalf("deleted %d instances in one round", len(guest.deleted))
	}
}

func TestVerificationSweepRetriesAFailedInventoryRead(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	guest := &sweepGuest{startupGuest: &startupGuest{}, scanErr: errors.New("incus query failed")}
	service := newSweepService(t, guest, t.TempDir())

	service.sweepVerificationInstances(context.Background(), now)

	if !service.verificationSweptAt.IsZero() {
		t.Fatal("a failed inventory read consumed the hourly attempt")
	}
}

func TestVerificationSweepHonorsItsInterval(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	guest := &sweepGuest{startupGuest: &startupGuest{}, scan: native.VerificationScan{
		Candidates: []native.VerificationInstance{verificationCandidate("agent-vm-image-check-old", 3*time.Hour, now)},
	}}
	service := newSweepService(t, guest, t.TempDir())

	service.sweepVerificationInstances(context.Background(), now)
	service.sweepVerificationInstances(context.Background(), now.Add(time.Minute))

	if len(guest.deleted) != 1 {
		t.Fatalf("deleted = %#v", guest.deleted)
	}
	service.sweepVerificationInstances(context.Background(), now.Add(2*verificationSweepInterval))
	if len(guest.deleted) != 2 {
		t.Fatalf("deleted = %#v", guest.deleted)
	}
}

func TestVerificationSweepRequiresAnInventoryCapability(t *testing.T) {
	guest := &startupGuest{}
	service := New(nil, config.Defaults(), Options{Guest: guest})
	if reclaimed := service.sweepVerificationInstances(context.Background(), time.Now()); reclaimed != 0 {
		t.Fatalf("a guest without an inventory capability reclaimed %d instances", reclaimed)
	}
	if guest.deleteCalls != 0 || !service.verificationSweptAt.IsZero() {
		t.Fatalf("a guest without an inventory capability still swept: calls=%d sweptAt=%v", guest.deleteCalls, service.verificationSweptAt)
	}
}

// missingDeleteError reproduces the diagnostic `incus delete` emits for an
// instance that is already gone, which is what the sweep tolerates after Incus
// reclaimed an ephemeral instance by itself.
func missingDeleteError(instance string) error {
	err := exec.Command("false").Run()
	return &native.CommandError{
		Result: native.Result{Code: 1, Stderr: []byte(fmt.Sprintf("Error: Failed checking instance exists \"local:%s\": Failed to fetch instance %q in project %q: Instance not found", instance, instance, "agents"))},
		Cause:  err,
	}
}
