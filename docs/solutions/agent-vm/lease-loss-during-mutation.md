---
title: Agent VM mutation 期间 lease 丢失的诊断与恢复
module: agent-vm
problem_type: lifecycle-recovery
component: control-plane
tags: [lease, operation-journal, generation, native-worker, recovery]
status: active
related_specs: [docs/specs/agent-vm/CONTROL-PLANE-LIFECYCLE-RECOVERY.md, docs/specs/agent-vm/SPEC.md]
---

## 现象

`acquire` 返回 `state_unverified` 或 `startup_reconcile_required`，detail 中出现 `controller-lease`、`outcome_verified=false` 或 `resume-preparing`。随后 status 可能显示 `preparing`、`cached`、`Stopped` 或 lease deadline，不能只根据单个字段判断是否可以重试。

## 只读诊断顺序

1. 运行 `doctor`，确认 control plane、release、admission 和 draining 状态。
2. 运行目标 session 的 `status`，记录 session、task、generation、state、lease、native status、guest availability 和 last error。
3. 运行 `admin status`，确认目标 task 的 native observation 是否 verified，并检查其他 pending worker。
4. 运行 `admin metrics`，确认 `pending_operations`、`in_flight_operations`、`historical_unknown_operations` 和 `task_states`。
5. 使用权威的 task、generation 和 pending operation ID 执行 `admin-reconcile-session` preview；不得猜测 operation ID。

## 决策表

| 观察结果 | 结论 | 下一步 |
| --- | --- | --- |
| 有效 lease 仍未到期 | 不能恢复 | 等待 `lease_expires_at`，保持只读。 |
| lease 已清除，operation 精确匹配且 worker 未产生 effect | 可计划恢复 | 先审查 preview，再由授权运维者决定 apply。 |
| worker 已启动或 native ownership 不确定 | 结果未知 | 保持 pending/unknown，禁止 acquire replay。 |
| task 已为 `cached`、无 lease、无 pending operation | 已安全收敛 | 不需要 reconcile；后续可由负责人决定重新 acquire。 |
| generation 或 operation ID 不匹配 | 拒绝恢复 | 重新读取权威 status 和 journal，不能使用旧 ID 猜测。 |

当 `admin-reconcile-session` 的 apply 与已完成的 destroy 竞争、或目标 task 已经消失时，维护 lane 会自行收敛这条 pending row：native 工作没有留下进程（`start_attempted=false` 且无 pid/process group/start time，或已按 `exited` 记录一次被证明未留下进程的启动）的重试会被重新执行，随后被目标围栏确定性拒绝（`stale_target`、`task_transition`；已终结或缺失的目标 acquire 同样按 `stale_target` 终结）的 row 直接终结为 `error`，准入在一个完整无失败的扫描周期后恢复。维护 lane 只终结这类确定性拒绝：`operation_unverified`、`state_unverified`、`ownership_mismatch`、`native_unavailable` 这些无法排除 native effect 的拒绝，以及已经历过恢复尝试（`_recovery_attempts > 0`）却仍可能持有存活进程的 worker（`running`、仍为 `starting` 的已尝试启动，或已记录进程身份），都会让 row 保持 `pending` 并继续关闭准入。这份被证明未留下进程的启动只适用于该 scoped 动作：`port-add`、`port-remove`、`restart` 与 timer 类操作自带被判定的持久 pre-start 状态（例如失败尝试留下的 `preparing` port row），仍按严格的 `start_attempted=false` 证据判定，这类 row 需要各自的目标围栏给出可终结的拒绝后才能收敛。此时按上表继续只读诊断，先解决被指明的阻塞对象再重试 reconcile；若阻塞来自维护 lane 无法自行解除的 row（例如 worker 可能已经产生进程但持有方要求重新核对），按[运维手册](../../specs/agent-vm/OPERATIONS.md)的管理员授权核对流程处理，不得手工编辑 journal 或 state database。

目标会话被 `pin` 冻结时，任务不会离开 `active`，过期清理与 `task_transition` 都不可达，唯一能收敛的路径是 scoped 对账自己的确定性拒绝：被引用的 acquire 已被其他路径终结、且该 operation 自己的 worker 证据证明 native 工作从未开始时，row 终结为 `error`（诊断 `recovery_blocker=pending_acquire_settled`），pin 与冻结的 lease deadline 保持不变，准入在一个完整无失败的扫描周期后恢复。运维者改用新的 operation ID 重试 scoped apply 时，新 row 会得到同样的确定性拒绝并终结为 `error`，不会留下第二条永久 pending row；因此无需重试，也不需要手工改写 state database。

## 禁止事项

不得用新 operation ID 重放原 acquire，不得手工删除 journal，不得直接操作 Incus container 或 proxy，不得把 `Stopped` 直接解释成 cleanup 成功，也不得把本地 client journal 当作控制面当前状态。

## 完成证据

恢复完成必须同时具备：目标 operation 已有 durable terminal/reconciled result、session generation 已明确、lease 与 reservation 状态一致、native ownership 已确认、worker/process group 已静止、端口与 proxy ownership 已清理、status 与 admin metrics 观察一致。

## 相关设计

- [Agent VM 控制面生命周期与恢复设计](../../specs/agent-vm/CONTROL-PLANE-LIFECYCLE-RECOVERY.md)
- [Agent VM 运维手册](../../specs/agent-vm/OPERATIONS.md)
- [Agent VM CLI 合同](../../specs/agent-vm/contracts/cli.md)
- [ADR 0063：被确定性拒绝的 journal operation 必须终结](../../adr/0063-agent-vm-refused-journal-operation-terminalizes.md)
