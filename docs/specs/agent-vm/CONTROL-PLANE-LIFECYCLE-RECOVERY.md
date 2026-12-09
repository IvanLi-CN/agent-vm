# Agent VM 控制面生命周期与恢复设计

本文件是 Agent VM session lifecycle、controller lease、native worker、operation journal 和 recovery 之间关系的权威设计。长期行为合同由本文件和 [Agent VM Spec](SPEC.md) 共同定义；CLI 输出由 [CLI 合同](contracts/cli.md) 定义；运行步骤由 [运维手册](OPERATIONS.md) 定义。

## 设计目标

控制面必须在 lease 丢失、进程重启、native worker 超时、传输超时和重复请求后仍能区分已确认成功、已确认失败、未产生副作用和结果未知。结果未知时，系统必须保留原始 operation identity 和恢复证据，禁止用新 operation ID 重放可能已经发生的 native effect。

控制面是 session、task、generation、lease、reservation、port ownership 和 operation journal 的唯一权威。CLI 的本地 journal 只能保存请求和恢复线索，不能覆盖控制面的当前状态。

## 核心实体

| 实体 | 约束 |
| --- | --- |
| `session_id` | 选择唯一受管 session，不等于用户身份。 |
| `task_id` | 标识受管 native container，生命周期内保持稳定。 |
| `generation` | 标识 session 的一次生命周期代次，只能由控制面推进。 |
| `lease` | 授权当前 generation 使用 native resource；没有有效 lease 不能开始新的 native mutation。 |
| `operation_id` | 标识一次幂等请求；结果未知时必须沿用原值。 |
| `worker evidence` | 保存 worker state、PID、process group、start time、native ownership 和 cleanup 结果。 |

## 生命周期状态机

```text
cached ── acquire ──> preparing ── native verified ──> active
   ▲                      │                              │
   │                      │ uncertain                    │ lease expires/release
   │                      ▼                              ▼
   └──────── reconciled ◄─ unknown ◄──── stopping ◄──── closing
                         │
                         └─ safe failure / cleanup-only
```

`preparing` 只表示控制面已经接受 operation，不表示 native resource 已经可用。`active` 必须同时有有效 lease、匹配 generation、已确认 native ownership 和可用 guest。`unknown` 表示结果不能由 durable state 和 native evidence 证明，不能被解释为 success 或 failure。`reconciled` 只有在原 operation identity、generation、worker evidence 和 native cleanup 都通过检查后才能写入。

## Lease 丢失规则

1. Native mutation 开始前必须持有当前 controller lease、session lock、generation 和 admission fence。
2. Mutation 期间 lease 丢失时，控制面必须停止继续发起 native mutation，并将 operation 保持为 `pending` 或 `unknown`。
3. Lease 丢失不能推进 generation，不能创建替代 operation，不能直接返回 success。
4. 控制面必须保存 lease loss phase、原始 request digest、worker identity、native ownership 和最后一次可验证状态。
5. 只有在 lease 已清除、目标 task/generation/operation 精确匹配且 native cleanup 证据完整时，才允许执行 scoped reconciliation。
6. 新的 controller lease 只能在 admission、scheduler、pending operation 和 native worker 状态满足 controller recovery contract 后授予。

## Operation journal 状态

| 状态 | 含义 | 允许动作 |
| --- | --- | --- |
| `pending` | 已持久化 intent，native effect 尚未被证明完成。 | 查询、原 operation recovery、只读 preview。 |
| `running` | native worker 已开始，副作用可能已经发生。 | 查询、等待或沿原 operation 做 reconciliation。 |
| `success` | request result、generation、ownership 和 native result 均已验证。 | 幂等 replay、正常后续生命周期操作。 |
| `error` | 控制面确认没有未完成的 native effect，或失败发生在 native barrier 之前。 | 按 error contract 处理。 |
| `unknown` | 无法证明 native effect 是否发生。 | 保留 evidence；禁止新 operation replay。 |
| `reconciled` | 原 operation 已完成安全收敛，结果与 cleanup 证据已持久化。 | 允许后续新 generation 操作。 |

`historical_unknown` 只能表示已保留但尚未完成对账的历史 operation，不能作为当前 session 健康或新 acquire 成功的证据。

写入操作被 native barrier 之前的目标围栏确定性拒绝时（例如目标 task 已不存在导致的 `stale_target`、状态已不在 `active|preparing|closing` 的 `task_transition`，或 lease 未到期的 `stale_target`），控制面必须把该 row 终结为 `error` 并保留拒绝证据，不能因为缺少 native 结果就永久保持 `pending`。判定「确定」的前提是错误本身没有声明不确定证据：带 `outcome_verified=false` 或已知 uncertain phase 的错误仍然必须保持 `pending`/`unknown`，不允许据此终结为 `error`。同样位于 native barrier 之前、但无法排除 native effect 或无法证实持久身份的拒绝（`operation_unverified`、`state_unverified`、`ownership_mismatch`、`native_unavailable`）必须继续保持 `pending` 并阻止准入，由运维者先解决被指明的阻塞对象。一条无法收敛的 pending row 会持续关闭新准入，因此可终结的确定性拒绝不得被误留为 pending，也不得反过来为了开准入而终结无法证实的 row。

`pending_operation_id` 指向的 acquire 已被其他路径终结（或根本不存在）时，判定同样确定：被引用的 journal row 不可再变，被 `pin` 冻结在 `active` 的会话也不会让这次 scoped 对账重新可行，因此 `reconcileSession` 必须返回 `stale_target` 并带 `recovery_blocker=pending_acquire_settled` 的诊断，而不是 `operation_unverified`。该判定以上一段的前提为准：只有该 operation 自己记录了「native 工作从未开始」的 worker 证据才允许终结，否则保持 `pending` 并继续阻止准入。

`worker` 记录为 `starting`、`start_attempted` 为 true 且不存在 pid、process group 与 start time 的 pending row 属于另一类：它已经越过 native barrier，因此既没有目标围栏可以确定性拒绝它，也不能按同一 operation 重放。维护轮与启动恢复这两个恢复边界必须复用 `recoverAttemptedDestroyStart` 已经采集的同一份静止证据——调用者不在 worker 派发内、驻留 native authority 没有存活子进程、Incus 没有后台操作——把它终结为 `error` 的 `operation_outcome_unknown`，保留原 worker 证据、静止依据与 `outcome_verified=false`，因此断言的是「结果未知」而不是成功或失败。任何已记录身份或无法证明的静止都必须保持 `pending` 并继续阻止准入；`destroy` 仍走自身要求目标已进入 `deleting` 与 release drain 归属的 rearm 路径。该终结解除准入与发布静止阻塞，因为该行不再计入 `pending_operations`；未标记 `_historical_reconciled` 的记录仍按运行手册的保留与迁移规则处理。

`worker` 为 `finished`/`exited`、带完整 pid、process group 与 start time、按身份确认进程已死，且驻留 native authority 在恢复边界上证明没有存活子进程与 Incus 后台操作时，维护轮与启动恢复必须把该 pending row 终结为 `error` 的 `operation_outcome_unknown`，不再要求 task 已进入 `cached` 或存在 later successful witness。终结保留原 request、worker 与静止依据，不修改 task、lease、端口或 native 设备；原生清理由后续 release/destroy/port 操作负责。准入不能因为死 worker 且宿主静止的单条 row 永久关闭；终结为 unknown 不等于把未验证效果宣告为成功。worker 仍存活、身份无法验证或静止无法证明的 row 继续保持 `pending` 并关闭准入。`destroy` 先走自身要求目标已进入 `deleting` 且 release drain 归属的 rearm 路径；死 worker 且静止同样适用本段。由确定性维护消费者拥有的 row 是例外：`timer-expire` 与 `maintenanceCleanup` 的固定 operation ID 会被重放，任何非 success 结果都是致命 replay error，终结它们会移除 expiry/cleanup 的重试，因此这些 row 保持 `pending`。

## Generation 与本地 journal 对账

控制面返回的 `generation`、`state`、`lease_expires_at` 和 `pending_operation_count` 优先于客户端本地缓存。只有在 status 明确证明 task 为 `cached`、没有有效 lease、guest 不可用、pending operation count 为零且该计数完整时，客户端才可标记 local state stale；客户端发现 local generation 小于 server generation 时，也必须标记 local journal stale，保留原始文件供审计，但不得据此发送旧 generation mutation。

客户端发现 server 已处于 `cached`、`effective_lease=false`、`guest_available=false` 且没有 pending operation 时，可以将本地旧 pending 记录标记为 superseded；不能把它改写成 success，也不能删除原始 evidence。

## Recovery 准入

`admin-reconcile-session` 必须同时匹配 `session_id`、`task_id`、正整数 task `generation`、权威 `pending_operation_id`、request digest 和 worker evidence。Acquire operation 的请求 generation 可以是 task generation 的前一代（初始 acquire 为 0，缓存复用时为旧 generation）；必须通过 durable task binding 或这个唯一的 predecessor 关系精确绑定，不能仅凭数值相等放宽范围。以下任一条件成立时必须拒绝 apply：lease 未到期、generation 不匹配、operation 不存在或不匹配、worker 已产生 effect、native ownership 不确定、存在同 session 的其他 pending intent、task 已经进入 `cached` 或已经完成其他终态转换。

Preview 必须纯只读，不创建 operation intent、local journal、worker intent 或 mutation audit。Apply 必须使用独立 operation ID、持有维护与 session fence，并沿原有 cleanup worker 路径完成证据闭合。

已写入的 `admin-reconcile-session` row 在维护 lane 中的重试规则按恢复尝试次数区分：尚未经历过恢复尝试的行直接重派；已经尝试过的行（`_recovery_attempts > 0`）只有在记录在案的 worker 证据证明 native 工作没有留下进程时才允许以同 operation 重试——`start_attempted` 显式为 false 且不存在 pid、process group 与 start time，或该行已按 `exited` 记录一次被证明未留下进程的启动（`WorkerStartFailed` 的形态）且同样没有这三项身份。仍为 `starting` 而已尝试启动的行可能持有存活进程，因此不在重试之列；这份被证明未留下进程的启动也只适用于该 scoped 动作，`port-add`、`port-remove`、`restart` 与 timer 类操作仍只接受 `start_attempted` 显式为 false 的证据。两条路径都必须重新执行上面全部目标围栏校验；worker 可能已产生进程、身份无法验证或 native 归属未知时必须保持 `pending` 并继续阻止准入。重试被确定性拒绝时按上一节终结为 `error`，使准入能够在一个完整无失败的扫描周期后恢复。取舍与边界见 [ADR 0063](../../adr/0063-agent-vm-refused-journal-operation-terminalizes.md)。

`pin` 会把会话冻结在 `active`，因此「等待任务移动后由 `task_transition` 收敛」这条路径不可用，收敛只能来自 scoped 对账自己的确定性拒绝。会话保持 `active`、lease deadline 已经过去、且被引用的 acquire 已被其他路径终结时，row 按上一节终结为 `error`，pin 与冻结的 lease deadline 都不被改写。运维者对同一会话用新的 operation ID 重试 scoped apply 时，新 row 会得到同样的确定性拒绝并终结为 `error`，不会留下第二条永久 pending row。

## 错误与诊断合同

所有 mutation uncertainty 至少返回 `operation_id`、`session_id`、`task_id`、`generation`、`state`、`lease_expires_at`、`native_status`、`worker`、`outcome_verified`、`recovery_blocker` 和 `next_action`。字段缺失、旧 peer 或 transport timeout 必须标记 `diagnosis_completeness=partial`，不能默认解释为安全成功。

`lease_lost_during_mutation`、`native_effect_unknown`、`lease_unexpired`、`pending_acquire_settled`、`generation_mismatch` 和 `task_already_reconciled` 是不同 blocker，客户端不得把它们合并成同一个 retry 建议；`pending_acquire_settled` 表示被引用的 acquire 已终结，这次 scoped 对账不会重新可行，不产生 retry 建议。

## 验证要求

实现必须覆盖 lease 丢失前后、worker 未启动、worker 已启动、native cleanup 成功、cleanup 超时、重复 operation、旧 peer、local/server generation 不一致和 task 已 cached 等场景。每个场景都必须证明 journal outcome、native ownership、lease、generation 和 CLI diagnosis 的最终关系。

相关实现和操作证据见 [维护恢复方案](../../solutions/agent-vm/lease-loss-during-mutation.md)、[维护进展 ADR](../../adr/0047-agent-vm-maintenance-progress-and-recovery.md) 和 [CLI 合同](contracts/cli.md)。
