# Agent VM 拓扑与恢复运行手册

本文是 Native Incus Agent VM 合同的公共运维边界。
它记录部署证据实际建立的拓扑，以及现有客户端和控制合同能够执行的恢复操作。
它不是宿主机清单，也不声称知道观测到的 CT 下方的物理或虚拟来源。

本手册描述目标蓝绿部署控制器，同时保留蓝绿部署前的 SSH/SQLite 恢复基线。
session lifecycle、lease 丢失和 operation journal 的状态约束见[控制面生命周期与恢复设计](CONTROL-PLANE-LIFECYCLE-RECOVERY.md)；本手册只规定运行和恢复步骤。
目标部署使用槽位外 Go `agent-vm-deployd` 服务、统一 Agent VM 服务、稳定的项目 Caddy 和共享 rqlite，具体见[系统架构](../../architecture/system.md)、[部署控制器 ADR](../../adr/0045-agent-vm-deployment-controller.md) 以及[ADR 0044](../../adr/0044-agent-vm-state-migration-to-rqlite.md)。
Deployd SQLite 是独立的部署状态；
不得把它作为业务状态打开，也不得在迁移后用它替代 rqlite。
业务状态完成一次性迁移后，不得把受保护的业务 SQLite 文件作为第二个活动权威恢复或打开；
应按 ADR 0044 执行排空、导出、导入和验证。
首次状态后端迁移由蓝绿发布器通过 Deployd 自动完成；
它不是发布后的人工前置。
迁移完成后，状态后端灾难恢复与普通蓝绿服务切换是两条独立流程；
普通蓝绿发布不替换业务数据库，也不把恢复目标直接提升为活动状态后端。

## 部署控制器恢复

`agent-vm-deployd.service` 是位于两个蓝绿槽位之外的稳定宿主级服务。
它的受保护本机 socket 提供 `agent-vm-deploy status --json` 和部署事务。
`/var/lib/agent-vm-native/deployment/deployment.sqlite3` 只包含事务阶段、阶段事件、失败证据和最新观测快照，不包含 session、lease、generation、operation journal 或 rqlite 业务数据。

Deployd 重启后，先验证服务身份、socket 所有权和数据库权限，再恢复最近的事务阶段，并重新读取 active 链接、两个 systemd 服务单元、两个槽位 socket、就绪状态、能力、控制器主权、流量计数器、pending operation 和 native-worker 状态。
阶段在重启前被记录过，不代表它已经完成。
如果任一来源过期、矛盾或不可用，deployd 必须报告 `needs_recovery`，阻止新的部署转换，并保留事务证据。
不得手工替换 `active`、停止槽位、获取控制器主权，或用 shell command 重放阶段。

正常的只读诊断流程是：

1. 执行 `systemctl status agent-vm-deployd.service`，检查受保护 socket。
2. 执行 `agent-vm-deploy status --json`，记录 transaction ID、phase、新鲜度和来源信息。
3. 对比 `active`、两个槽位服务单元状态、槽位角色/就绪响应，以及 native pending-operation/worker 证据。
4. 只有证据满足发布合同和观测合同后，才能 resume、rollback 或将事务标记为管理员恢复。

## 业务状态后端灾难恢复（不属于蓝绿切换）

本节只处理 rqlite 状态后端故障或数据损坏，不是蓝绿部署阶段，也不是 `agent-vm-deploy activate` 或 `rollback` 的子步骤。
rqlite 迁移完成后，它是唯一的活动状态权威；
正常蓝绿切换只切换 Agent VM 服务槽位和受保护的 `active` 链接，不迁移、恢复、替换或重建业务数据库。
如果 rqlite 不可用、其数据未通过 schema/capability 或 digest 验证，或其 journal 无法验证，必须保持 state-write fence 和 native admission closed，同时保留对 effective lease 的只读访问；
不得把旧 SQLite export 当作当前状态。
灾难恢复首先把已验证的 rqlite backup/snapshot 恢复到隔离的 recovery target；
该目标只用于验证 coverage 和 tail，不得直接成为活动状态后端，也不得在此过程中替换 `active` 或切换蓝绿槽位。
Backup 必须记录不早于最后可信提交的 coverage boundary；
随后用可信的 append-only journal 和 native effect evidence 对该 boundary 之后的 backup tail 执行 reconciliation。
单独检查 `state_epoch`、generation、operation journal 顺序、Token 撤销、audit record 和 native-effect 仍不足以证明 backup coverage。
只有 boundary 和 tail 都得到证明，并且经过独立的管理员授权状态后端恢复流程，才能恢复共享服务；
该流程不属于蓝绿发布事务。

只有受保护证据证明 rqlite 状态后端启用后没有发生任何持久写入、epoch advance、lease change 或 native effect 时，迁移前 SQLite snapshot 才可接受。
如果可能发生过状态后端启用后的写入，就必须使用已验证且具有可证明 coverage boundary 和 tail 的 rqlite recovery source。
如果 coverage 或 tail 无法证明，必须保持 fenced，等待管理员授权的 journal/native inventory reconciliation；
不得并行打开 stale SQLite、猜测新的 generation、从日志重建状态，或删除记录来强行达到 readiness。

### 恢复材料保留与删除

迁移源 SQLite snapshot/export、rqlite backup/snapshot、deployd `deployment.sqlite3` recovery copy（如有）、backup tail、manifest、tail-evidence 和 recovery authorization record 都是恢复材料。
蓝绿部署的 `stage` 和显式 `rollback` 在改变槽位角色前，由部署控制服务创建并验证 rqlite 恢复点。激活失败后的自动补偿复用原事务的恢复点。切槽始终使用同一 rqlite，不恢复快照到现役数据库。

同一 rqlite 业务状态权威最多保留三个已验证恢复点，蓝绿槽位共用计数；最新两个始终受保护。最旧的第三个只要没有有效租约、进行中的切换、当前回退目标或未完成部署事务保护，即可按恢复点 ID 审计清理；年龄不参与该判定，避免正常部署节奏把预算永久占满。数量或容量不足且无法清理时，返回 `backup_storage_exhausted`，当前槽继续服务。运维者可先用 `agent-vm-deploy recovery-points` 查看每个点的 `blockers`，再用 `prune-recovery-points` 清理可清理的最旧点，不必手工移动目录。
1 GiB 是实际占用上限，不是预分配空间，也不存在体积下限；
小数据库按实际大小保留。
迁移源 SQLite snapshot 计入字节预算，不计入三个 rqlite 恢复点；迁移 finalized、目标 rqlite 摘要完成校验后至少保留七天，完成标记中的保留截止时间是清理依据。

实际执行迁移或恢复时，相关事务未进入 `finalized` 前禁止删除该事务引用的恢复材料。该生命周期的材料进入 `purge_eligible` 仍要求完成新的隔离恢复验证、没有 pending/unknown operation 或未解决的 `needs_recovery`、迁移源保留期已到期，并且清理后仍保留两个可验证恢复点。部署恢复点按上段的 Q11 保留规则处理。

部署控制服务只管理自身创建的恢复材料，包括部署恢复点和一次性迁移源 SQLite snapshot；其他来源的备份由其操作者管理。
迁移 snapshot 由部署控制服务每小时按完成标记的截止时间清理；
活动迁移和 `needs_recovery` 事务引用的 snapshot 不得删除。
唯一 finalized 迁移事务、完成标记和目标摘要不清理，因此 snapshot 删除后仍可验证 rqlite 是否被重置。
清理后仍无空间时，拒绝需要新恢复点的部署操作或状态迁移，保留受保护材料和当前槽的服务。

该上限还要求状态数据库自身有界。
`operations`、`audit`、`management_operations` 和 `management_audit` 中已完成且不再被恢复流程引用的历史记录，按 `state_history_retention_seconds`（默认三十天）回收。

回收由持有 controller 租约的槽位在 age-GC 维护车道内执行，最多每小时一轮，每轮最多八页，每页对每张表最多删除 128 行。
该车道为回收划出 2 秒车道预算中的 500 ms 切片；切片耗尽时按已提交的游标在下一轮继续，不会重复扫描已越过的受保护行。
有界的是每页变更的行数，不是事务成本：rqlite 后端每次写事务都会对整套镜像做前后快照，保护集合查询也随状态规模增长。

是否可回收按记录语义判定，不只看年龄：

- `operations` 中 `success` 以及不携带 `operation_outcome_unknown` 的 `error` 属于终态，可回收；`pending` 永不回收。
- 携带 `operation_outcome_unknown` 的 `operations` 记录在获得 `admin-reconcile-history` 的 `_historical_reconciled` 标记之前不可回收，因为 SQLite 迁移闸门把未标记的 unknown 记录计为未决输入；它不阻塞准入或发布静止，标记之后按普通终态处理。
- `operations` 中仍被同一 session 的更早 `pending` 记录当作后继承见证的 `success` 记录不可回收；删除见证会让该 pending 记录永久无法收敛。
- `audit` 中指向未决 `operations` 记录（`pending` 或未标记 unknown）的事件不可回收。引用位置是 `detail_json` 的 `$.operation_id` 或 `$.detail.operation_id`；dispatch 审计记录也会写入 `$.operation_id`。
- `management_operations` 中 `succeeded`、`failed` 可回收；`awaiting_upload`、`queued`、`running`、`reconciling`、`outcome_unknown` 不可回收。
- `management_audit` 中指向上述保留状态的 `management_operations` 事件不可回收；`action = 'token_revoke'` 的事件永不回收，因为它是 `agent_tokens.revoked_at` 的唯一持久证明。
- 当前 lease、generation 和恢复所需审计不属于上述四张表的回收范围。

### `management_operations.outcome_unknown` 的裁决

`outcome_unknown` 是终态：`UpdateManagementOperation` 与 `FinishManagementOperation` 都拒绝再修改它，`PendingManagementOperations` 只查询 `running` 与 `reconciling`，它不阻塞准入，也不阻塞发布 drain。
但它**不回收**。

理由是它断言「原生效果可能已经发生」且没有证据说明没有发生：rqlite 迁移闸门 `countMigrationBlockingOperations` 把该状态计入阻塞条件，而代码中没有任何路径会把它转出该状态。
按年龄删除会静默解除一个从未被人验证过的迁移阻塞，并永久销毁 `result_json`/`error_json` 证据。
因此这里采用与 journal 侧 `operation_outcome_unknown` 相同的保守选择：保留到有人显式对账。
代价是这类记录会持续占用空间；它们应当极少出现，并且当前没有对应的对账命令，这是一个已知缺口，不是有界性保证的一部分。

### 回收的可观测性

每轮删除行数大于零时输出一条 `state history retention sweep removed finished rows`，带四张表的计数与 `caught_up`；失败时输出 `state history retention sweep failed`。
静默只表示该轮没有删除任何行，不表示回收健康；游标位于 `meta.history_recycle_cursor`，其推进说明扫描正在进行。

### 回收的代价

- 审计摘要（`AuditSummary`）是保留窗口内的计数，不是全生命周期累计。
- `operation_id` 的幂等重放只在保留期内有效；超过保留期后，同一 `operation_id` 的请求会被当作新操作并重新执行 native effect，控制面不再返回原结果。

### 仍然无界的表

`oidc_transactions`、`oidc_transaction_return_paths`、`management_confirmations` 和 `agent_tokens` 不在本回收范围内。
前两张表只有使用时的过期检查，没有行回收，被放弃的登录会同时泄漏两行；`agent_tokens` 的撤销记录按上文要求保留。
因此状态数据库整体仍没有容量上限，本回收只保证「已完成、未被保护、且超过保留期的行」不再累积；ADR 0044 的 1 GiB 前提并未因此对整库成立。
需要严格的总容量上限时，先为这些表定义各自的保留语义，而不是放宽恢复材料预算。

删除迁移源 SQLite snapshot 前，必须已完成迁移事务、通过 rqlite 导入验证且七天保留期已到；
Deployd 只删除明确匹配 `migration-*.sqlite3` 的普通文件，不执行目录级清理。
清理失败不改变活动槽位、`active` 链接、state authority 或事务状态；
禁止使用目录级 cleanup 强行删除材料。
临时 preflight/acceptance 目录可以按其自身生命周期清理，但一旦文件登记为恢复材料，就遵守同一套删除门禁。

## 拓扑与来源

拓扑合同中的固定层名是 `Incus container inside control environment LXC` 和 `Underlying hosting source`；
`Unknown underlying hosting source` 表示下层来源没有证据。
Configured control endpoint 是入口事实，`not proof of the underlying host`。

| 层 | 已建立的职责 | 边界 |
| --- | --- | --- |
| Codex client | 本机 `agent-vm` CLI 选择 session，记录本机 operation journal，并通过配置的 SSH 发送一个 protocol-4 request。 | 客户端可以识别其配置的 control entry，但不能推断或重建该入口背后的机器。 |
| Agent VM control endpoint | 配置的 SSH alias/address 到达一次性 control process 及其规范配置、持久状态、lock 和 native timer 资源。 | 这是 control entrypoint，不是下层宿主机、LXC owner、storage provider 或 rebuild authority 的证明。运维记录中的具体私有 address 保留在公共仓库之外。 |
| 控制环境 LXC | 部署证据证明该 LXC 承载控制环境，并构成此部署使用的 Incus client/daemon 边界。 | 这是部署事实，不声称知道创建、运行或能够重建它的机器。 |
| 控制环境 LXC 内的 Incus container | 每个 session 最多拥有一个 non-ephemeral Incus system container，通过 native proxy NAT 和明确的 lease/generation 到达。 | Container 的 stopped cache 和 guest data 在逻辑上独立于 control database，但公共合同不承诺独立物理 disk 或独立 storage failure domain。 |
| 下层 hosting source | 下层 hosting source 未知；没有公共或已验证证据识别控制环境 LXC 下方的物理/虚拟机、hypervisor、infrastructure manager 或 storage system。 | 不得用猜测的虚拟化平台、Incus host、CT host、physical disk 或 provisioning API 替代缺失证据。 |

## 恢复边界

恢复分为控制面恢复、state/native reconciliation 和重新开放 admission。
宿主机或 CT rebuild 超出本仓库权限：只有在 owner-authorized infrastructure procedure 提供 control target identity、rebuild authority、storage/pool disposition，以及证明该 CT 和其 Incus data 属于目标部署的证据后，才能开始。

### 替换前保留

替换文件或重启恢复后的 control process 前，必须从控制环境及其受保护 backup 中保留以下内容：

- 已配置的 state database、WAL/journal file、operation record、audit record、task row、lease generation、resource reservation、last-error detail，以及父目录的 ownership 和 mode。
- Deployd 部署数据库、事务事件、失败证据、最新观测快照、socket 所有权，以及父目录所有权和 mode。
  必须与业务状态数据库分开，不能合并两套恢复流程。
- 规范 configuration、已安装的 client/control/systemd revision 和 checksum、timer directory、受保护 recovery copy、SSH identity/known-host 材料，以及精确配置的 project/profile/image/network/ACL/pool/state path。
- Incus pool 和所有 owned container data，包括 stopped sparse cache；
  control database 不包含 guest filesystem，不能作为它的替代品。
- lock directory 及其 ownership/mode。
  Active lock file 属于 process state，只有恢复后的 process 获得 exclusive access 后才能重新创建；
  删除 durable database 或 operation journal 不是 lock-recovery step。

Native outcome 不确定时，不得 rotate、compact、convert 或 rewrite pending operation record 或 generation。
不得仅因为 control record 缺失或不完整，就删除 Incus instance、port mapping、timer、cache 或 conntrack entry。

### 恢复匹配的控制组件

1. 如果 control endpoint 不可用，在 provenance boundary 停止，并取得 owner-authorized CT/rebuild evidence。
   不得尝试其他 address，不得通过假定的 host 进入控制环境 LXC，也不得使用猜测的 infrastructure API。
2. 目标 control environment 可用后，在接触已安装的 client、一次性 control script、configuration 或 native unit 前保持 admission drained。
   如果无法证明 drain state，保持 control service stopped，并将 admission 视为 closed。
3. 原子恢复一个已批准 release manifest 的 client/control/unit artifact 和规范 configuration，并保持受保护的 ownership 和 mode。
   原位恢复已有 state database 和 journal；
   不得在旧 database 旁初始化新的空 database，也不得为了适配旧 record 而降级 protocol。
4. 恢复或验证 native expiry/reconciliation unit 及其 timer directory。
   不能仅凭 unit file 声称完成恢复：仍必须 reconciliation state database、native instance、mapping 和 generation metadata。
5. 恢复或验证 `agent-vm-deployd.service`、其受保护 socket 和独立部署数据库。
   允许部署转换前，必须重新观测两个槽位。
6. 执行只读健康和清单检查：`agent-vm doctor`、`agent-vm admin status`、`agent-vm admin session list`、`agent-vm admin reconcile` 和 `agent-vm-deploy status --json`。
   除非显式提供 `--apply`，reconcile command 都是 dry-run。

常驻 scheduler 将 reconcile 与 cache age-GC 保持为独立的 single-flight lane。
每轮最多处理 16 个 task 或运行 2 秒，并在 additive `maintenance_cursor` meta record 中保存 restart cursor 和 retry backoff。
缺少 cursor 时任务立即到期。
不得删除或手工修改 cursor 来强制 cleanup；
恢复时必须与 state database 和 operation journal 一起保留。
历史 timer operation rows 仍可检查和恢复，但正常 scheduler tick 不再创建新的 timer rows。

### Pending operation 与 generation 对账

本机 client journal 和 control `operations` table 是 mutation 的 identity record。
Transport timeout 或 `outcome: pending` 表示 native effect 不确定，绝不是成功信号。

- 将原始 `operation_id`、request payload 和 generation 一起保留。
  绝不创建替代 ID、修改 generation，或把不确定的 native effect 作为新 intent replay。
- 在提交任何其他操作前，检查 `status`、`admin status`、`admin session list` 和 dry-run reconciliation result。
  Completed 或 error record 只有在使用原始 operation ID 和完全相同 request 时才能 replay；
  pending record 必须保持 blocked，直到 native state 明确。
- 对每个 durable task 对比其 session、task identity、generation、state、lease deadline、resource reservation、native instance ownership、native status、port 和 timer token。
  Generation mismatch、record 缺失、foreign identity 或无法执行 inspection 都是 stop condition。
- 将 `native_missing` 视为有界 observation。
  它不是 lifecycle state，也不足以单独删除 task：terminal absence 还必须有匹配的 destroy journal、generation tombstone、worker quiescence 和精确 absence proof。
  包含 `partial`、`unknown` 或 `observation_consistent=false` 的 page 保持 unverified。
- 只有 dry-run 确认 ownership、generation、lease state 以及 native cleanup/rearm action 全部正确时，才能应用 `agent-vm admin reconcile --apply`。
  确认其 native instance 和 port 均不存在后，reconciliation 可以验证并修复 resource/reservation state malformed 或不一致且非零的 `absent` record；
  也可以关闭 incomplete cleanup 或 rearm 当前 generation。
  不得制造 generation，也不得重新打开 stale mapping。
- 按现有合同保持 effective lease 可用于 status、retrieval、renewal 和 release。
  带 stopped 或未经验证 guest 的 effective lease 属于 unavailable；
  不得推断为 OOM，也不得自动 restart。

  宿主机重启后，ownership 与代次已核对且状态确认为 `Stopped` 的 active guest 保持 unavailable（`guest_available=false`），
  由 owner 显式 `restart`、`release` 或 `destroy`；它不单独关闭无关 admission。
  pinned task 按[VM 保留 ADR](../../adr/0056-agent-vm-vm-hold-and-lease-bands.md)跳过重启核对。
  native 身份不匹配、状态不可读或处于过渡态时仍属于 stop condition，准入必须保持关闭。

`worker` 为 `starting`、`start_attempted` 为 true 且没有 pid、process group 与 start time 的 pending row 属于同一类无法重派的记录：重放已越过 native barrier 的意图不可行，也没有目标围栏可以拒绝它。维护 lane 会在驻留 authority 证明没有存活子进程、Incus 没有后台操作之后自动把它记为 `error` 的 `operation_outcome_unknown`，并保留 worker 证据与静止依据；启动恢复使用同一判定。`destroy` 除外：它只在启动恢复中按目标已进入 `deleting` 且 release drain 由本次交接持有的 rearm 路径处理，维护轮不会终结它。这是终态写入，不重放原生意图，也不需要手工编辑 state database。准入仍按无失败扫描周期的既有规则恢复；deployd 的静止检查只看 `pending` 与 in-flight，因此该记录不再阻止 `stage`。

该记录不阻塞准入，但它声明「原生效果可能已经发生」，所以 SQLite 到 rqlite 的迁移闸门会把它计为未决输入：运维者按上述核对步骤确认该会话的 task、native instance、port 与 lease 后，先用 `agent-vm admin reconcile-history --operation-ids ID[,ID...] --reason TEXT` 预览（只读预览不需要 session），确认选择的记录和原生静止证据无误后再加 `--apply` 打上 `_historical_reconciled` 标记，然后继续迁移或发布；`--apply` 需要一个 session 定位本地幂等日志，选项名、逗号分隔列表、字符上限和字段合同以[客户端 CLI 接口](contracts/cli.md)为单一来源。带进程身份、或无法证明静止的行不会自动终结，必须继续保持 `pending` 并保持准入关闭。

### 重新开放 admission

只有在目标 control environment 观测到以下全部条件后，才能恢复 admission：

- 已批准的 release manifest、兼容的 client/control artifact、规范 configuration、database/journal、ownership/mode 和 native unit 存在且可读。
- `doctor` 报告 component health，control database 可写，已配置的 CT-local Incus pool filesystem 可测量，并且 image/project/network/ACL policy 已验证。
- 每个 task 和 port record 要么已 reconciliation 到已确认的 native state，要么明确保持 blocked；
  不得静默忽略 pending operation、generation mismatch、unknown resource、partial resize 或 cleanup transition。
- 已恢复 generation 的必需 timer 和 expiry/reconciliation behavior 已验证，不能用猜测的 host 或 storage provenance 替代缺失证据。

只有这样，获授权的运维者才能按[维护 drain 与恢复](../../../deploy/docs/maintenance.md)以原 owner 会话运行 `agent-vm admin drain exit`，并立即重复 `agent-vm doctor` 和 `agent-vm admin status`。当前控制器要求退出会话以 `release-` 开头并匹配保存的 owner；独立维护应在进入时就保存唯一的 `release-maintenance-<unique-id>`，不能假定普通会话可自行退出。发布事务持有的 drain 必须由原事务恢复；来源不明或 owner 冲突时不得换名接管。退出后还要确认 Deployd 观测新鲜一致、活动槽位 `traffic_accepting=true` 且 `draining=false`。
任何检查失败都必须保持 admission drained。
`admin gc --apply`、`destroy`、cache deletion 或大范围 port/conntrack cleanup 都不能替代 state recovery。

### 状态缺失必须停止（Missing state is a hard stop）

如果 state database、operation journal、generation record、受保护 configuration 或权威 native inventory 缺失、损坏或不一致，停止控制面并保留剩余数据（Missing state is a hard stop）。
不得猜测 ownership（Do not guess ownership）、重置 generation、创建新的 state database、重新 acquire session、删除 cache 或全局清理 mapping；
不得删除 Incus instance（Do not delete an Incus instance）。

继续操作所需的最低证据包括：control entry 与控制环境 LXC 之间的 owner-authorized mapping、匹配的 state/config backup、已安装 revision/checksum、目标 Incus project/pool，以及能够证明 task ownership 和 generation 的 native inventory。
缺少这些证据时，物理/虚拟宿主来源和 rebuild path 都是 blocker；
正确结果应是 incident report，而不是 cleanup 或 admission。

## 控制面发布与兼容性

当前蓝绿发布由发布器和槽位外 Deployd 自动执行；
运维者可以通过本机 `agent-vm-deploy` CLI 查看状态、提交事务或处理 `needs_recovery`，不需要手工完成状态迁移。
Release manifest 覆盖客户端、槽位二进制文件、deployd/systemd 资源、来源 revision、精确校验和、协议，以及每个操作的请求/响应/语义兼容性。
它排除部署配置、凭据、连接材料、业务和部署状态数据库、WAL/journal、lock、Incus 容器数据和 guest image。
SSH 仍是旧版兼容传输，不是当前部署事务的权威。

正常事务依次为 `stage`、`standby_validation`、`controller_handoff`、`traffic_enable`、`active_switch`、`drain_old`、`quiescence` 和 `finalize`。
普通蓝绿阶段只处理服务产物、槽位角色、流量和 native worker 收敛；
不执行状态迁移、rqlite backup restore、业务数据库替换或状态后端 endpoint 切换。
只有首次部署的独立 `migrate` 事务执行一次历史 SQLite 到 rqlite 的自动切换；运行时不再提供 SQLite 回滚路径。
候选槽位在当前槽位保持 active 时启动并验证。
交接期间两个槽位进程可以存活，但只能有一个槽位持有控制器主权。
排空会停止旧槽位的新流量，并等待在途请求、pending operation、native worker 和 scheduler work 收敛；
不能强制终止它们。

旧客户端只有在 manifest 声明动作兼容时才能继续使用该动作，response 会携带结构化兼容警告。
未知 action、不兼容的 protocol/schema/semantic 或未验证产物必须在产生副作用前失败。
激活前失败保持当前槽位和 active 链接不变。
激活后健康或 quiescence 失败允许通过 deployd 向上一个已验证槽位执行一次有界 rollback；
rollback 失败时保持部署和业务 admission fenced，不能改写 state、generation 或 uncertain operation。

恢复 finalize 不是对旧阶段记录的盲目重放。
Deployd 必须重新确认目标槽位、撤销旧槽位的 controller 和 traffic role，完成排空与 quiescence，并确认旧槽位已经停止；
之后才能重新授予目标槽位 role、恢复流量并持久化 finalize。
撤销、停止或观测失败时，事务保持 `needs_recovery`，两个槽位都必须 hard-fence。

## 稀疏磁盘与故障域

Agent VM disk admission 不会为每个 container 预留完整请求的 rootfs allocation（does not reserve the full requested rootfs allocation）。
Incus container root filesystem 可以是 sparse。
Admission 使用配置的 CT-local Incus pool filesystem 测得的 free space、配置的 low/target watermark、request cost 和 durable reservation；
stopped cache 会消耗 disk，但不消耗 CPU 或 memory allocation budget。
因此 rootfs limit 是 allocation limit，不承诺物理上已经预留对应 capacity。

这里的固定合同名称是 `configured CT-local Incus pool filesystem` 和 `separate logical failure domains`；
前者指配置指定且可测量的 CT-local pool filesystem，后者指 control state 与 container data 的逻辑隔离，不宣称物理磁盘隔离。

控制面由 state database、WAL/journal、operation/audit record、规范 configuration、lock 和 native timer asset 组成。
Container data 由 Incus instance metadata、sparse backing storage、guest filesystem 和 stopped cache 组成。
它们是不同的逻辑故障域和 ownership/recovery domain，但不承诺部署使用不同的物理 disk 或独立的底层 storage。

CT-local Incus pool 的 ENOSPC 或 I/O failure 可能阻止 sparse growth、创建新 container、恢复 cache 或扩展 guest filesystem。
Disk admission 在测量缺失、无效或低于配置的 disk threshold 时必须拒绝新 demand；
不得驱逐已有 effective lease。
CT memory pressure 单独报告，不拒绝逻辑上可用的 memory reservation。
Partial native change 在 inspection 和显式 recovery 或 release 前，保留其 conservative reservation 和 error detail。

CPU overselling 有独立的 startup-schedulability boundary。
批准的 overcommit deployment policy 将 `cpu_startup_pressure_full_avg10_percent` 设置为 `50`；
只有 projected CPU 超过 CT-visible CPU capacity 且已验证的 CPU PSI `full.avg10` 达到该 threshold 时，才以 `resource_pressure` 拒绝新的 boot。
该检查发生在 restart 停止已有 guest 之前，不改变 logical CPU limit，也不停止 effective lease。
`some.avg10` 和 `full.avg10` 是 pressure observation，不是 CPU utilization 或 allocation count。
PSI sample 缺失时报告 observation failure，绝不能转换为零。
公共示例仍可配置；
在验证已安装配置前，不得把它当作现网部署使用特定 threshold 的证据。

Control-state filesystem 的 ENOSPC 或 I/O failure 更为根本：如果无法持久记录，就不能信任 operation identity、generation、cleanup 和 timer decision。
保持 admission closed，停止依赖 durable state 的 mutation 和 cleanup，保留 database/journal，并在 reconciliation 前恢复可写的 control storage。
不能仅因 Incus daemon 有响应，就推断 container data 安全；
existing effective lease must not be evicted。

Guest-level ENOSPC 是独立观测（Guest-level ENOSPC is a separate observation）：guest command 可能失败，而控制面和 CT pool 仍然健康。
保留 command error 和 lease state，并使用正常 retrieval/release 规则；
不得把 guest ENOSPC 报告为 CT filesystem 或下层宿主机已满的证明。

Container rootfs growth 在 rootfs mutation 后是独立的 fail-closed boundary（separate fail-closed boundary after the container rootfs mutation）。
改变 guest 前记录 capability 和 topology evidence（Before changing the guest, record capability and topology evidence），并要求 Incus storage/profile path 能够执行和验证请求的 rootfs limit（Incus storage/profile path that can enforce and verify the requested rootfs limit）；
root filesystem 已达到请求 rootfs capacity 至少 95% 时视为幂等成功（already at least 95% of the requested rootfs capacity is an idempotent success）。
只有分类为 busy 或 stale-filesystem 的 failure 才能获得一次有界 reread 和 settle retry（one bounded reread and settle retry）。
Guest command diagnostic 只保留 stdout prefix 和 stderr tail，并在 structured error 中保留原始 guest phase、command、return code、存在时的 truncation flag、command timeout 时的 process-group cleanup evidence（process-group cleanup evidence on command timeout）、capacity evidence 以及有界 attempt/retry chain（bounded attempt/retry chain）。

如果 acquire 无法验证 guest root growth，不得保留 active lease 或 SSH mapping。
Cleanup 将 record 留在正常可 retry 的 cached 或 cleanup transition，并记录 `acquire_partial` detail；
重试同一 operation 前先检查 guest 和 durable state。

本合同的任何部分都不能阻止所有 ENOSPC condition，也不为已过期 lease 提供 recovery guarantee。
它只定义在 capacity 或 provenance 无法验证时的安全 admission 和停止行为。

## 容量与清单观测

使用 `agent-vm admin metrics` 作为 logical admission、CT-visible capacity、pressure、disk readiness、operation outcome、image-unpack failure、warning、新鲜度和 task-state count 的聚合来源。
使用 `agent-vm admin status` 作为 per-task state、native status、guest availability、resource、lease expiry、SSH mapping 和 structured last-error code/phase 的有界清单来源。
两个 action 都是只读的；
`agent-vm-deployd` 的 Prometheus scrape 不得修改 lease 或 native state。

容量视图必须分别展示 CPU、memory 和 disk 的 `allocated`、`reserved`、`allocated_and_reserved`、逻辑 `remaining` 和逻辑 `limit`，并同时展示 CT-visible capacity 和 runtime pressure。
它还必须展示 policy default request/cost，以及两个 snapshot estimate：logical default-container slots 和 current startable default-container slots。
第一个值根据已验证的 CPU、memory 和 physical-disk headroom ratio 的最小值计算；
第二个值应用当前 CT CPU capacity 和 startup-pressure gate 计算。
输入未验证时省略对应估算，绝不能称为 native maximum 或 safe maximum。

清单视图覆盖 active、preparing、closing、deleting、failed、cached 和 absent row。
先排序 active 和 transitional work，再排序 failed cleanup，最后排序 cached/absent；
cached row 默认折叠，并提供 state filter。
保留 identifier、state、有界 resource、lease/mapping state 和 error code/phase，但省略 raw error text、凭据和部署 filesystem path。
每次成功 scrape 后删除 stale per-task series；
任一只读来源无法读取或解析时，暴露 `up=0` 和 freshness failure。

## 镜像验收运行模式

正式 guest 创建采用配置的 lifecycle profile；临时镜像验收从该 profile 仅读取特权、nesting、UID/GID 映射及 mknod/setxattr interception 设置。验收使用 `--no-profiles`，仅附带自己的 root disk，不继承生产网卡、宿主挂载或凭据；不得通过隐式切换运行模式来表达资源隔离。不同部署可以选择特权或非特权 profile，均应按相同模式完成镜像适用性与 Docker/SSH 验收。

验收实例以 `ephemeral` 创建并写入 `user.agent-vm.image-check=<fingerprint>`，因此停机后由 Incus 回收；超出 2 分钟验收预算的实例由 age-GC 通道的清扫回收。清扫只在持有镜像存储锁时执行，只删除名字前缀与标记同时成立、标记值合法、年龄至少 15 分钟的实例，单轮最多 8 个且最多每小时一次。前缀相符但缺少合法标记的实例只会被记录为未归属，不会被删除。旧版本遗留、没有标记的实例需要人工核对后显式删除：

```sh
incus --project "$AGENT_VM_PROJECT" list --format csv -c ns | grep '^agent-vm-image-check-'
incus --project "$AGENT_VM_PROJECT" config show <instance>
incus --project "$AGENT_VM_PROJECT" info <instance>
```

`$AGENT_VM_PROJECT` 是本部署配置的 Incus project 名称。删除前必须同时满足：实例没有任何 `user.agent-vm.*` 键，未出现在 `agent-vm admin status` 的 task/lease 清单中，创建时间已超过清扫使用的 15 分钟阈值，且当前没有镜像导入或验收持有存储围栏。旧版本正在执行的验收实例同样没有标记，忽略创建时间与围栏条件会删掉一个活着的实例。还要先用 `incus --project "$AGENT_VM_PROJECT" storage volume list` 核对它占用的池卷。

在明确授权的 Linux/Incus 运维环境执行以下集成测试。project、pool 和逗号分隔的镜像完整 fingerprint 必须由该环境的真实配置提供。测试只创建和清理自己的临时验收实例，不修改默认镜像或应用镜像目录。

```sh
AGENT_VM_TEST_INCUS_PROJECT="$IMAGE_TEST_PROJECT" \
AGENT_VM_TEST_INCUS_POOL="$IMAGE_TEST_POOL" \
AGENT_VM_TEST_INCUS_PROFILE="$IMAGE_TEST_PROFILE" \
AGENT_VM_TEST_PRIVILEGED="$IMAGE_TEST_PRIVILEGED" \
AGENT_VM_TEST_IMAGE_FINGERPRINTS="$IMAGE_TEST_FINGERPRINTS" \
go -C skills/agent-vm-ops/control test ./internal/native \
  -run '^TestIncusImageVerificationIntegration$' -v -timeout 10m
```

测试检查实际实例的权限、nesting、autostart、空 profile 和仅 root disk 的设备集合，再调用管理端的 `VerifyImage` 执行有界启动和工具适用性检查。此测试不替代 SSH 登录和 guest 内 Docker 工作负载验收，也不构成外层宿主权限变更授权。

## 相关合同

- [Native Incus Agent VM 规格](SPEC.md)
- [Agent VM CLI 合同](contracts/cli.md)
- [Native 部署边界](../../../skills/agent-vm-ops/references/deployment.md)
- [Agent VM 拓扑与恢复边界](../../adr/0028-agent-vm-topology-recovery-boundary.md)
- [Agent VM 控制面更新边界](../../adr/0030-agent-vm-control-plane-update-boundary.md)
- [Agent VM 部署控制器](../../adr/0045-agent-vm-deployment-controller.md)
- [Agent VM 观测合同](contracts/observability.md)
- [部署控制器合同](contracts/deployment-controller.md)
