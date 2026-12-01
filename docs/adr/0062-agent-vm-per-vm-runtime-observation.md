# ADR 0062：管理台 per-VM 运行时观测

状态：已接受。

## 背景

管理台的 VM 详情需要回答“这个工作环境现在实际用了多少资源”，而现有 `GET /api/v1/vms` 只返回分配资源、租约、保留和端口；`native_state` 与 `guest_availability` 在该接口中固定为 `unknown`。容量与清单观测合同（[ADR 0033](0033-agent-vm-capacity-and-inventory-observability.md)、[观测合同](../specs/agent-vm/contracts/observability.md)）面向 Deployd、Prometheus 和 Grafana，提供聚合容量与有界清单，不提供单个 VM 的即时光标指标。

如果为了详情性能把原生状态查询塞进 VM 列表，会产生逐任务原生查询和 N+1 延迟；如果伪造零值，操作者会把“未观测”误读成“没有使用”。如果持久化浏览器专用的时间序列，又会引入新的采样、保留和权限边界。

## 决策

管理 API 增加详情专用的只读端点：

`GET /api/v1/vms/{task_id}/observation`

该端点继续由 `observe_admin` capability 保护，不新增 Token scope。列表接口保持不变，不得为每一行查询原生状态。

端点返回一次有界的 Incus 实例状态观测：

- 顶层：`task_id`、`generation`、`observation_state`、`observed_at`、`stale_after_seconds`、`native_state`、`guest_available`、`safe_code`。
- `metrics`：`cpu_usage_percent`、`memory_used_bytes`、`memory_peak_bytes`、`disk_used_bytes`、`network_received_bytes`、`network_sent_bytes`、`process_count`。
- 每个指标使用既有观测形状；缺失值保持 `null` 和 `unverified`，绝不转成零。
- `observation_state` 只返回 `available`、`missing`、`failed` 或 `unverified`；`stale` 由浏览器根据 `observed_at`、`stale_after_seconds` 和最后一次成功数据判定。
- 只有 durable task 行不存在时返回 `404`；原生实例缺失、查询失败或归属无法验证都作为观测结果返回，不伪装成健康值。

查询前必须验证实例名称、project、task、session 和 generation 的归属。每个原生读取使用 2 秒上限；不返回原始命令输出、路径、凭据或内部错误。

CPU 使用率需要两次原生采样：服务端按 task 与 generation 在进程内保存上一次 `cpu.usage` 样本，使用 `ΔCPU时间 ÷ 墙钟时间 ÷ 分配 vCPU × 100%` 计算。缓存 TTL 为 60 秒，generation 变化即失效；它是显示辅助状态，不持久化、不参与准入、不推进 epoch。首次采样保持 `unverified`，由界面显示“采样中”。

`stale_after_seconds` 固定为 30。浏览器只在详情“性能指标”标签打开时每 10 秒拉取；切换标签或取消选择即停止。刷新失败时保留最后一次成功观测并显示失败原因；超过 30 秒后标为过期，不显示伪造的零值。该观测不提供历史、趋势或后端时间序列；历史与聚合继续由 Prometheus/Grafana 负责。

管理台使用 additive `hold=held|unheld` 查询参数筛选保留；`lease_state` 的 `effective`、`expired`、`absent`、`unknown` 排除保留中的 VM，而 `lease_state=pinned` 继续作为 ADR 0056 的兼容选择器返回保留中的 VM。管理台在界面上将保留显示为独立保护状态，但不改变该 wire 值。

## 取舍

详情专用端点避免列表 N+1，并允许只在需要时执行原生读取；代价是详情首次打开必须等待一次原生查询，且 CPU 百分比在第一次轮询后才有值。进程内采样缓存让两个活动槽位各自从空开始，但它不是权威时间序列，也不影响准入或操作。

不提供浏览器时间序列保持“点观测”的边界，避免把易失的前端采样误当成历史证据；操作者需要趋势时应使用已受保护的 Deployd `/metrics` 和 Grafana。不把指标写入准入依据，确保上层调度仍以持久租约、资源和原生生命周期为准。

## 验证

Go 测试覆盖原生状态字段解析、缺失值与负值、归属校验、原生失败、实例缺失、CPU 两次采样、无零填充和端点 capability。Web 测试覆盖 tabs、默认/重置行为、性能指标可用/采样中/失败/过期状态、保留块和独立保留筛选。演示与真实管理 API 共用相同视图模型，但不访问原生边界。变更触及原生读取时，在 session-owned Agent VM 运行 race、process-tree 和 isolated Incus/systemd 检查。
