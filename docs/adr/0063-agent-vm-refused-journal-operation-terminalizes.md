# ADR 0063：被确定性拒绝的 journal operation 必须终结

状态：已接受。细化 [ADR 0047](0047-agent-vm-maintenance-progress-and-recovery.md) 的维护恢复语义：其「失败对象保持原 task/journal 及原生围栏」的约束继续适用于无法证实 native effect 的失败，但不再适用于目标围栏产生的确定性拒绝；未推翻其状态机、原生身份与单一权威约束，也不允许伪造终态。

## 背景

`admin-reconcile-session` 的 apply 与已完成的 destroy 竞争，或运维者对一个已经消失的 task id 重试时，会留下一条永远无法终结的 pending journal row（issue #173）。四个条件叠加成死路：

1. native barrier 之前的确定性拒绝被当成结果不确定。`reconcileSession` 对状态不在 `active|preparing|closing` 的目标返回 `task_transition`，对身份不匹配的目标返回 `stale_target`；两者都不在 `uncertain()` 的确定性清单里，落进 `default: return true`。
2. `Dispatch` 只在 `!uncertain(err)` 时调用 `recordError`，所以 row 保持 `pending` 且不写错误证据。
3. `_recovery_attempts > 0` 后，`recoverPending` 要求 `mayRetryClearedMaintenance` 通过，而该函数只处理 `admin-reconcile`（`drain-enter` 另有分支）并额外要求 worker pid / process group / start time；`recoverableBeforeNativeStart` 也不包含 `admin-reconcile-session`，因此拒绝发生在 spawn 之前的 scoped operation 永远不会被重试。
4. `ensureMaintenanceOperationResolved` 对任何仍然 pending 的 row 返回 `operation_unverified`，每轮都重写游标的 `LastErrorCode`；`maintenanceAdmission` 据此关闭新准入，而只有完整无失败的扫描周期才能清除它。

净效果是整个控制面的准入被永久关闭，唯一出路是手工编辑 state database——这绕过 journal 合同，并让 `error` 与 `unknown` 的区分失效。

## 决定

1. **native barrier 之前的确定性拒绝终结 row。** `task_transition` 与 `stale_target` 在 `uncertain()` 中按确定性处理。它们由 native 工作开始之前的目标围栏产生：身份不匹配、状态已转换、任务代次或资源版本变化、以及 lease 未到期。这些拒绝证明**该次分发自身**没有产生 native effect，符合 journal `error` 状态的定义（控制面确认没有未完成的 native effect，或失败发生在 native barrier 之前）。lease 未到期的拒绝携带 `recovery_blocker=lease_unexpired`、`lease_expires_at` 与 `retry_condition` 记为终态：条件解除后的下一次尝试是新意图、使用新的 operation id（CLI 默认即生成新 id），沿用原 operation id 会按幂等合同重放已记录的拒绝。
2. **显式的不确定性证据优先。** `uncertain()` 仍然先读 `detail.outcome_verified` 与 `detail.phase`：带 `outcome_verified=false` 的 `task_transition`（例如 `service.go` 中「cleanup 开始前 session 改变」）继续按不确定处理，不能被新的确定性清单覆盖。
3. **scoped pre-spawn 重试获得重试资格。** 维护 lane 的恢复尝试次数决定是否需要在派发前证明「从未开始」：计数为 0（或缺失）的首次恢复尝试沿用既有规则直接重派；已经尝试过的行（`_recovery_attempts > 0`）才要求 `recoverableBeforeNativeStart` 接受 `admin-reconcile-session`，条件是 worker 证据明确证明 native 工作没有开始：`start_attempted` 显式为 false，且不存在 pid、process group 与 start time。两条路径都必须重新执行完整的目标围栏校验（session、task id、generation、权威 `pending_operation_id`、request digest、pending acquire 的 pre-spawn 证据、native generation）。其中由目标围栏产生的拒绝（`stale_target`、`task_transition`）按第 1 条终结该 row；其余位于 native barrier 之前、但无法排除 native effect 或无法证实持久身份的拒绝（`operation_unverified`、`state_unverified`、`ownership_mismatch`、`native_unavailable`）继续保持 `pending` 并关闭准入，由运维者先解决被指明的阻塞对象。
4. **fail-closed 不放松。** `_recovery_attempts > 0` 后缺少 pre-spawn 证据的 worker 不再重试；仍为 `running`/`starting` 的 worker 先由 `reconcilePendingWorker` 拦截并让该轮失败；仍存在的 native 实例、待处理的 acquire row 继续各自保持围栏。游标和准入判定不变，`ensureMaintenanceOperationResolved` 也不获得自行终结 row 的权力。
5. **手工编辑 state database 不再是常规逃生路径。** 被确定性拒绝的 row 由维护 lane 自动终结，不需要绕过 journal 合同；无法排除 native effect 或无法证实持久身份的拒绝仍会保持 `pending`，此时准入保持关闭，运维者必须先解决被指明的阻塞对象（其他 pending intent、lease deadline、native 归属），再重试 reconcile。

## 取舍

选择自动终结而不是永久保持 pending：代价是把一个确定性拒绝误判为「无 native effect」的风险，收益是整个控制面的准入不再被一条无法收敛的 row 永久关闭。

风险由两条约束限制：拒绝码只来自 native barrier 之前的围栏，且 `outcome_verified` / `phase` 的显式不确定证据仍然优先。放行 scoped 重试并不放宽 worker 身份校验——它要求比既有 `admin-reconcile` 路径更严格的「从未开始」证据，并且真正的安全证明仍由重新执行的分发本身给出，而不是由重试决定。

本决定只覆盖由目标围栏产生的确定性拒绝。`reconcileSession` 的其余拒绝——目标 acquire 已被其他路径终结、lease deadline 无法解析、无 native 访问、native generation 不匹配——仍保持 `pending` 并继续关闭准入；它们的共同点是无法从持久状态或原生观测证明 native effect 不存在。

同一类残余面还包括两个已知的准入死锁，均未在本决定内解决：一是 `_recovery_attempts > 0` 且缺少 pre-spawn 证据的行不再重试，而 `WorkerStartFailed` 记录的正是 `start_attempted=true` 且不写进程身份的形态，其注释声明「后续核对可以重试该操作」，与重试准入的要求相互矛盾；二是 pinned 任务不会被维护任务页迁移，相关 row 永远拿不到确定性拒绝码。

替代方案「让 `ensureMaintenanceOperationResolved` 自己终结 pending row」被拒绝：它会同时释放 worker 仍在运行或 native 归属未知的 row，等于用准入可用性换取 fail-closed 保证。

## 验证

Go 回归测试在维护 lane（`RunMaintenance` + `maintenanceAdmission`）上覆盖：target row 删除与 `state=absent` 两种拒绝码、带与不带 `_recovery_attempts` 的四种组合都终结为 `error` 并恢复准入；计数为 0 的首次恢复尝试即使 worker 已尝试启动也会被重派并按确定性拒绝终结，而计数大于 0 时缺少 pre-spawn 证据（已尝试启动，或带着 pid、process group、start time 的身份）的 row 保持 `pending` 并关闭准入，两种不对称行为都被固定。该判定只看记录在案的 pre-spawn 证据，不依赖宿主上的进程存活检测（非 Linux 宿主恒为不可验证）。此外覆盖一次被放行的重试真正完成 scoped cleanup 并恢复准入。两个修复分别单独回滚时，对应子测试必须变红，证明两者都是必要条件。
