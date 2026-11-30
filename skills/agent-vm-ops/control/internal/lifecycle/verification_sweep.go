package lifecycle

import (
	"context"
	"log/slog"
	"time"

	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/native"
)

const (
	// verificationSweepLimit bounds one round so a pathological inventory never
	// spends the whole maintenance budget deleting instances.
	verificationSweepLimit = 8
	// verificationSweepInterval keeps the extra instance inventory query off
	// every age-gc tick.
	verificationSweepInterval = time.Hour
	// verificationSweepMinAge protects an instance whose check may still be
	// running: a verification is bounded to two minutes, so anything younger
	// than this is never considered a leftover.
	verificationSweepMinAge = 15 * time.Minute
)

// sweepVerificationInstances reclaims image verification containers that
// outlived their check. It is a safety net for a failed deferred delete, not a
// replacement for reporting that failure on the verification result.
//
// Ownership is proven by the instance's own marker, never by its name alone.
// The shared image-storage fence is held across a whole image import, including
// verification, and by the other storage-bound lifecycle actions; a busy fence
// therefore means "leave everything alone" rather than "nothing is verifying".
// It returns the number of instances actually reclaimed so the outcome stays
// observable instead of living only in the log.
func (s *Service) sweepVerificationInstances(ctx context.Context, now time.Time) int {
	inventory, ok := s.Guest.(native.VerificationInventory)
	if !ok {
		return 0
	}
	if !s.verificationSweptAt.IsZero() && now.Sub(s.verificationSweptAt) < verificationSweepInterval {
		return 0
	}
	if err := ctx.Err(); err != nil {
		return 0
	}
	unlock, acquired := s.tryNamedActionLock("management-resource:image-storage")
	if !acquired {
		// Another storage consumer owns the fence; its own cleanup still runs.
		return 0
	}
	defer unlock()
	scan, err := inventory.ScanVerificationInstances(ctx)
	if err != nil {
		slog.Warn("verification instance sweep could not read the instance inventory", "error", err)
		return 0
	}
	// Record the attempt only after a successful read: a sweep that failed to
	// enumerate must retry on the next tick, not an hour later.
	s.verificationSweptAt = now
	if len(scan.Unattributed) > 0 {
		slog.Warn("verification instance sweep found instances without a proven ownership marker", "instances", scan.Unattributed)
	}
	deleted := 0
	for _, instance := range scan.Candidates {
		if deleted >= verificationSweepLimit || ctx.Err() != nil {
			return deleted
		}
		if instance.CreatedAt.IsZero() || now.Sub(instance.CreatedAt) < verificationSweepMinAge {
			continue
		}
		if err := s.Guest.Delete(ctx, instance.Name); err != nil && !native.IsNotFound(err, instance.Name, s.Config.Project) {
			slog.Warn("verification instance sweep could not delete a leftover instance", "instance", instance.Name, "error", err)
			continue
		}
		deleted++
	}
	if deleted > 0 {
		slog.Info("verification instance sweep reclaimed leftover instances", "deleted", deleted)
	}
	return deleted
}
