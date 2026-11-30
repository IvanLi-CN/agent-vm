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
// The shared image-storage fence is the proof that no import or verification is
// in flight: the management path holds it across the whole import, including
// image verification, so a busy fence means "leave everything alone".
func (s *Service) sweepVerificationInstances(ctx context.Context, now time.Time) {
	inventory, ok := s.Guest.(native.VerificationInventory)
	if !ok {
		return
	}
	if !s.verificationSweptAt.IsZero() && now.Sub(s.verificationSweptAt) < verificationSweepInterval {
		return
	}
	if err := ctx.Err(); err != nil {
		return
	}
	unlock, acquired := s.tryNamedActionLock("management-resource:image-storage")
	if !acquired {
		// An import or verification owns the fence; its own cleanup still runs.
		return
	}
	defer unlock()
	scan, err := inventory.ScanVerificationInstances(ctx)
	if err != nil {
		slog.Warn("verification instance sweep could not read the instance inventory", "error", err)
		return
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
			return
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
}
