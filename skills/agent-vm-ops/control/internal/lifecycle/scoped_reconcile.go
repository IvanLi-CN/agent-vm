package lifecycle

import (
	"context"
	"reflect"
	"strconv"
	"time"

	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/protocol"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/state"
)

// reconcileSession deliberately does not call the global reconciler, recover a
// saved acquire, or advance a maintenance cursor. Only a proven pre-spawn
// acquire and its expired, exactly bound task may be closed.
func (s *Service) reconcileSession(ctx context.Context, request protocol.Request) (map[string]any, error) {
	return s.withSessionLock(ctx, stringValue(request["session_id"]), func() (map[string]any, error) {
		task, err := s.task(ctx, request)
		if err != nil {
			return nil, err
		}
		if task.TaskID == "" || task.TaskID != stringValue(request["task_id"]) {
			return nil, protocol.NewError("stale_target", "reconciliation task identity does not match", map[string]any{"diagnosis": map[string]any{"recovery_allowed": false, "recovery_blocker": "task_identity_mismatch", "next_action": "refresh status and use the current task identity", "task_id": task.TaskID, "session_id": task.SessionID, "generation": task.Generation}})
		}
		if task.State != stateActive && task.State != statePreparing && task.State != stateClosing {
			return nil, protocol.NewError("task_transition", "task is outside bounded expiry reconciliation", nil)
		}
		if task.LeaseExpiresAt != nil {
			deadline, parseErr := time.Parse(time.RFC3339Nano, *task.LeaseExpiresAt)
			if parseErr != nil {
				return nil, protocol.NewError("state_unverified", "reconciliation lease deadline is invalid", nil)
			}
			if deadline.After(s.Clock()) {
				return nil, protocol.NewError("stale_target", "reconciliation refuses an unexpired lease", map[string]any{
					"diagnosis": map[string]any{
						"recovery_allowed": false,
						"recovery_blocker": "lease_unexpired",
						"retry_condition":  "retry after lease_expires_at",
						"lease_expires_at": *task.LeaseExpiresAt,
						"task_id":          task.TaskID,
						"session_id":       task.SessionID,
						"generation":       task.Generation,
						"state":            task.State,
					},
				})
			}
		} else if task.State == stateActive || task.State == statePreparing {
			return nil, protocol.NewError("state_unverified", "active or preparing task has no verified lease deadline", nil)
		}
		pendingID := stringValue(request["pending_operation_id"])
		pending, err := s.Store.GetOperation(ctx, pendingID)
		if err != nil {
			return nil, s.sqliteError(err)
		}
		if s.operationActive(pendingID) {
			return nil, protocol.NewError("operation_unverified", "target acquire is still running and cannot be reconciled", map[string]any{"operation_id": pendingID})
		}
		if !inactivePendingAcquire(pending, task) {
			// The referenced journal row is immutable, so a settled or missing
			// acquire can never become reconcilable again. Only a scoped
			// operation whose own worker proves native work never started may
			// terminalize on that refusal; everything else stays fail-closed.
			if !s.scopedPreSpawnEvidence(ctx, stringValue(request["operation_id"])) {
				return nil, protocol.NewError("operation_unverified", "target acquire is settled or missing while the scoped pre-spawn state is unverified", map[string]any{"operation_id": pendingID})
			}
			return nil, protocol.NewError("stale_target", "target acquire is already settled; this scoped reconciliation can never apply", map[string]any{
				"diagnosis": map[string]any{
					"recovery_allowed": false,
					"recovery_blocker": "pending_acquire_settled",
					"task_id":          task.TaskID,
					"session_id":       task.SessionID,
					"generation":       task.Generation,
				},
			})
		}
		saved, savedOK := pending.Response["_request"].(map[string]any)
		digest, digestErr := protocol.Digest(protocol.Request(saved))
		if !savedOK || protocol.ValidateRequest(protocol.Request(saved)) != nil || digestErr != nil || digest != stringValue(pending.Response["_request_digest"]) || !operationIdentityMatches(pending, protocol.Request(saved)) || stringValue(saved["operation_id"]) != pendingID || stringValue(saved["action"]) != "acquire" {
			return nil, protocol.NewError("operation_unverified", "pending acquire request identity or digest is unverified", nil)
		}
		worker, workerOK := pending.Response["worker"].(map[string]any)
		if !workerOK || !verifiedUnstartedWorker(worker) {
			return nil, protocol.NewError("operation_unverified", "scoped reconciliation requires explicit pre-spawn worker evidence", nil)
		}
		if raw, exists := pending.Response["_worker_recovery_evidence"]; exists {
			evidence, ok := raw.(map[string]any)
			prior, _ := evidence["worker"].(map[string]any)
			if !ok || evidence["kind"] != "scoped-pre-spawn-acquire" || evidence["operation_id"] != request["operation_id"] || evidence["request_digest"] != digest || !reflect.DeepEqual(evidence["request"], saved) || !verifiedUnstartedWorker(prior) {
				return nil, protocol.NewError("operation_unverified", "existing recovery evidence does not belong to this scoped operation", nil)
			}
		}
		others, more, err := s.Store.PendingOperationsForSessionPage(ctx, task.SessionID, 128)
		if err != nil {
			return nil, s.sqliteError(err)
		}
		if more {
			return nil, protocol.NewError("operation_unverified", "session recovery exceeds the bounded journal page", nil)
		}
		for _, other := range others {
			if other.OperationID != pendingID && other.OperationID != stringValue(request["operation_id"]) {
				return nil, protocol.NewError("operation_unverified", "another same-session pending operation requires separate reconciliation", map[string]any{"operation_id": other.OperationID})
			}
		}
		if s.Guest == nil {
			return nil, protocol.NewError("native_unavailable", "scoped reconciliation requires native ownership verification", nil)
		}
		var info map[string]any
		if observer, ok := s.Guest.(interface {
			ObserveConfig(context.Context, string) (map[string]any, error)
		}); ok {
			observed, probeErr := observer.ObserveConfig(ctx, task.InstanceName)
			info, err = s.verifyOwnershipInfo(task, observed, probeErr)
		} else {
			info, err = s.verifyOwnership(ctx, task)
		}
		if err != nil {
			return nil, err
		}
		if info["config"].(map[string]any)["user.agent-vm.generation"] != strconv.FormatInt(task.Generation, 10) {
			return nil, protocol.NewError("ownership_mismatch", "scoped reconciliation requires the exact native generation", nil)
		}
		result := map[string]any{"dry_run": !requestBool(request, "apply"), "task_id": task.TaskID, "session_id": task.SessionID, "generation": task.Generation, "pending_operation_id": pendingID, "previous_worker": cloneMap(worker), "action": "close-expired-and-retain-cache"}
		if !requestBool(request, "apply") {
			return result, nil
		}
		// Preserve the exact pre-spawn observation in a field that the state
		// journal carries immutably through terminal operation recording.
		if err := s.commitMutationContext(ctx, func() error {
			return s.Store.UpdateOperationResponse(ctx, pendingID, func(response map[string]any) error {
				if response["outcome"] != "pending" || !reflect.DeepEqual(response["worker"], worker) || response["_request_digest"] != digest {
					return protocol.NewError("operation_unverified", "pending acquire changed before reconciliation", nil)
				}
				if _, exists := response["_worker_recovery_evidence"]; !exists {
					response["_worker_recovery_evidence"] = map[string]any{"kind": "scoped-pre-spawn-acquire", "operation_id": stringValue(request["operation_id"]), "worker": cloneMap(worker), "request": cloneMap(saved), "request_digest": digest}
				}
				return nil
			})
		}); err != nil {
			return nil, s.sqliteError(err)
		}
		if err := s.reconcilePendingWorker(ctx, pendingID); err != nil {
			return nil, err
		}
		// Keep the caller's recorder: cleanup workers belong to this scoped
		// maintenance operation, never to a replay of the failed acquire.
		cleanup := protocol.Request{"protocol": protocol.Version, "action": "release", "session_id": task.SessionID, "generation": task.Generation, "operation_id": request["operation_id"]}
		closed, err := s.releaseUnlocked(withInternalCleanup(ctx), cleanup, false)
		if err != nil {
			return nil, err
		}
		if closed["state"] != stateCached {
			return nil, protocol.NewError("state_unverified", "expiry cleanup did not leave the expected cache", map[string]any{"outcome_verified": false})
		}
		terminal := map[string]any{"outcome": "error", "_request_digest": digest, "error": protocol.NewError("lease_released", "expired lease cleanup cancelled the unstarted acquire", map[string]any{"task_id": task.TaskID, "task_generation": task.Generation, "outcome_verified": true})}
		if err := s.recordOperation(ctx, pendingID, pending.Action, pending.SessionID, pending.Generation, terminal); err != nil {
			return nil, s.sqliteError(err)
		}
		result["current_state"] = closed
		return result, nil
	})
}

func verifiedUnstartedWorker(worker map[string]any) bool {
	state := stringValue(worker["state"])
	attempted, explicit := worker["start_attempted"].(bool)
	_, pid := worker["pid"]
	_, group := worker["process_group"]
	_, start := worker["start_time"]
	return (state == "starting" || state == "exited") && explicit && !attempted && !pid && !group && !start
}

// inactivePendingAcquire reports whether the referenced operation is still an
// inactive pending acquire of this exact task generation. A journal row that
// fails this test is settled for good: operation identity, session, generation
// binding and recorded outcome are immutable.
func inactivePendingAcquire(pending *state.Operation, task *state.Task) bool {
	return pending != nil && pending.Action == "acquire" && pending.SessionID != nil && *pending.SessionID == task.SessionID && acquireOperationMatchesTask(*pending, task) && stringValue(pending.Response["outcome"]) == "pending"
}

// scopedPreSpawnEvidence proves this scoped operation never crossed the native
// barrier, so terminalizing its journal row on a deterministic refusal cannot
// mask a native effect. Any read failure or missing evidence stays fail-closed.
func (s *Service) scopedPreSpawnEvidence(ctx context.Context, operationID string) bool {
	if operationID == "" {
		return false
	}
	operation, err := s.Store.GetOperation(ctx, operationID)
	if err != nil || operation == nil {
		return false
	}
	worker, ok := operation.Response["worker"].(map[string]any)
	return ok && verifiedUnstartedWorker(worker)
}
