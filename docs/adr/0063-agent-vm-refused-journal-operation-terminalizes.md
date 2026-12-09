# ADR 0063：被确定性拒绝的 journal operation 必须终结

状态：已接受。细化 [ADR 0047](0047-agent-vm-maintenance-progress-and-recovery.md) 的维护恢复语义：其「失败对象保持原 task/journal 及原生围栏」的约束继续适用于无法证实 native effect 的失败，但不再适用于目标围栏产生的确定性拒绝，也不再适用于在恢复边界上被证明无进程的已放行启动。未推翻其状态机、原生身份与单一权威约束，也不允许伪造终态。

## 背景

`admin-reconcile-session` 的 apply 与已完成的 destroy 竞争，或运维者对一个已经消失的 task id 重试时，会留下一条永远无法终结的 pending journal row（issue #173）。四个条件叠加成死路：

1. native barrier 之前的确定性拒绝被当成结果不确定。`reconcileSession` 对状态不在 `active|preparing|closing` 的目标返回 `task_transition`，对身份不匹配的目标返回 `stale_target`；两者都不在 `uncertain()` 的确定性清单里，落进 `default: return true`。
2. `Dispatch` 只在 `!uncertain(err)` 时调用 `recordError`，所以 row 保持 `pending` 且不写错误证据。
3. `_recovery_attempts > 0` 后，`recoverPending` 要求 `mayRetryClearedMaintenance` 通过，而该函数只处理 `admin-reconcile`（`drain-enter` 另有分支）并额外要求 worker pid / process group / start time；`recoverableBeforeNativeStart` 也不包含 `admin-reconcile-session`，因此拒绝发生在 spawn 之前的 scoped operation 永远不会被重试。
4. `ensureMaintenanceOperationResolved` 对任何仍然 pending 的 row 返回 `operation_unverified`，每轮都重写游标的 `LastErrorCode`；`maintenanceAdmission` 据此关闭新准入，而只有完整无失败的扫描周期才能清除它。

净效果是整个控制面的准入被永久关闭，唯一出路是手工编辑 state database——这绕过 journal 合同，并让 `error` 与 `unknown` 的区分失效。

同一类死锁还有一个由 `pin` 触发的残余面（issue #174）：被 pin 的会话保持 `active`，已经过去的冻结 lease deadline 不再触发任何自动转换，于是 `task_transition` 与 `stale_target` 两条确定性拒绝都不可达；剩下唯一的拒绝是「`pending_operation_id` 指向的 acquire 已被其他路径终结」，它以 `operation_unverified` 返回，而 `uncertain()` 对该码按不确定处理，因此 row 永远 `pending`、准入永久关闭，而 pin 语义不允许任务被自动回收。

## 决定

1. **native barrier 之前的确定性拒绝终结 row。** `task_transition` 与 `stale_target` 在 `uncertain()` 中按确定性处理。它们由 native 工作开始之前的目标围栏产生：身份不匹配、状态已转换、任务代次或资源版本变化、以及 lease 未到期。这些拒绝证明**该次分发自身**没有产生 native effect，符合 journal `error` 状态的定义（控制面确认没有未完成的 native effect，或失败发生在 native barrier 之前）。lease 未到期的拒绝携带 `recovery_blocker=lease_unexpired`、`lease_expires_at` 与 `retry_condition` 记为终态：条件解除后的下一次尝试是新意图、使用新的 operation id（CLI 默认即生成新 id），沿用原 operation id 会按幂等合同重放已记录的拒绝。
2. **显式的不确定性证据优先。** `uncertain()` 仍然先读 `detail.outcome_verified` 与 `detail.phase`：带 `outcome_verified=false` 的 `task_transition`（例如 `service.go` 中「cleanup 开始前 session 改变」）继续按不确定处理，不能被新的确定性清单覆盖。
3. **scoped pre-spawn 重试获得重试资格。** 维护 lane 的恢复尝试次数决定是否需要在派发前证明「没有留下进程」：计数为 0（或缺失）的首次恢复尝试沿用既有规则直接重派；已经尝试过的行（`_recovery_attempts > 0`）才要求 `recoverableBeforeNativeStart` 接受 `admin-reconcile-session`，条件是记录在案的 worker 证据明确证明 native 工作没有留下进程：`start_attempted` 显式为 false 且不存在 pid、process group 与 start time，或该行已按 `exited` 记录一次被证明未留下进程的启动（`WorkerStartFailed` 的形态）且同样没有这三项身份。`WorkerStartFailed` 的注释与本条一致地声明「后续核对可以重试该操作」，其形态必须被读成「没有进程」，而不是「native 工作可能已经开始」；仍为 `starting` 而已尝试启动的行可能持有存活进程，不获得重试资格。这条被证明失败的启动只适用于该 scoped 动作：`port-add`、`port-remove`、`restart` 与 timer 类操作仍要求 `start_attempted` 显式为 false，因为它们自带被判定的持久 pre-start 状态——失败尝试留下的 `preparing` port row，以及 `activationSafeQueuedPort` 所读的 drain 期激活计量——仅凭「没有留下进程」无法决定重派能否收敛，而 port 意图的重派会与该 row 自己的 `preparing` 状态冲突。两条路径都必须重新执行完整的目标围栏校验（session、task id、generation、权威 `pending_operation_id`、request digest、pending acquire 的 pre-spawn 证据、native generation）。其中由目标围栏产生的拒绝（`stale_target`、`task_transition`）按第 1 条终结该 row；其余位于 native barrier 之前、但无法排除 native effect 或无法证实持久身份的拒绝（`operation_unverified`、`state_unverified`、`ownership_mismatch`、`native_unavailable`）继续保持 `pending` 并关闭准入，由运维者先解决被指明的阻塞对象。
4. **fail-closed 不放松。** `_recovery_attempts > 0` 后，记录在案的证据无法证明「没有留下进程」的 worker 不再重试：可能持有存活进程的行（`running`、已尝试启动且仍为 `starting`，或带有 pid、process group、start time 其中任一项身份）继续被 pre-spawn 判定拒绝；第 3 条的放宽只覆盖 `admin-reconcile-session`，其余动作的已尝试启动行仍按旧读法拒绝。除第 7 条在恢复边界上终结的无身份已放行启动外，仍为 `running`/`starting` 的 worker 先由 `reconcilePendingWorker` 拦截并让该轮失败；仍存在的 native 实例、待处理的 acquire row 继续各自保持围栏。游标和准入判定不变，`ensureMaintenanceOperationResolved` 也不获得自行终结 row 的权力。
5. **已终结的目标 acquire 也是确定性拒绝。** `pending_operation_id` 指向的 journal row 一旦不再是本代次未完成的 pending acquire（已终结、身份/会话/代次不匹配，或根本不存在），这份引用就不可再变，该 scoped 对账永远不会重新可行；`reconcileSession` 必须按 `stale_target` 返回，并带 `recovery_blocker=pending_acquire_settled` 的诊断，而不是把拒绝伪装成 `operation_unverified`。判定的前提是该 scoped operation 自己的 worker 证据证明 native 工作从未开始（`start_attempted` 显式为 false，且不存在 pid、process group 与 start time）；缺少这份证据时仍返回 `operation_unverified` 并保持 `pending`。
6. **手工编辑 state database 不再是常规逃生路径。** 被确定性拒绝的 row 由维护 lane 自动终结，不需要绕过 journal 合同；无法排除 native effect 或无法证实持久身份的拒绝仍会保持 `pending`，此时准入保持关闭，运维者必须先解决被指明的阻塞对象（其他 pending intent、lease deadline、native 归属），再重试 reconcile。
7. **被放行且未记录结果的启动在证明无进程后终结。** `worker` 为 `starting`、`start_attempted` 为 true 且不存在 pid、process group、start time 的 row 既不会得到目标围栏的确定性拒绝，也不能重派：`acquire` 一类动作越过 native barrier 后重放原生意图本身就是 journal 合同禁止的。它必须在两个恢复边界之一终结：调用者持有跨进程 drain 与 maintenance 锁、不在 worker 派发内，驻留 native authority 证明没有存活子进程且 Incus 没有后台操作，记录在案的 worker 也没有任何进程身份——这就是 `recoverAttemptedDestroyStart` 已经采集的同一份静止依据，不复用更弱的证明。终结写为 `error` 的 `operation_outcome_unknown`，保留原 worker 证据、静止依据与 `outcome_verified=false`：被放行的启动可能已产生部分原生效果，所以断言的是「结果未知」，既不是成功也不是失败。任何已记录身份或无法证明的静止都让该行继续保持 `pending` 并继续关闭准入；本条也不放宽第 3、4 条的重试准入。`destroy` 不适用本条，它走自己要求目标已进入 `deleting`、且 release drain 由本次交接持有的 rearm 路径。

8. **死 worker + 宿主静止的 pending row 不再等待 task 状态或 later witness。** 一条 pending row 的 worker 为 `finished`/`exited`、带完整 pid、process group 与 start time，按身份确认进程已死，且驻留 native authority 在恢复边界上证明没有存活子进程与 Incus 后台操作时，维护轮或启动恢复必须把它写为 `error` 的 `operation_outcome_unknown`，保留原 request、worker 与静止依据，不修改 task、lease、端口或 native 设备。理由是准入不能因为单个 session 的不确定 row 永久关闭；终结为 unknown 不把未验证的原生效果伪装成 success 或 error，后续 release/destroy/port 操作仍负责原生清理。带身份的行仍先按身份核对存活，静止证明只用于终结 journal，不替代存活核对；`destroy` 先走自己的 rearm 路径，但死 worker + 静止同样适用本项。由确定性维护消费者拥有的 row 是例外：`timer-expire` 与 `maintenanceCleanup` 的固定 operation ID 会被重放，任何非 success 结果都是致命 replay error，因此这些 row 必须保持 `pending`，由对应消费者完成 expiry 或原生清理。

## 取舍

选择自动终结而不是永久保持 pending：代价是把一个确定性拒绝误判为「无 native effect」的风险，收益是整个控制面的准入不再被一条无法收敛的 row 永久关闭。

第 8 条把可用性放在「等待 task 离开 active」之上：代价是可能留下一个需要后续清理的原生对象，收益是除确定性维护消费者拥有的 row 外，死 worker 且宿主静止的单条 pending row 不能永久关闭整机准入。worker 仍存活、身份无法验证或静止无法证明的 row 仍保持 `pending` 并关闭准入。终结结果始终是 `operation_outcome_unknown`，且不修改原生状态，因此不会把不确定效果伪装成成功。

风险由两条约束限制：拒绝码只来自 native barrier 之前的围栏，且 `outcome_verified` / `phase` 的显式不确定证据仍然优先。放行 scoped 重试并不放宽 worker 身份校验——它要求比既有 `admin-reconcile` 路径更严格的「没有留下进程」证据，并且真正的安全证明仍由重新执行的分发本身给出，而不是由重试决定。

本决定只覆盖由目标围栏产生的确定性拒绝，且该 scoped operation 自己的 worker 证据必须证明 native 工作从未开始。两个判定刻意不对称：第 3 条的重试准入放宽只决定行是否被重新派发一次，读的是「没有留下进程」，而且只覆盖 `admin-reconcile-session`；终结证据仍按第 5 条的严格 pre-spawn 形态（`start_attempted` 显式为 false）读取，只有需要第 5 条那种证据的拒绝（已终结或缺失的目标 acquire）才会被这份严格读法拦住。目标围栏自身产生的拒绝（任务身份不匹配、任务已离开 `active|preparing|closing`、lease 未到期）在重派时先于 worker 证据判定，所以被证明失败的启动在重试后可以与严格形态一样被确定性终结。`reconcileSession` 的其余拒绝——lease deadline 无法解析、无 native 访问、native generation 不匹配、worker 已尝试启动或身份无法验证——仍保持 `pending` 并继续关闭准入；它们的共同点是无法从持久状态或原生观测证明 native effect 不存在。目标 acquire 已被其他路径终结原本也属于这一残余面，现在按第 5 条归入确定性集合：被引用的 journal row 不可再变，pin 冻结任务也不会让它重新可行。

同一类残余面的 scoped 部分由第 3 条覆盖：`_recovery_attempts > 0` 且 worker 已按 `exited` 记录一次被证明失败的启动时，该行仍未越过 native barrier，重试准入必须按记录形态放行；否则这类行既不重派也不会被确定性拒绝，准入被永久关闭，只剩手工编辑 state database 一条出路。这条放行的代价只是重试一次分发，真正的安全证明仍由重新执行的目标围栏给出。

第 3 条的放宽并不覆盖其余动作，这是刻意的边界而不是遗漏：`port-add`、`port-remove`、`restart` 与 timer 类操作的派发各自携带被判定的持久 pre-start 状态，仅凭 worker 证据无法判断重派能否收敛（port 意图会与自己的 `preparing` row 冲突，`activationSafeQueuedPort` 还把它读成 drain 期的激活计量）。这些动作里的已尝试启动行继续保持 `pending`，需要各自的目标围栏给出可终结的拒绝后才能收敛。pinned 任务走不出确定性拒绝的部分已按第 5 条解决。

替代方案「让 `ensureMaintenanceOperationResolved` 自己终结 pending row」被拒绝：它会同时释放 worker 仍在运行或 native 归属未知的 row，等于用准入可用性换取 fail-closed 保证。

第 7 条的代价与收益：代价是把「被放行但未记录结果」误判为无进程的风险；收益是这类 row 不再永久关闭准入，也不再让宿主机无法接受包括能修复它的那次发布在内的任何发布。风险由两条约束限制：静止依据复用的是 `recoverAttemptedDestroyStart` 已经使用的同一份证明（驻留 authority 无存活子进程、Incus 无后台操作），且终结只能从持有跨进程 drain 与 maintenance 锁的恢复边界发起；终结结果始终是 `operation_outcome_unknown` 而不是 `success`，因此不会把未验证的原生效果伪装成完成。

与第 3、4 条的分工是刻意的：那两条只决定「能否以同 operation 重派一次」，读取的是记录在案的「没有留下进程」证据，且限 scoped 动作；第 7 条决定「无进程可归属时能否终结」，读取的是宿主静止证据，并覆盖除 `destroy` 以外的携带 native effect 的动作。带进程身份的行两条都不放行：它必须按身份核对存活，而不是被静止证明代替。`destroy` 保留自己的 rearm 路径，因为它的交接语义、目标必须已进入 `deleting` 与 release drain 归属都可能让本条的静止证明不足，本条不接管它。

## 验证

Go 回归测试在维护 lane（`RunMaintenance` + `maintenanceAdmission`）上覆盖：target row 删除与 `state=absent` 两种拒绝码、带与不带 `_recovery_attempts` 的四种组合都终结为 `error` 并恢复准入；`WorkerStartFailed` 形态的 worker（`exited`、`start_attempted=true`、无进程身份）在计数为 0 与大于 0 时都被重派并按确定性拒绝终结，而可能持有存活进程的 row（`running`、仍为 `starting` 的已尝试启动，或带着 pid、process group、start time 的身份）在计数大于 0 时保持 `pending` 并关闭准入，两种不对称行为都被固定。该判定只看记录在案的证据，不依赖宿主上的进程存活检测（非 Linux 宿主恒为不可验证）。`TestRecoverableBeforeNativeStartEvidence` 直接固定谓词本身的两侧：`admin-reconcile-session` 接受被证明失败的启动并拒绝仍为 `starting`、缺 `start_attempted` 或带进程身份的形态，`port-add`/`restart` 等非 scoped 动作在同样证据下仍被拒绝，因此第 3 条的适用范围与第 4 条的 fail-closed 边界都有独立回归。此外覆盖一次被放行的重试真正完成 scoped cleanup 并恢复准入。三个修复分别单独回滚时，对应子测试必须变红，证明三者都是必要条件。

issue #174 的 pin 残余面由 `TestMaintenanceTerminalizesRefusedScopedReconcileForPinnedSession` 覆盖：冻结过期 lease 与未过期 lease 两种 pin 场景分别得到 `pending_acquire_settled` 与 `lease_unexpired` 诊断，row 终结为 `error`，准入恢复，pin 与冻结的 lease deadline 保持不变；`TestMaintenanceKeepsPinnedScopedReconcileFencedWithoutPreSpawnEvidence` 在 pin 场景下覆盖已尝试启动、仅带进程身份和缺失 worker 证据三种形态仍保持 `pending` 并关闭准入，这三种形态都已经过重试准入，仍然留在围栏上的是第 5 条的严格证据要求，`TestMaintenanceTerminalizesScopedReconcileWithMissingAcquireRow` 覆盖引用不存在的 acquire 行，`TestPinnedScopedReconcileFreshApplyTerminalizesOperatorRow` 覆盖运维者以新 operation ID 重试时自己的 row 同样确定性终结，不会留下第二条永久 pending row。单独回滚第 5 条实现时，pin 子测试必须变红。

第 7 条由维护 lane 上的 `TestMaintenanceTerminalizesUnrecordedWorkerStart` 固定：`worker` 为 `starting`、`start_attempted=true` 且无进程身份的 pending acquire 在驻留、静止的宿主上被终结为 `error` 的 `operation_outcome_unknown`，原 worker 证据与静止依据保留，准入与 `doctor` 恢复；`TestMaintenanceKeepsUnrecordedWorkerStartFenced` 固定 fail-closed 边界，已记录部分或完整进程身份、探针失败、非驻留与缺少静止能力的四种形态都保持 `pending` 并关闭准入；`TestUnrecordedWorkerStartShape` 固定谓词本身的两侧，`TestUnrecordedWorkerStartRecoveryEvidence` 固定终结只能从两个恢复边界发起、且不在其他 worker 派发内或存在活动操作时拒绝，`TestUnrecordedWorkerStartLeavesDestroyToItsRearmPath` 固定 `destroy` 不进入本条（目标未进入 `deleting` 时即使宿主静止也保持 `pending`）。单独回滚第 7 条实现时，`TestMaintenanceTerminalizesUnrecordedWorkerStart` 与 `TestUnrecordedWorkerStartRecoveryEvidence` 的终结子用例必须变红。
