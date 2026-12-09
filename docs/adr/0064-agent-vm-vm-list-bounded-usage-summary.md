# ADR 0064：管理台 VM 列表的 bounded usage summary

状态：已接受。细化 [ADR 0062](0062-agent-vm-per-vm-runtime-observation.md) 的列表边界：详情观测端点继续保留；列表可以显式请求有界 usage summary，但不得退化为逐行无界原生查询。

## 背景

管理台的 VM 列表要升级为桌面表格，并在每行同时显示**资源分配**与**运行时使用量**。现有 `GET /api/v1/vms` 只返回分配资源、租约、保留和端口；使用量只能逐 VM 调用 `GET /api/v1/vms/{task_id}/observation`，底层是 Incus 原生状态与 guest 指标观测。

如果前端为当前页每一行各发一次详情观测，会产生 N+1 原生查询；如果为了表格把观测做成无界并发，会挤压控制面的原生读取预算；如果把未观测值补成 0，操作者会把“没有观测”误读成“没有使用”。另一方面，按 usage 做全局排序需要先观测所有 VM 才能确定第一页，这与按页 bounded 观测直接冲突。

## 决策

1. **列表接口显式请求 usage。** `GET /api/v1/vms` 增加 `include=usage`；不请求时保持现状，不执行任何原生观测，`usage` 缺省或为 `null`。请求时每个 item 增加 `usage` 对象：
   - `state`：`available`、`missing`、`failed`、`unverified`、`unavailable`；`stale` 由前端按 `observed_at` 与 `stale_after_seconds` 派生；
   - `observed_at`、`stale_after_seconds`、`safe_code`；
   - `cpu_usage_percent`、`memory_used_bytes`、`disk_used_bytes`，沿用详情观测的 observed 形状。
   页面增加 `usage_partial`、`usage_unavailable` 标志。

2. **服务端有界 fan-out。** usage summary 最多 8 并发、每 task 2 秒、整页 8 秒；按 `task_id + generation` 在进程内缓存 5 秒。只对 `active` task 发起观测；`cached`、`absent`、`closing`、`deleting` 等状态直接返回 `usage.state="unavailable"` 和稳定 safe code，不调用原生边界。`preparing`/`failed` 是否观测由同一规则决定：没有运行中的工作环境就不观测。客户端取消使用 `observation_canceled`，等待 semaphore 到整页 deadline 使用 `observation_deferred`；两者都不缓存为失败。

3. **部分失败是正常结果。** 单个 VM 观测失败、超时或归属无法验证时，HTTP 仍返回 200；该行 `usage.state` 为 `failed`/`missing`/`unverified`/`unavailable`，页面带 `usage_partial=true`。只有无 observer，或当前页有 active 行且全部未产生 observed summary 时才返回页面级 `usage_unavailable=true`，不把整页变成 503，也不补零。`stale` 同样置 `usage_partial=true`，但仍按已观测处理，不标记 unavailable；页面文案覆盖“过期或不可用”，不把 stale 描述成从未观测。

4. **usage 列只展示，不做全局排序。** v1 的服务端排序只覆盖 durable 列：`task_id`、`session_id`、`state`、CPU/内存/磁盘分配、`updated_at`、`lease_expires_at`。usage 列不排序；如果未来需要全局 usage 排序，必须先建立全量 usage 缓存，不能把“仅当前页排序”伪装成全局顺序。

5. **durable 排序不迁移 schema。** `sort`/`order` 使用白名单；资源列用 `json_extract(resources_json, '$.cpu|$.memory_mib|$.disk_gib')`，时间列用 `julianday(...)`，所有排序以 `task_id` 做稳定 tie-breaker；cursor 编码 `(sort_key, order, sort_value, null_rank, task_id)`。缺失资源 key 或无法解析的 lease 值按 NULL 排最后；lease cursor 的 null 判定使用 `julianday`，与 SQLite 排序一致。非法 sort/order/cursor 返回 400；缺 `value` 的 cursor 在进入存储层前被拒绝。

6. **详情观测端点不变。** `GET /api/v1/vms/{task_id}/observation` 继续返回完整指标；列表 summary 只是它的有界子集，不新增历史、趋势或准入依据。CPU 百分比仍由服务端两次采样计算，首次采样保持 `unverified`。

7. **管理台显示规则。** 表格资源单元格顺序为 **使用 / 分配**；分配值始终显示，usage 缺失显示 `—` 并带 unverified/stale 标记，不画伪造的进度条。宽视口保留左右布局，中视口用 drawer，移动端进入独立详情页；详情统一使用 `/vms/:taskId` 路由。组合列“Lease / updated”按 `updated_at` 排序，`lease_expires_at` 排序保留给 API 客户端。drawer 的 Escape 在 action dialog 打开时让 dialog 处理，focus trap 在每次 Tab 时重新计算；action dialog 位于 drawer 之上；移动端列表使用 `listitem` 结构。

## 取舍

选择 `include=usage` 而不是 N+1：代价是列表请求在请求 usage 时最多增加 8 秒延迟，并可能返回部分未观测行；收益是把原生读取限制在按页预算内，不随页面行数或刷新频率放大。

选择“usage 不排序”而不是“仅当前页排序”：代价是表格不能按使用量做全局排序；收益是不把页内顺序伪装成跨页事实。全局 usage 排序需要后台全量观测缓存，属于新的子系统，v1 不引入。

选择 SQL 表达式而不是 denormalized 排序列：代价是排序查询依赖 SQLite JSON/时间函数；收益是避免 schema migration 和双写一致性。排序键被白名单限制，cursor 不暴露 SQL。

## 验证

Go 测试覆盖：`include=usage` 的有无、8 路并发上限、单行 2 秒超时、按 `task_id+generation` 的 5 秒缓存、只观测 active task、单行失败、取消请求不缓存、无 observer 时的 `usage_unavailable`、`usage_partial` 与不补零、stale 与 null metric 的 partial、durable 排序的白名单、`json_extract`/`julianday`、缺失资源 key 与不可解析 lease 的 NULL 分页、非规范 lease cursor 翻页、`(sort_key, order, sort_value, null_rank, task_id)` cursor、缺 value 与错误类型 cursor 的 400。整页 8 秒预算由请求 context 实现；单测覆盖单行 2 秒，未单独计时整页 deadline。Web 测试覆盖：按分配排序与 `aria-sort`、使用 / 分配显示且不伪造零值、partial banner、中视口 drawer 与 action dialog Escape、移动端 listitem 与详情返回、非法 URL filter 归一化、`q=all` 保留、action 选择变更清理、深链接列表失败、移动 recovery notice。Storybook 覆盖默认、按内存排序、中视口 drawer 和移动端详情；Playwright 执行新 story 的交互与表格 axe 检查；`ui-visual-evidence` 覆盖 1440/1024/390 与宽视口明暗主题。管理 API contract 与 examples 同步增加 `usage`、`usage_partial`、`usage_unavailable`；`sort`/`order` 与 cursor 语义由 OpenAPI 维护。
