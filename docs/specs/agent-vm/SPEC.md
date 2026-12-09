# 原生 Incus Agent VM

客户端组件的职责、依赖与待审查问题见[客户端设计与审查](CLIENT.md)；命令行接口见[客户端 CLI 接口](contracts/cli.md)，双方协议的中文阅读入口见[客户端与控制端通信协议](contracts/control-protocol.md)。审查问题不等同于已经实现或批准的需求变更。

本文是 Agent VM 主题的规范设计文档和长期需求合同。状态后端迁移、恢复材料保留和蓝绿边界以 `REQ-AGENT-VM-028` 及其关联合同为准，部署控制器边界以 `REQ-AGENT-VM-031` 及其关联合同为准。相关 ADR 只记录决策背景、技术取舍和被否决方案，不替代本规范。

## Context and Scope

本文定义在已配置的 Incus 控制环境中管理 Linux 容器所需的客户端和控制进程。公共仓库记录生命周期合同并提供实现；部署方通过显式配置提供 Incus 项目、容器镜像、网络、地址池、存储路径、状态数据库和控制地址。

设计不包含公共代理服务、任意 HTTP 网关、客户端轮询、隐式保活、共享宿主工作区、导出归档，也不保证租约到期后资源仍然有效。目标控制环境在每个蓝绿槽位运行一个受保护的 Go 常驻服务，并在槽位外运行 Deployd（`agent-vm-deployd`）；它们的内部 UDS API 都是实现边界，不是公共客户端入口。槽位服务拥有业务生命周期状态和原生操作；Deployd 只负责部署事务、槽位观测以及控制器和流量协调。普通蓝绿事务不写业务状态或 rqlite，只有首次部署的固定 `migrate` 事务可以一次性将旧版 SQLite 状态导入 rqlite。内置管理控制台和 Agent 直连接口由活动服务通过项目 Caddy 入口提供，二者都不得暴露任意内部控制路由。当前检出已实现协议 4、UDS、双槽位 Go 服务、槽位外 Deployd 和 SSH request adapter；具体 OIDC、Caddy、浏览器 API、Agent 直连接口、地址、证书和 rqlite 运行拓扑仍由部署配置提供，不能从仓库实现推断为已部署。

部署拓扑分为四层：本机 Codex 客户端访问已配置的 Agent VM 控制入口；控制环境运行在已观测的控制环境 LXC 内；控制环境通过 Incus 管理按会话分配的系统容器；该 LXC 下方的物理或虚拟承载来源不属于已验证的公共边界。控制入口只是访问路径，不能证明底层宿主机身份，也不代表拥有其重建权限。具体地址和实时资源清单保存在受保护的部署记录中。

## 会话与传输

按会话作用域发送的请求必须携带 `session_id`；无会话的只读 `admin-metrics` 请求不携带该字段，并拒绝 `session_id` 和 `operation_id`。对于会话操作，CLI 优先使用显式的 `--session-id`，其次使用 `AGENT_VM_SESSION_ID`。缺少会话标识时，必须在任何远程写入前返回 `missing_session`。会话标识用于选择受管资源，不承担身份认证或用户与资源的归属关系。客户端通过配置的控制路径发送带版本的 JSON 请求，并输出 JSON 响应；诊断信息写入标准错误流。客户端通过正式 release manifest 选择 `go-request` 或 HTTPS 传输，发送带版本的 JSON 请求并输出 JSON 响应；诊断信息写入标准错误流。SSH profile 通过远端 Go request adapter 经受保护的控制 UDS 发送同一请求体。缺少或损坏 manifest 时客户端必须 fail closed。

客户端和控制服务都必须使用协议 4。变更请求包含操作 ID 和租约代次。控制服务持久化请求与结果，拒绝不兼容或冲突的重试，绝不自动重放结果不确定的原生变更。目标 HTTPS 直连入口是 `POST /agent/v1/control`，使用不透明的 Bearer Token 和相同的协议 4 请求体；统一服务还通过[管理 API](contracts/management-api.yaml)和[Token API](contracts/token-api.md)提供独立版本的浏览器合同。增加这些 API 不改变 CLI 协议 4；规范中的目标描述本身也不能证明当前检出已经提供对应服务。

## 生命周期

控制面生命周期、lease 丢失、operation journal 状态、generation 对账和 scoped recovery 的统一设计见[控制面生命周期与恢复设计](CONTROL-PLANE-LIFECYCLE-RECOVERY.md)；本文定义总体需求，该文定义跨组件状态约束。

每个会话至多占用一个受管容器槽位，包括 `preparing`、`stopping`、`deleting` 和 `cached` 状态。每个任务记录创建来宾时固定的容器镜像指纹。只有指纹仍与当前固定镜像一致时，`acquire` 才能创建来宾或复用已停止的缓存；缓存过时时，必须在产生原生影响前返回 `cache_stale`，由运维者显式执行 `destroy`，后续 `acquire` 才能用当前镜像创建来宾。`acquire` 记录新的代次，并在有界的单调时钟时间预算内等待容器运行且 IPv4 就绪。如果无关的租约到期清理短暂暴露过渡状态的原生实例，`acquire` 可以在独立的 30 秒准入收敛预算内等待，轮询间隔不少于 250 毫秒，并让同一操作保持待完成状态；只有这一明确的过渡条件允许重试，其他未验证状态都必须拒绝继续。租约到期和 `release` 会撤销访问权，只移除属于该任务和会话的映射，并在槽位可复用前停止来宾。已停止容器的根文件系统可以作为可回收缓存保留，但不提供恢复保证。

新建来宾在原生初始化请求中接收受管标记、任务、会话和代次等身份元数据。初始化失败或结果不确定时，不得据此认领已有的未标记实例。只有确认实例不存在，且同一会话的原生工作进程已经清空后，恢复流程才能回收失败的初始化；原生不存在响应必须明确标识请求的实例和项目，不确定或无关的查询失败不能证明资源不存在。身份、代次或原生查询不确定时，必须保留任务和资源预留。清理仍存在的实例前，也必须等待同一会话中尚未确认结束的工作进程。缓存来宾必须携带当前代次；已验证但属于前一代次的来宾必须保留资源预留，直到代次差异得到安全核对。每次 `acquire` 都要在原生工作开始前持久化任务身份和代次，以区分重建的会话与旧操作。已验证且相互独立的获取记录可以在其他任务仍被阻塞时完成核对，但不得因此重新开放准入。正在执行的 `acquire` 不能由孤立操作恢复流程完成；绑定的待完成获取操作必须匹配其身份和代次。任务关闭期间，恢复流程通过相同的工作进程和身份检查后，保留已验证的待完成销毁意图。旧版未绑定请求必须匹配当前或紧接之前的代次。旧版启动中的获取操作，只有在同一会话的全部待完成操作也都尚未进入状态转换时，才能在转换前完成。已完成但属于更旧代次的获取操作仍独立保持待完成，并满足以下条件之一：缓存任务保留请求代次且身份和状态已经验证；或不存在任务及代次墓碑，且原生实例已确认不存在。此前被阻塞的维护核对，只有在过渡任务清空且相关工作进程已验证不存在后，才可重试一次。被后续操作取代的获取、续租、释放、调整或重启操作，只有在后续成功的同会话操作满足以下全部条件后，才可停止阻塞准入：日志顺序和时间戳证明后续操作发生在历史请求之后，含原生工作进程时还必须晚于已保存工作进程结束时间；当前缓存任务已验证停止且身份正确；所有已保存工作进程身份均已确认不存在；控制服务 cgroup 和 Incus 后台操作均已静止。无原生副作用的续租可以不含工作进程，含工作进程时仍须完成相同身份和退出验证。原始请求和工作进程证据必须继续保留，重试应明确返回未知的历史结果，不得重放原始原生操作。对于标记为出错结束的旧版工作进程记录，恢复流程必须先验证身份和进程组，才能认定其已经退出。

续租必须显式执行并具有上限，以当前有效截止时间为基础增加时长，并受从当前时间计算的配置上限约束，不得因提前续租缩短租约。复用缓存任务时，`acquire` 未指定的资源必须保留已有记录，不能重置为新建默认值。获取、状态查询、SSH、执行和传输都不会自动续租。代次变化或租约到期后，必须拒绝迟到的就绪响应和原生结果。持久状态、锁和定时器应保证重复请求幂等，同时明确暴露未完成的清理。

原生进程观测必须容忍并发退出：被跟踪进程在 `/proc` 枚举与身份读取之间退出时，控制器应将其视为已消失，并继续有界清理。缺少进程组 ID 的 Linux 工作进程身份仍视为未验证，并继续阻塞核对。进程组发现仍受工作进程 PID 启动时间围栏保护；根进程消失后，只能保留根身份仍存在时观测到的成员，或已观测成员的后代。出现意外的同组成员时，状态必须保持未验证。正常回收且确认进程组为空的根进程可以接受；仍存在或无法验证的已观测进程组必须保持未验证。有界清理在空扫描后还要执行最终观测，并在成功前确认内核中的进程组已不存在。工作根进程消失后，也必须检查其进程组，包括在 procfs 快照之后执行内核进程组存在性检查，才能宣告工作进程消失。进程组清理以根进程的 pidfd 为身份锚点；每次非原子的进程表扫描后重新检查根身份，先向已验证成员发送信号，再处理根进程；只能通过已验证成员接纳新发现的根进程已消失的后代进程。首次无根扫描绝不认领缺少锚点的数字进程组；复用的数字 PID 或进程组也不能证明归属。快照中只有僵尸进程时，仍要刷新并执行内核进程组存在性探测；只有身份已经验证的根进程或成员才能被回收，且只有 procfs 与内核证据一致证明进程组不再存活时，才能认定其结束。原生工作进程启动前，必须先在准入之前以 `starting` 写入日志，并记录尚未尝试启动的显式标记；每次准入只记录一次启动尝试。带该标记、没有身份且不在活动中的工作进程，可以恢复为已退出；缺少标记的旧记录仍保持未验证。同一操作的每次后续启动都必须重新设置这一持久屏障；已确认的创建进程前失败记录为 `exited`，使操作可以重试。嵌套维护恢复只能绕过活动协调器尚未尝试启动的准备标记；已经尝试启动或带有身份的工作进程仍然阻塞。已经尝试但未记入日志的启动仍保持阻塞。出错的原生工作进程完成结果仍以运行状态记入日志，防止启动核对把归属不确定误认成已经结束；身份核对完成前，禁止该操作或同会话后续原生工作进程启动。只有同会话全部工作进程日志均已验证清空，包括销毁工作进程本身及已记录启动尝试的待完成获取日志，原生实例不存在的任务才能完成销毁。任务已不存在时，待完成销毁仍要求确认原生资源不存在、工作进程记录已终结，并且任务或保留的墓碑具有相同代次；缺少原生访问证据、请求仍活动、工作进程未验证或代次不确定，都会使其继续待完成。核对确认身份对应的进程已经退出后，可以重试可恢复的维护操作。没有委派的 cgroup 跟踪时，隔离进程组同时界定重新托管后代进程的归属。其他进程表读取错误仍视为失败。

## 访问与隔离

部署配置提供控制地址和宿主端口范围。代理 NAT 使用已配置的宿主地址、租用端口和固定的来宾地址。SSH 必须使用显式指定的身份文件和已知主机文件，并始终启用主机密钥校验。受管 Incus 项目必须允许所需的代理设备；配置的 ACL 必须在准入前证明对等实例隔离和宿主隔离有效。映射清理只移除精确匹配的 conntrack 条目。

## 容量与调整

容量观测仅限于已配置的 Incus 池文件系统，以及控制环境可见的 CPU 和内存边界。不支持外部存储探测或基础设施管理器检查。CPU 和内存的逻辑分配上限分别使用各自配置的超售比例；已停止的缓存只消耗磁盘。当容量测量缺失或无效、超过逻辑预留上限、磁盘准入失败、正在排空，或新的原生启动会遭遇已验证的严重 CT 本地 CPU 调度压力时，必须拒绝新增资源需求。已批准的超售部署配置将 `cpu_startup_pressure_full_avg10_percent` 设为 `50`；CPU 启动保护仅在预计分配超过 CT 可见 CPU 容量，且已验证的 `full.avg10` 达到该阈值时生效。它不会改变逻辑 CPU 上限，也不会停止有效租约。仅按预留额度执行内存准入时，CT 剩余内存偏低只产生观测和告警，不减少逻辑剩余额度，也不拒绝逻辑上限内的请求。压力期间仍允许已有租约查询、取回、续租和释放。

根文件系统分配调整要求显式允许重启，且只允许扩容。容器根文件系统扩容具有独立的后置检查：根据请求容量验证 Incus 根设备和容器可见的根文件系统容量；实际容量达到请求值的至少 95% 时，视为幂等成功。选定的存储或配置无法提供这些证据时，必须拒绝继续。只有 Incus 根设备和容器根文件系统容量都验证通过后，才能释放旧预留。对于已有文档说明的原生 balloon 超时，允许一次有界收敛重试，不允许轮询循环或第三次尝试。原生调整或根文件系统扩容部分完成时，必须保留保守的资源预留和结构化恢复状态。

## 回收与运维操作


精确过期恢复使用独立 `admin-reconcile-session` action，绑定 session、task、generation 和单个 pending acquire；只接受 request digest 与 ownership 一致且明确未尝试启动的 worker，拒绝未到期租约及同 session 的其他 pending intent。
Preview 必须只读，apply 必须持有既有跨进程维护与 session 围栏，保留原始 worker/request evidence，沿既有 release 路径关闭目标 mapping、停止 container 并保留 cache，不得重放 acquire、处理其他 session 或推进全局 maintenance cursor。
Ownership preflight 的固定只读查询必须保留 process-tree tracking，且不得占用 mutation worker identity；实际清理仍必须经过原有 native worker 启动与持久化围栏，只有确认留下 cache 才能终结目标 pending acquire。

手工垃圾回收默认只预览，不执行修改，且只选择没有有效租约、访问清理已确认完成的受管停止缓存。按时间回收的定时器和容量准入可以采用不同的有界筛选策略，但都不能删除有效租约资源、过渡资源、调整目标或状态未知的资源。基础设施操作要求单独明确授权，并使用相同的配置路径和身份检查。


## 控制面发布与兼容性

Go 控制服务继续作为 Incus 操作、持久生命周期状态、租约代次、容量准入、原生映射、观测快照和维护操作的唯一权威。进程内调度器负责租约到期、启动补偿、有界重试和缓存按时间回收；systemd 只负责启动和重启服务，不承担持久调度。定时核对和缓存回收分别使用同一时刻只执行一个任务的独立通道、增量的 `maintenance_cursor` 元数据键，每轮最多处理 16 个任务或执行 2 秒，并采用 2/4/8/16/32/60 秒的有界重试退避。游标只在任务和原生日志提交持久化后前移；失败轮次记录阶段与错误，但不越过失败任务。历史 `timer-reconcile` 和 `timer-age-gc` 日志行仍可读取和恢复，调度器周期不创建新的定时器操作。本机 `agent-vm` CLI 仍是带版本的请求客户端；发布、更新和回滚是运维者负责的部署行为，不属于公共 CLI 生命周期命令。无人值守控制面更新默认关闭。

控制面发布是一个逻辑兼容单元，包含本地客户端、兼容桥或 Go 控制二进制、systemd 单元资源、固定的 Caddy 入口服务资源和发布清单。生产格式 3 记录产品 SemVer、准确的 `source_revision`、目标平台和工具链、产物校验和与权限、协议 4，以及每个支持方向上各操作的请求、响应与语义兼容性。启用管理功能的包使用格式 4，增加持久状态读写能力、OIDC/Token/API 兼容性声明和内置管理资源。历史格式仅可由离线迁移工具读取，不能作为生产输出或运行时回滚输入。部署配置、凭据、连接材料、状态数据库及 WAL/日志、锁、Incus 容器数据和来宾镜像不属于发布包。

兼容操作可以跨不同发布修订版本继续使用，并返回结构化警告。不能根据请求能够解析就推断兼容：不支持的动作、不兼容的结构或语义变化、无效校验和或不兼容协议，必须在任何持久写入或原生影响之前失败。兼容演进必须保留既有协议合同；破坏性演进可能需要新协议和显式客户端更新。

管理状态使用带版本的能力标记，但标记是**可观测信息，不是准入条件**：发布包记录它认识的状态形态，部署控制服务不解析、不比较、不据此拒绝启动、激活或回滚。旧版本遇到不认识的标记仍然启动，差异写入状态字段与日志；降级后的数据风险由运维者判断和承担，系统不得代其设限。数据库降级仍被禁止：标记只描述事实，不用于改写或迁移已存在的数据。

## 管理控制台与 API

管理台负责已有 Agent 会话 VM、受管镜像、容量、操作历史、审计和固定系统维护动作。它不提供手工创建 VM、通用 Incus 管理、宿主或虚拟化平台管理、Shell 或 Web 终端入口。五个页面分别为概览、VM、镜像、操作与审计、系统；首次认证后进入概览。

目标浏览器 API 为同源 `/api/v1`，独立于协议 4。登录只允许 OIDC 授权码加 PKCE 流程，且 `code_challenge_method=S256`，并要求精确的签发方和主体身份、安全浏览器会话、准确的 Origin 校验以及绑定会话的 CSRF 防护。Agent 直连接口为 `/agent/v1/control`，使用不透明的 Bearer Token，绝不接受浏览器 Cookie。必需的 OIDC、Token、来源或资源限制配置不完整时，监听器必须保持禁用。[管理合同](contracts/management-api.md)、[Token API 合同](contracts/token-api.md)、[Agent API 合同](contracts/agent-api.md)和[OpenAPI 文档](contracts/management-api.yaml)定义报文结构与部署输入。当前检出包含统一 Web 服务、认证门面、公开状态入口、管理控制台组件、受控视觉证据和认证端到端测试；真实部署与隔离验收仍由发布门禁决定。

界面支持 `zh-CN` 和 `en`，优先使用已保存的偏好，其次使用浏览器语言，最后回退到英文。所有界面文案和无障碍文案都必须本地化；标识符、指纹、稳定错误码和用户填写的原因保持不变。API 返回与语言无关的值，保留观测新鲜度，将未知测量明确表示为未知，不能转换为零。

唯一管理员使用浏览器会话，机器 Token 则是独立的 Bearer 凭据。每个 Agent 请求都重新检查 Token 到期与撤销状态、作用域、目标会话、代次和原生状态；机器 Token 不预先绑定会话，可以对任意允许的目标执行获取。管理员变更使用 UUID 操作标识；已有资源变更必须携带资源版本，VM 动作还必须携带准确的会话代次。操作原因可选，提供时必须有界并写入审计，任何操作都不得强制要求提供原因。敏感变更使用绑定预览的确认令牌，统一服务在产生影响前重新验证全部前置条件。操作与审计接口保留当前管理员操作者、不具有管理员权限的带类型拒绝请求操作者，或明确标识的未知历史操作者，以及目标、可选原因、阶段和结果。不确定结果必须可查询，不得换用新的操作标识自动重放。

镜像导入只允许已配置的可信来源，以及具有大小上限的本地 Incus 容器包。完整性和 Agent VM 适用性必须独立检查。选定的默认镜像必须已经验证；管理员选择已验证的替代镜像前，原有配置中的默认镜像作为可见的旧版兼容默认值保留。已有任务与缓存保留固定的镜像指纹。控制服务必须串行处理默认选择与引用变化；默认选择只影响新会话，默认、活动、缓存、释放中、待创建或验证中的任一引用都会阻止删除。

首次管理状态迁移必须由槽位外 Deployd 自动执行，并且采用增量、事务方式，保留任务、代次、租约、端口、预留和协议 4 日志。排空完成且经验证的一次性导入使 rqlite 成为共享权威前，SQLite 继续作为唯一写入者；禁止双写、共享 SQLite 文件并发访问和数据库降级。关键读取使用线性一致性，跨行变更使用单个 rqlite 事务。[管理合同](contracts/management-api.md)、[状态迁移 ADR](../../adr/0044-agent-vm-state-migration-to-rqlite.md)和[发布合同](contracts/release.md)定义状态能力标记、旧默认值初始化、Deployd 的 `migrate` API、发布器一键激活和整包回滚规则。当前检出已经实现该迁移控制面；真实部署是否执行，仍须以 Agent VM 验收证据证明。

远程控制脚本和单元发布必须使用配置的 SSH 控制入口、运维者专用身份或权限范围受限且由 root 拥有的部署封装、私有暂存区和原子激活。不得新增 sshd、HTTP 网关、虚拟化平台路径或来宾权限。远程发布必须先激活并验证，再更新本地客户端；仅更新本地客户端时不要求排空。

远程发布必须在激活前进入准入排空，阻止新获取和重启准入，保持到期处理、状态核对与缓存清理定时器可用，并允许在途请求完成，不强制终止。必须等待待完成操作和任务转换收敛，验证健康、核对结果和定时器状态；只有活动发布事务对应的发布专用会话验证成功后，才能退出排空，浏览器维护请求不得重新开放准入。首个支持管理功能的发布必须能够接管旧协议 4 控制器留下的无主排空状态，但其他发布或浏览器请求不得替换活动发布的拥有者。尚未越过原生影响屏障的排队管理工作可以重试，且排空期间必须由持久围栏阻止其启动。激活前失败应保留当前发布不变。激活后健康失败允许向上一个已验证发布执行一次有界回滚；回滚失败时保持准入排空，不得改写状态、代次或结果不确定的操作。至少保留当前与上一个已验证发布，以及对应清单和校验和。

只读观测必须区分逻辑预留组成、CT 可见容量、运行时压力、物理磁盘余量、原生准入和逐任务生命周期。部署观测界面分别提供容量与准入看板、清单与操作看板；容量看板明确标识逻辑和当前可启动的默认容器槽位估算值。清单看板覆盖全部受管任务状态，限制字段大小、移除过期行，不暴露原始错误、凭据或部署路径。缺失或为 `-1` 的原生槽位上限必须保持缺失，推导出的估算值不得标记为权威上限。

`agent-vm-deployd` 的 `/metrics` 接口必须将 `admin-metrics` 与 `admin-status` 调度为独立观测通道。待完成或失败的清单读取不得擦除最近有效的容量指标族；容量读取待完成或失败时，也不得保留失败清单采样中的任务行。保留的来源快照必须保留原始观测时间戳，并暴露各来源的健康或新鲜度失败；Deployd 不得用伪造的零值替换不可用数据。Prometheus 只抓取 Deployd 的 `/metrics`，使用 `job="agent-vm-deployd"`；槽位级指标必须带 `slot` 标签，以支持切换期间两个槽位同时存活。蓝、绿槽位必须使用各自独立的快照目录，不得共享。`admin-status` 必须采用键集分页，默认每页 25 条、最多 100 条，并发探测不超过 8 个任务；任务取得并发槽位后探测上限为 2 秒，整页上限为 8 秒，排队不消耗任务预算；返回 `partial`、`unknown`、`observation_consistent`、`probed`、`verified` 和 `timed_out`，不得将未知的原生状态当成健康。inventory timeout 或 partial 只阻止部署类操作，不单独证明数据库或业务服务不可用；其他权威来源或现役 controller lease 失败时才按合同 fencing。

这些观测约束的术语分别为独立观测通道、待完成或失败的清单读取、最近有效的容量指标族、保留的来源快照和原始观测时间戳。

### 服务程序与新增状态结构兼容

服务端发布包仅包含两个项目二进制：长期运行的主服务 `agent-vm-server`，以及由 `agent-vm-deploy serve` 承担部署守护职责的 `agent-vm-deploy`。新包不提供 `agent-vm-control`、`agent-vm-deployd` 命令别名；既有 unit、配置和 socket 名称及协议 4 的逻辑部署合同身份不变。历史完整包按原有布局读取与启动，不能接受混搭或缺件。

安装器必须将固定 request adapter、其完整已验证 artifact 集合与 manifest 一起安装，bootstrap 包必须包含客户端实际导入的完整依赖，并通过 Go/TS/Python 的同一完整布局校验，客户端 sidecar 必须与该 manifest 一致并一同安装，最后公布 manifest；普通部署 CLI 命令不初始化守护进程监听或维护循环。槽位持久化 systemd 配置按自身 manifest 选择新旧程序路径，重启宿主后仍保留该选择。

SQLite 和 rqlite 状态读取不得仅因新增未知表、视图、索引或触发器而拒绝整个状态层。状态镜像必须保留新增结构及数据，正确处理无主键行、可空主键的多行 NULL、用户列遮蔽 rowid、无 rowid 表和生成列；装载快照不得重放触发器副作用，并须先恢复视图再恢复其 INSTEAD OF 触发器。必需结构缺失、真实约束冲突、代次及操作日志错误继续按原合同处理。回退不得降级共享数据库，不增设旧槽独立烟测；旧实例首次启动及两次重试均失败后停止该回退，重试计数跨部署服务重启保留。

## Requirements

### REQ-AGENT-VM-010 - 分层来源

公共合同必须区分 Codex 客户端、配置的控制入口、控制环境 LXC、Incus 系统容器和未知的底层承载来源。不得把配置地址、CT 标识或 Incus 身份解释为下一层的事实，私有部署地址和资源清单必须保留在仓库之外。

### REQ-AGENT-VM-011 - 重建与恢复隔离

恢复必须保留状态数据库及 WAL/日志、操作与审计记录、代次、配置、受保护恢复副本、原生定时器资源和 Incus 容器数据。恢复流程必须在排空状态下恢复匹配的组件，并按原生身份和代次核对持久记录；状态、来源、容量或原生身份缺失或不一致时，准入必须保持关闭。只有精确且带目标上下文的不存在响应才能设置 `native_missing` 观测；不得为此增加任务状态，也不得只凭该观测结束清理。失败获取的清理只可处理明确处于原生影响之前、同代次且无工作进程影响的意图；确认终态不存在还必须具有销毁日志、代次墓碑、工作进程静止和精确的不存在证据。不得编造操作 ID、重置代次、重放不确定的原生影响或执行宽泛清理。

### REQ-AGENT-VM-012 - 稀疏磁盘故障边界

磁盘准入必须计算已配置的 CT 本地 Incus 池文件系统、请求成本、水位线和持久资源预留，但不得把配置的容器根文件系统上限声称为完整的物理空间预留。控制面状态与容器数据必须视为独立的逻辑故障域；遇到 ENOSPC 或 I/O 失败时，必须保留保守状态，并在不驱逐有效租约的前提下拒绝不安全的新准入。

### REQ-AGENT-VM-013 - 观测来源

运维看板必须区分 CT 文件系统容量、临时镜像暂存、Incus 池物理用量、来宾根文件系统分配与原生准入状态。不得从未设置的 Incus 项目配额推断权威限制，也不得为缺失或 `-1` 的来源绘制上限线。看板合同必须暴露失败阶段、镜像解包失败、准入状态和采样新鲜度，使运维者无需访问宿主管理器也能定位 ENOSPC 边界。公共仓库必须提供脱敏、参数化的看板基线和验证入口；具体部署的渲染文件、数据源身份、Prometheus 采集目标和指标监听配置由部署方管理。

### REQ-AGENT-VM-014 - 控制面更新权限

控制面发布、更新和回滚必须继续由运维者负责。公共 `agent-vm` CLI 必须保持为生命周期和请求客户端，不得获得 Incus/虚拟化平台管理权限、提供公共自更新命令或成为第二个业务控制面。槽位外 Go 服务 `agent-vm-deployd` 可以通过受保护的本机 UDS 协调部署事务，但不得拥有业务生命周期状态，也不得替代 Go `serve` 成为 Incus 操作权威。普通蓝绿事务不得写入 rqlite；首次部署的固定 `migrate` 事务可以一次性读取旧版 SQLite、写入 rqlite 并验证导入，此后不得再次触碰业务状态后端。Go `serve` 进程必须保持唯一业务控制权威；旧版 Bun 控制进程不再属于可发布或可回滚的运行时。

### REQ-AGENT-VM-015 - 方法级兼容性

发布清单必须为每个支持的操作声明协议、请求与响应结构、语义兼容性和方向。兼容操作可以跨发布修订版本运行，并返回结构化警告。不支持的动作、不兼容的结构或语义变化、无效产物校验和或不兼容协议，必须在任何持久写入或原生影响之前被拒绝。

### REQ-AGENT-VM-016 - 发布事务与回滚

发布必须在排空前暂存并验证明确的发布版本，在激活前进入排空，保留在途操作和维护定时器，等待待完成操作及任务转换收敛，原子激活产物，并在重新开放准入前验证健康、状态核对、控制器主权、流量排空和定时器状态。槽位外 Deployd 必须在独立部署数据库中持久化事务阶段及最新观测证据。激活前失败必须保持当前发布不变。激活后健康检查或静止验证失败时，可以向上一个已验证发布执行一次有界回滚；回滚失败必须继续对部署和业务准入实施围栏，不得改写状态、代次或不确定操作。

### REQ-AGENT-VM-017 - 发布范围与权限边界

控制面发布包必须包含本地客户端、远程控制脚本、Deployd 和槽位 systemd 资源、发布元数据及准确的产物校验和，同时排除部署配置、凭据、连接材料、业务与部署状态数据库、锁、Incus 容器数据和来宾镜像。发布必须使用受保护的本机 Deployd socket，或显式配置的旧版控制入口，并配合运维者专用身份或权限范围最小、由 root 拥有的部署封装；不得增加虚拟化平台、宿主、来宾或额外公共 SSH、HTTP、网关访问权。无人值守控制面更新默认必须关闭。

### REQ-AGENT-VM-018 - CPU 启动压力边界

控制器必须分别观测 CT 本地 CPU PSI 和逻辑 CPU 预留。当新的获取、缓存恢复、允许重启的资源调整或显式重启会使预计 CPU 分配超过 CT 可见容量，且已验证的 `full.avg10` 达到配置的启动压力阈值时，必须在停止或启动已有来宾前，携带结构化 `resource_pressure` 证据拒绝原生启动。该保护不得改变逻辑 CPU 分配上限、停止有效租约，或阻止读取、续租、取回、释放和运行中仅调整内存的操作；缺失 CPU PSI 必须明确表示为观测失败，不得伪造为零。

### REQ-AGENT-VM-019 - 容量与清单观测

只读观测合同必须区分逻辑预留组成、CT 可见容量、运行时压力、物理磁盘余量、原生准入状态和逐任务生命周期状态。它必须暴露 `some.avg10`、`full.avg10`、配置的启动阈值和启动受阻状态，不得把 PSI 当成 CPU 利用率或逻辑剩余容量。已批准的超售部署配置必须使用 50% 的完整压力阈值，并保留预计分配超出容量这一组合触发条件。

部署观测界面必须分别提供容量与准入视图、清单与操作视图。存在权威来源时，容量视图必须展示已分配、已预留、分配与预留合计、剩余、上限和 CT 可见容量，并显示任务状态计数，以及逻辑和当前可启动默认容器槽位的显式快照估算。清单视图必须覆盖全部受管任务状态，限制字段大小，移除过期行，避免暴露原始错误、凭据和部署路径。缺失或为 `-1` 的原生槽位上限必须保持缺失，推导估算不得标记为权威槽位上限。

`agent-vm-deployd` 的 `/metrics` 接口必须将 `admin-metrics` 与 `admin-status` 调度为独立观测通道。待完成或失败的清单读取不得擦除最近有效的容量指标族；容量读取待完成或失败时，也不得保留失败清单采样中的任务行。保留的来源快照必须保留原始观测时间戳，并暴露各来源的健康或新鲜度失败；Deployd 不得用伪造的零值替换不可用数据。Prometheus 只抓取 Deployd 的 `/metrics`，使用 `job="agent-vm-deployd"`；槽位级指标必须带 `slot` 标签，以支持切换期间两个槽位同时存活。蓝、绿槽位必须使用各自独立的快照目录，不得共享。`admin-status` 必须采用键集分页，默认每页 25 条、最多 100 条，并发探测不超过 8 个任务；任务取得并发槽位后探测上限为 2 秒，整页上限为 8 秒，排队不消耗任务预算；返回 `partial`、`unknown`、`observation_consistent`、`probed`、`verified` 和 `timed_out`，不得将未知的原生状态当成健康。inventory timeout 或 partial 只阻止部署类操作，不单独证明数据库或业务服务不可用；其他权威来源或现役 controller lease 失败时才按合同 fencing。

管理台详情可以按单个 task 读取时点原生性能指标（CPU、内存、磁盘、网络和进程），但不得进入 VM 列表分页或产生逐行 N+1 原生查询。该观测必须复用既有观测新鲜度语义，缺失值保持 `null` 和 `unverified`，不得转换为零；服务端不提供历史或趋势。CPU 使用率只能由两次原生采样计算，首次采样保持未验证。

这些观测约束的术语分别为独立观测通道、待完成或失败的清单读取、最近有效的容量指标族、保留的来源快照和原始观测时间戳。

### REQ-AGENT-VM-020 - 认证管理边界

每个蓝绿槽位必须运行一个 Go/Gin Agent VM 服务，提供固定静态 Web 资源、OIDC 回调、同源管理 API 和 `/agent/v1/control`。业务边界不得增加独立 Web 进程、Forward Auth 身份头、公共管理 UDS、路由器、Web/BFF、公共原生生命周期服务或公共 TCP 绕过路径。独立的运维专用 Deployd UDS 位于业务管理 API 之外，Caddy 和浏览器不得访问。Caddy 只负责 TLS 和活动槽位的固定路径路由。统一服务必须限制方法、路径和输入，执行 OIDC、会话、Token 授权、Origin/CSRF、目标会话、代次和日志检查；必需的 OIDC、来源、Token、上传或暂存配置不完整时，必须禁用监听器。

### REQ-AGENT-VM-021 - 管理 API 与本地化界面

管理台只允许暴露 OpenAPI 合同定义的同源 `/api/v1` 接口。必须拒绝未知字段和不支持的动作，采用有界游标分页，准确保留字节数与代次值，返回具有字段白名单的结构化错误，并暴露来源新鲜度与未知值，不得将其转换为表示健康的零值。界面必须支持 `zh-CN` 和 `en`，优先使用保存的选择，其次使用浏览器语言，最后回退英文；无障碍名称、确认和错误必须翻译，技术标识符与用户填写的原因保持不变。

### REQ-AGENT-VM-022 - 管理操作与审计恢复

对已有管理资源的每次变更，必须携带 UUID 操作 ID 和当前目标版本；每次持久创建或 Token 签发必须携带 UUID 操作 ID 和规范化重试身份，VM 动作还必须携带预期代次。请求可以包含有界、非空的原因，缺少原因时必须接受并标识为未提供。管理员敏感提交必须使用绑定已认证主体、准确目标、动作、参数和目标版本的确认令牌；控制服务必须在产生影响前重新检查授权与状态。Token 创建属于持久创建例外，不要求独立预览。相同操作重试必须对应同一持久操作，冲突复用必须失败。Token 创建在持久操作和元数据层必须幂等：首个事务原子消费一次性明文披露标记，仅该响应可以携带 Bearer 明文，后续及并发重试返回相同的 `token_id` 和元数据，不返回明文。不确定的原生结果必须可查询，不得自动重放。审计必须保留当前管理员操作者、不具有管理员权限的带类型拒绝请求操作者，或带原始值且明确标识为未知的历史操作者，并保留可选原因、目标、阶段和结果；不得暴露原始命令诊断、凭据或私有路径。

### REQ-AGENT-VM-023 - 受管镜像安全与会话固定

受管镜像必须使用不可变指纹、白名单来源身份、有界的本地包上传、独立的完整性与适用性结果，以及显式引用计数。配置中的旧版默认镜像必须在迁移期间保留，替换前显示为未验证；只有完全验证的镜像才能通过管理 API 选为默认值。默认选择只影响新会话，已有任务与缓存必须保留准确指纹。默认、活动、缓存、释放中、待创建及验证中引用都必须阻止删除；引用检查必须与镜像操作串行执行。

### REQ-AGENT-VM-024 - 管理状态与回滚兼容性

管理状态结构变更必须采用增量、事务方式，并记录带版本的状态能力标记。迁移必须保留任务身份、代次、租约、端口、预留和已有协议 4 日志状态。包只有声明支持读写状态数据库中每个能力标记时才能激活。没有能力声明的包只能视为支持管理功能引入前的状态。不兼容回滚必须在改变活动包指针或启动目标前被拒绝，不得降级或重建数据库来强行兼容。协议 4 及现有 CLI 请求、响应行为必须保持不变。

### REQ-AGENT-VM-025 - OIDC 主体与浏览器会话身份

浏览器登录只允许 OIDC 授权码加 PKCE 流程，且 `code_challenge_method=S256`，并使用一次性的 `state`、`nonce`、受保护的授权码校验器、准确回跳 URI、短时且绑定浏览器的登录 Cookie 和有界到期时间。每个新事务必须使用独立的浏览器绑定 Cookie；兼容窗口内回退读取旧版聚合绑定 Cookie 时，只能移除已消费的绑定，必须保留同浏览器其他在途事务。服务创建会话前，必须验证配置的发现签发方、准确的 ID Token `iss`、`aud`/`azp`、签名与 JWKS、`exp`、`iat` 策略、授权码交换和 nonce。服务及代理访问日志必须移除回调查询串和 `Referer`；应用日志不得保留 OIDC 授权码、state、nonce 或校验器值。会话寿命由空闲截止与绝对上限共同约束：配置空闲时长后，通过会话校验的请求在其剩余寿命不足一个空闲时长时顺延空闲截止，并以绝对上限封顶；触活只推进管理认证纪元，不改写业务资源版本。未配置空闲时长时保持固定寿命语义。管理员可以撤销当前会话或按主体撤销全部会话。本要求不提供身份提供方注销或停用账号的联动。持久主体必须是准确且区分大小写的 `(issuer, subject)` 二元组；只有配置的二元组才是管理员，邮箱、显示名、组声明和转发身份头都不能建立授权。重放、过期、跨浏览器或未验证回调必须拒绝；白名单外登录不得创建会话或管理员能力。

### REQ-AGENT-VM-026 - 机器 Token 与 Agent API

只有唯一管理员可以通过浏览器签发、列出、读取和撤销不透明的机器 Token。Token 元数据必须包含不透明的 `resource_version`、作用域、到期时间和撤销状态，但不得包含用户拥有者字段或预绑定会话集合；明文只返回一次，服务只保存验证摘要及一次性披露状态。创建必须携带操作 ID 和规范化请求身份；申请 `agent:operate` 时必须同时显式包含 `agent:read`，不允许隐式继承作用域。成功的 `token_create` 操作必须在安全元数据和持久明文披露状态中包含 Token ID。重试及并发请求返回持久操作的 `token_id`、元数据、`resource_version` 和披露状态，不得重新签发明文。响应丢失后，管理员必须查询原操作、确认 Token ID、显式撤销该 Token，再用新操作 ID 创建替代 Token。撤销要求当前预览的 `target_version` 和一次性确认令牌，在确认响应前提交并推进 `resource_version`；Agent 授权必须通过线性一致读取观察到撤销。`POST /agent/v1/control` 只接受有效 Bearer Token 和现有协议 4 请求体，每个请求都必须重新检查 Token 到期与撤销、作用域、目标会话、代次、操作 ID 和请求摘要。具有允许作用域的有效 Token 可以获取任意目标会话，不得要求预先绑定。无会话的管理观测必须要求显式的 `agent:observe_admin` 作用域。

### REQ-AGENT-VM-027 - 管理员敏感操作与审计

管理员能力只能按配置中准确的 `(issuer, subject)` 二元组解析，不得从邮箱或组声明推断。敏感动作必须要求显式能力、影响预览，以及绑定操作者、准确目标、参数、目标版本和代次的一次性确认令牌；可选原因必须非空且有界，提供时写入审计，但不得强制要求。统一服务必须在原生影响发生前重新检查授权与状态。接受、拒绝、成功、失败和结果未知的尝试都必须可审计，保留当前签发方与主体操作者、没有管理员权限且类型为 `unauthenticated` 或 `unauthorized` 的拒绝请求操作者，或明确标识为未知的历史操作者，以及可选原因、操作 ID、目标、阶段、结果和安全错误码。被拒请求的操作 ID 必须同时出现在结构化错误和对应审计中；历史审计缺少操作 ID 时，必须使用稳定、可复现的兼容标识，不得每次读取都重新生成。不得包含 Token 值、OIDC 授权码、凭据、原始命令输出或私有路径。历史任务和原生记录必须按持久任务身份、代次、租约、日志及原生身份核对，不允许用户映射或首次登录认领。

### REQ-AGENT-VM-028 - 保守的 SQLite 至 rqlite 迁移与原子并发

首次部署必须由发布器自动调用槽位外 Deployd 的 `POST /v1/migrate`，不得把旧 SQLite 的停止、快照、导入或验证留给人工前置步骤。Deployd 必须将迁移作为单一持久事务记录；结果不明确时返回事务 ID、进入 `needs_recovery`，并使旧服务保持停止或围栏状态。发布器只可对该事务自动执行一次 `retry-migration`。

在状态写入围栏拒绝新的浏览器、API 和 Agent 持久变更，暂停调度器、状态核对和定时器的持久写入，排空在途事务与原生工作进程之前，SQLite 必须继续作为唯一写入者。每个原生工作进程都必须在原操作 ID 下以持久结果完成，并验证进程组、PID 身份和 Incus 操作已静止。原生结果仍待完成或未知、工作进程仍活动或静止状态未验证时，必须阻止最终导出，不能只记录问题后继续迁移。迁移必须保留协议 4、状态结构、代次、`state_epoch`、操作日志、审计、会话、Token 和能力语义；不得双写、从两个槽位打开共享 SQLite 文件、反向同步猜测状态、降级结构，或为回滚重建状态。切换后，rqlite 必须是唯一共享权威；关键管理员授权、租约、代次、日志、Token 撤销、能力和纪元读取必须采用线性一致性，跨行比较并更新必须使用带条件更新或唯一约束的单个 rqlite 事务。需要恢复 rqlite 时，已验证备份必须记录不早于最后可信提交的覆盖边界，并将边界之后的备份尾部与可信追加式日志及原生影响证据核对；只验证结构、摘要、纪元或日志不足以证明覆盖完整。无法证明尾部或任意切换后写入时，服务必须保持围栏，等待管理员授权的日志与原生资源核对。只有证据证明切换后没有任何写入或影响时，才可使用切换前 SQLite 快照。原生未知结果必须保持待完成，不得换用新的操作 ID 重放。

状态恢复材料必须有界保留：最多三个已验证恢复点，至少保护最后两个；超过三十天的恢复点进入清理候选，同一控制环境内全部恢复材料总大小硬上限为 1 GiB。1 GiB 按实际文件大小计算，不得预分配，也不得设置体积下限。迁移源 SQLite 快照在迁移完成并通过新的 rqlite 恢复检查后，必须保留七天。只有不存在待完成或未知操作、没有未解决的 `needs_recovery`、保留期到期，且清理后仍有两个恢复点时，才可删除材料。达到预算且没有可删除材料时，系统必须返回 `backup_storage_exhausted`，拒绝新备份或状态迁移，不得删除受保护恢复点。状态数据库中的终态操作与审计历史默认保留三十天后回收；需要长期保留的审计必须先归档到状态库之外，不能扩大恢复材料预算来替代历史回收。

### REQ-AGENT-VM-029 - 蓝绿兼容窗口

发布合同必须至少保留当前和上一个已验证包及其固定静态资源，覆盖一小时的 API 与状态兼容窗口。每个发布必须声明协议、请求、响应和语义兼容窗口、OIDC/Token/管理 API 兼容性，以及状态能力读写集合。只有目标就绪和共享状态检查通过后，才能原子替换活动链接；Caddy 不得重放写请求。无法读写每个现有能力的槽位或回滚目标，必须在激活前拒绝；超出兼容窗口的浏览器资源必须收到明确的刷新结果，不得静默使用不匹配的 API 或状态语义。

### REQ-AGENT-VM-030 - 安全 Web Demo 边界

仓库可以提供复用管理台五个页面、路由后缀和 API 视图模型的静态 Web Demo，但必须使用显式演示构建和内存传输。演示初始化必须在管理台渲染前完成；失败时必须拒绝继续，不得回退到真实 `/api/v1` 传输。演示读取与变更不得调用真实 API、读取或上传用户文件、访问部署凭据或持久化模拟结果。分享链接只能包含文档化的 `demo` 和 `d_*` 场景设置，必须排除原因、文件元数据、凭据和其他敏感值。演示必须明确展示模拟性质，不得作为已部署认证生产管理边界的证据。

独立 Demo 必须以站点根路径作为入口、资源、页面路由和分享链接的根路径。静态托管对未知页面路径必须返回演示入口，以支持直接访问和刷新。原 `/demo/` 路由不是受支持的兼容路径。

Demo 部署流水线必须为当前修订构建单一静态产物，且只能从可信主干运行部署到现有 EdgeOne Makers 项目。拉取请求运行只能构建，不得部署或访问部署凭据。凭据必须留在代码托管仓库的秘密存储中；本地或手工上传产物不是获准的部署路径。

Demo 场景检查面板必须遵循[Web Demo 检查面板交互合同](contracts/web-demo-inspector.md)，包括结构、响应式布局、位置菜单语义、显式浮动拖动手柄、键盘移动替代操作、焦点行为、触摸目标和视觉证据要求。单击位置控件必须应用视口默认位置，不得打开菜单；右键、长按及 `Shift+F10` 可以打开菜单。浮动面板必须暴露可见的 `Drag`/`拖动` 手柄，并保持在视口内，不得把坐标持久化到分享 URL。

### REQ-AGENT-VM-031 - 槽位外部署控制器

普通蓝绿 stage-only `needs_recovery` 事务可由 `recover --action retry-stage` 在原 transaction ID 上前向恢复；只接受持久化的 `stage_effect_started`、原 backup-gated recovery point、原 bundle 和与原 previous release 绑定的 fresh consistent observation。active slot 必须仍被 selected、进程可观测但无 controller/traffic、无独立 drain owner，且所有 active in-flight/native/pending 计数已知为零；target 必须停止，或是同 bundle 的 process-ready fenced candidate。恢复复用同一 recovery point 和 transaction，不 restore snapshot、不创建新 transaction、不修改业务状态；候选按当前所有 state capabilities 验证后停在 controller_handoff，由运维者显式 activate 同一 ID。任何 identity、coverage、freshness、quiescence 或结果证据不确定都保持 needs_recovery 并 fence 两槽。

部署控制器必须作为稳定的 Go 服务运行在蓝绿槽位外，在任一槽位处于暂存、活动、退役或回滚阶段时保持可用。它必须向运维 CLI 提供受保护的本机 Unix socket，并向 Prometheus 提供仅内部管理网络可访问的只读 `GET /metrics` 接口。该接口不得成为公共 TCP/HTTP 路由或业务 API；Deployd 不得获取 Incus/虚拟化平台管理权限或拥有业务状态。普通蓝绿事务不得写入 rqlite 或访问业务状态数据库；首次部署的固定 `migrate` 事务是一次性例外，必须受固定源路径、目标 URL、systemd 单元和阶段状态机约束。独立 SQLite 数据库必须保存部署事务标识、阶段事件、失败证据和最新观测快照，不得保存会话、租约、代次、操作日志或业务资源状态。它必须分别观测选定槽位、进程健康、就绪、控制器主权、流量角色、在途请求及原生工作进程静止状态，并提供来源及新鲜度。`/metrics` 必须返回最近一次完成的观测快照，不得在采集请求中触发部署变更、槽位采样或原生影响。Prometheus 采集任务名必须为 `agent-vm-deployd`，槽位级指标必须携带 `slot="blue"|"green"`，不得因双槽位同时存活而产生重复序列。切换期间两个槽位可以同时存活，但必须恰好一个持有调度器、状态核对、按时间垃圾回收及调度器驱动原生变更所需的控制器主权。槽位取得已认证角色前不得运行启动核对或这些后台变更循环；失去角色时必须立即围栏。观测缺失或矛盾时，必须拒绝继续并使事务保持可恢复，不得认定成功。
普通蓝绿事务的 `stage` 在效果开始后失败并进入 `needs_recovery` 时，只有原事务、原已验证 recovery point、原 bundle 及其阶段身份均可验证，active selected/state authority 保持一致、active traffic 已关闭、两槽均无 controller role，且所有在途请求/native worker/pending operation 计数已知为零时，Deployd 才可通过 `recover --action retry-stage` 对原 target slot 重新 stage 并 verify。该恢复不得创建新 transaction、申请或替换 recovery point、恢复 snapshot 或修改业务数据库；候选验证完成后必须保留原 transaction ID 并停在 `controller_handoff`，后续只允许普通 activate 继续交接。证据缺失、状态能力不兼容、另一个 release drain owner 仍存在或效果不确定时必须继续 fencing 并拒绝恢复。
在 stage 重试的效果结果丢失时，Deployd 必须沿用原事务并先检查 target slot：target 已停止时才可重新 stage；target 已运行时只能在相同 bundle 的 manifest/source identity、state authority、capabilities 和 process identity 均重新验证后继续，身份不同或无法读取时保持 fencing 并拒绝覆盖。

### REQ-AGENT-VM-034 - 客户端运行与发布校验解耦

客户端的帮助、版本及控制请求不得依赖发布清单、Git 可执行程序或 Git 仓库目录。协议能力由源码合同声明，现代发布清单由同源合同生成并用于安装和完整性校验；同版 Go 服务必须完整加载该声明，并继续读取受支持的历史清单；保留的 Bun 读取入口遵循相同兼容要求。未知来源必须如实表达，同时保留完整兼容协商；核心命令不隐式执行 Git 发现主机。安装中断标记与恢复材料仍受保护，不能把无清单运行解释为跳过安装校验。

### REQ-AGENT-VM-035 - 单会话镜像选择与唯一名称

客户端必须提供 `acquire --image <名称或完整指纹>` 和无会话只读 `image list`。新建选择仅接受已登记且可用、完整性与适用性验证通过的系统容器镜像；其他实例类型必须在建立创建操作前拒绝。名称与指纹分别唯一，每份镜像最多一个名称；名称可由管理员设置、清除或改绑，目标已有其他名称时必须先显式清除。迁移从现有标签生成名称，重名按确定顺序追加自然序号并避开已有名称，不改变默认镜像或会话指纹。已有合法 rqlite 管理库必须先通过启动预检，再以事务创建名称表并迁移；不得因缺少新增表而在迁移前拒绝启动。新建操作必须在原生创建前持久固定解析指纹，重试不得随名称或默认变化重新选择。已有实例或缓存显式选择不同镜像时必须拒绝并保留状态。旧端必须在副作用前拒绝不支持的显式选择，不能忽略参数创建默认实例。管理台及管理 API 必须沿用管理员权限、并发版本、审计和幂等；普通目录不获得管理权限。详细合同见[客户端修复方案](CLIENT-REPAIR.md)。

## REQ-AGENT-VM-032 - 集中的部署资料与完整部署入口

项目根目录必须提供 `deploy/`，集中保存部署专用脚本、配置示例、systemd 及相关安装资源、依赖组件清单和 Prometheus/Grafana 模板的唯一源码。部署资料从既有路径迁入时必须同步修改构建、发布打包、校验、测试和文档引用，不得留下需要分别维护的副本。Go 控制服务、Deployd 和 CLI 的实现必须保留在现有 Go 模块，产品构建与制品发布流程必须保留各自职责；源码目录整理不得改变服务器安装布局、既有发布包格式或已发布产物。

`docs/deployment.md` 必须是简明部署入口，只说明拓扑、前置条件、必填输入、最短操作路径和验收入口，并链接到 `deploy/README.md` 及 `deploy/docs/` 的对应细节。`deploy/` 内的文档必须解释资料布局、配置字段、组件安装、证书与权限、首次部署、蓝绿升级、有限回滚、失败恢复和观测接入。既有部署操作说明必须迁移到这一文档层次，旧入口可以提供跳转说明，但不得继续保存另一份独立流程。Spec 保留行为约束，ADR 保留已有决策依据，不复制操作步骤。面向人的文档必须以简体中文为主，保留必要术语，每个普通段落在 Markdown 源文件中保持单一物理行。

完整性标准必须覆盖在已经具备 Incus 运行条件的干净控制环境中完成首次部署，以及后续升级、回滚、恢复和验收。首次部署入口必须根据显式输入安装并校验 Agent VM、槽位外 Deployd、Caddy 和 rqlite，安装对应 systemd 资源，并验证组件就绪、唯一控制器主权和服务入口；依赖下载必须使用受控组件清单并验证校验和，不能把服务栈内的依赖安装或首次状态初始化留作未说明的人工前置。现有状态的迁移与全新安装必须分别给出适用条件，普通蓝绿升级不得迁移、替换或重建业务数据库。

Incus 运行环境、域名及 OIDC 注册必须作为明确前置条件；部署入口不得接管虚拟化平台、改变 CT 特权模式或挂载布局。外部 Prometheus/Grafana 必须提供接入示例和验证方法，服务栈安装器不得接管其生命周期。Prometheus 必须拉取 Deployd 的单一指标出口，Grafana 必须仅查询 Prometheus；跨主机指标监听必须展示 mTLS 与网络访问控制的配置方法。

示例必须提供一套相互匹配的控制服务、蓝绿槽位、Deployd、Web/OIDC、Caddy、rqlite 和观测输入，并明确变量替换、执行位置、必需权限、输入产物、成功标准及失败后的查询入口。仓库必须只提交可复用模板和占位符；真实部署配置、地址、凭据、私钥、数据库、实时清单和消费者渲染产物必须保留在受保护的部署位置。文档必须区分已有入口、需要部署方提供的输入和待实现能力，不能用示例命令代替缺失实现或声称未运行的验收通过。

预检必须保持只读，实际安装、升级和恢复必须显式执行并继续由既有发布器与 Deployd 协调。部署资料整理、示例验证和隔离验收不得排空或重启正在使用的生产服务、终止有效租约、销毁或重建用户 VM；VM 生命周期必须始终由 Incus 与现有控制服务管控，不引入旁路执行器。升级与恢复必须保留事务身份、有效租约和不确定操作证据，遇到冲突或无法验证的状态时停止并给出原事务查询入口，不得自动重放或伪造成功。

### REQ-AGENT-VM-033 - 有界维护进展与缓存释放恢复

Reconcile 必须在既有两秒、四条 pending 和十六条 task 的有界预算内公平推进扫描。未知 journal 或单个 task 的失败必须保留并持续报告，但不能永久饿死其他会话的过期清理；游标表示尝试位置，回绕后必须重试未解决对象。维护失败必须持久影响 doctor、admission_ready 与新 acquire/restart 准入；读取、取回、续租、释放和 scheduler 清理保持可用，只有 pending/task 两个扫描均完成无失败周期后才清除故障。native barrier 之前由目标围栏——身份、状态、任务代次或资源版本、lease 未到期——产生的确定性拒绝（`stale_target`、`task_transition`）必须终结对应 journal row 为 `error` 并保留拒绝证据，不得因缺少 native 结果而永久保持 `pending`；但错误自身声明不确定证据时（`outcome_verified=false` 或 uncertain phase）必须继续保持 `pending`/`unknown`。无法排除 native effect 或无法证实持久身份的拒绝（`operation_unverified`、`state_unverified`、`ownership_mismatch`、`native_unavailable`）同样必须保持 `pending` 并阻止准入。scoped `admin-reconcile-session` 尚未经历恢复尝试时按既有规则重派，已经尝试过（`_recovery_attempts > 0`）后只有记录在案的 worker 证据证明 native 工作没有留下进程时才可以在维护周期内以同 operation 重试：`start_attempted` 显式为 false 且没有 pid、process group 与 start time，或该行已按 `exited` 记录一次被证明未留下进程的启动且同样没有这三项身份；仍为 `starting` 的已尝试启动行可能持有存活进程，不获得重试资格。这份「被证明未留下进程的启动」只适用于该 scoped 动作；`port-add`、`port-remove`、`restart` 与 timer 类操作自带被判定的持久 pre-start 状态（失败的端口尝试留下的 `preparing` port row 与 drain 期激活计量），仍只接受 `start_attempted` 显式为 false 的证据。重试必须重新执行完整的目标围栏校验；worker 可能已产生进程、身份无法验证或 native 归属未知时必须继续 fail-closed。已经同代 cached 的 release 必须先验证保存请求、digest、代次、可选 binding、worker/进程组静止、原生 ownership/Stopped、无 lease/预留/端口/proxy，才能保留原 evidence 并终结 journal，不得重放原生 release。手工全局 reconcile 对单个 orphan acquire 的校验失败仍须返回失败，同时允许清理其他会话的已到期任务。

已被其他路径终结的目标 acquire 属于同一类确定性拒绝：`pending_operation_id` 指向的 journal row 一旦不是本代次未完成的 pending acquire，这份引用就不可再变，而被 `pin` 冻结在 `active` 的会话不会让它重新可行。只要该 scoped operation 自己的 worker 证据证明 native 工作从未开始（`start_attempted` 显式为 false，且不存在 pid、process group 与 start time），维护 lane 必须把该 row 终结为 `error` 并带 `recovery_blocker=pending_acquire_settled` 的诊断；缺少该证据时必须继续返回 `operation_unverified`、保持 `pending` 并阻止准入。

`worker` 为 `starting`、`start_attempted` 为 true 且不存在 pid、process group 与 start time 的 pending row 既得不到目标围栏的确定性拒绝，也不能重派：重放已越过 native barrier 的意图本身违反 journal 合同。维护轮与启动恢复这两个恢复边界必须在证明原生静止（驻留 native authority 没有存活子进程、Incus 没有后台操作）且该行没有任何已记录进程身份之后，把它终结为 `error` 的 `operation_outcome_unknown`，并保留原 worker 证据、静止依据与 `outcome_verified=false`；任何已记录身份（pid、process group、start time）或无法证明的静止都必须保持 `pending` 并继续阻止准入。`destroy` 由自身要求目标已进入 `deleting` 且 release drain 由本次交接持有的 rearm 路径处理，不适用该判定。

### REQ-AGENT-VM-036 - VM 保留与租约区间

VM 保留必须是独立于租约的持久保护状态，只在任务为 `active` 时生效；其他状态必须拒绝保留。保留必须要求有界且非空的理由，保存保留起始时间和执行保留时的租约截止时间作为冻结证据，并且不得因该时间到期而关闭访问、停止来宾或进入清理；到期调度、维护补偿和重启恢复都必须跳过保留任务。保留期间允许重启、调整、端口变更、SSH 和执行，拒绝续租与释放；销毁仍然允许，但影响预览和二次确认必须明确显示保留状态、理由和冻结的截止时间。取消保留必须清除当前保留记录，并从当前时刻按配置的首租默认时长重新计算截止时间，再按从当前时刻计算的配置上限封顶；不得恢复冻结的旧截止时间。保留必须计入资源预留并阻止所有自动回收，容量不足时拒绝新准入，只有显式释放或销毁可以结束保留 VM。保留记录必须使用可增量升级的状态结构，不得通过重写既有 `tasks` schema 使受支持的旧权威无法打开数据库。

首次租期和续期必须支持显式时长。获取可以指定 5 分钟至 6 小时的首租时长，省略时使用配置默认值；续期可以指定 30 分钟至 6 小时的增加量，省略时使用配置默认值，并以当前截止时间为基准增加后按从当前时刻计算的上限封顶。默认值必须调整为首次 30 分钟、续期 30 分钟、剩余上限 6 小时；部署可以调低上限，显式请求不得超过该部署上限。所有区间必须在任何持久写入或原生影响前校验，不支持的字段或动作必须明确拒绝，不得不带时长静默重试。

协议 4 必须以增量字段暴露保留状态；保留时 `effective_lease` 继续保持可用语义，精确的租约状态由 `lease_state=pinned` 表达。管理 API 必须增加 `lease.state=pinned`、保留元数据和相应允许动作，列表、筛选及销毁确认必须能识别保留状态并完成中英文文案。新增 `vm-hold@1` 状态能力标记，不声明该能力的发布包不得激活包含保留状态的共享数据库。`agent-vm` skill 必须提供 `pin` 和 `unpin` 的操作说明，要求保留说明理由，并要求取消保留的目标不属于当前 agent session 时先取得人类批准；不得把保留描述为后台保活或永久租约。

### REQ-AGENT-VM-037 - 镜像验收实例的归属与回收

镜像验收实例必须在创建时自证归属，不得依赖单次延迟删除作为唯一回收路径。验收实例必须使用 `ephemeral` 创建，使 Incus 在实例停机后回收；同时必须写入独立的验收标记，标记值必须是本次验收镜像的完整 fingerprint。该标记不得复用会话所有权键，也不得在不可归属的值上创建实例。

验收实例必须在计时结束后被自动回收，包括删除请求本身失败或实例仍在运行的情形。回收扫描必须只删除同时满足名字前缀与标记、且标记值合法、年龄超过最小阈值的实例；只满足名字前缀与标记其中一项、标记值不合法或创建时间不可读的形似实例必须只被报告，永不被删除。清单中任一条目无法解析时必须整轮失败，不得返回部分结果，也不得据此推断其余实例不存在。

扫描必须持有与镜像导入共享的跨进程存储围栏并仅在成功获取时执行，因此持锁失败代表该围栏被导入、验收或其他存储相关生命周期动作持有，必须放弃本轮；该情形不得消耗节流配额。单轮删除数量、单轮预算和最小间隔必须有界，删除返回“实例不存在”时计为成功，单个删除失败不得终止本轮。扫描不得写入持久状态、推进维护游标或占用 mutation worker 身份，也不得取代原有删除失败在上报结果中的 `UncertainError`。

已在旧版本中泄漏、没有该标记的验收实例不在自动回收范围内，必须由运维者核对后显式删除。

### REQ-AGENT-VM-038 - 调度簿记与业务状态纪元

`state_epoch` 必须只表示业务状态的变化，不得因调度器自身的簿记写入而推进。维护游标属于调度簿记，每一次成功轮次即使只是记录尝试时间，也不得因此改变业务纪元；否则任何跨过一轮的观测都会被判为并发修改，使清单一致性检查在重负载主机上频繁不成立。

维护游标必须通过不推进业务纪元的写入路径持久化，且写入相同内容时不得产生实际写入。业务元数据、任务、操作日志、审计和授权行仍必须推进各自纪元。轮次真正改变了扫描位置、重试状态或错误标记时必须持久化；失败轮次必须保存其退避截止时间，重启后仍按有界重试时间表执行。

### REQ-AGENT-VM-039 - 重启恢复的准入边界

控制进程重启后的 resident 核对必须区分“已确认的不可用”和“无法核对”。active task 的 native ownership 与代次匹配、且状态确认为 `Stopped` 时，必须保持 `guest_available=false` 和 unavailable 语义，允许 owner 显式 `restart`、`release` 或 `destroy`，但不得因此关闭无关 admission，也不得推断为 OOM 或自动启动来宾。pinned task 按 [REQ-AGENT-VM-036](#req-agent-vm-036---vm-保留与租约区间)跳过重启核对。native 身份不匹配、状态不可读、格式错误或处于 `Starting`、`Stopping` 等未稳定状态时，准入必须保持关闭。

显式 `restart` 在 guest 已确认 `Stopped` 时只执行启动，不得先发出会失败的 stop。

## 同步与取回

TypeScript/Bun 同步助手将受 Git 跟踪且未忽略的工作树文件传输到所属来宾源码目录，只原子替换助手拥有的内容。Git 文件选择、清单和原生文件系统访问必须保留路径字节、符号链接目标、权限和哈希；不支持的本地根路径表示必须明确失败。传输前拒绝子模块、符号链接父目录、保留的归属文件名和不安全名称。来宾事务是内存中的 Bun 操作，受受管镜像运行时、原生前置条件和外部执行期限保护；缺少 Bun 或原子操作能力时必须拒绝继续。原生锁、独占准备、基线身份比较、fsync 和原子目录交换，在冲突与失败时必须保留当前源码及相邻结果。提交结果不确定时，保留源码标记和准确恢复记录，返回退出码 75，不得推断已经回滚。[CLI 合同](contracts/cli.md#source-synchronization-transaction)定义执行边界、归属和恢复。导出直接向调用方流式发送 tar 归档，不创建服务端归档。

## Verification

- `VER-AGENT-VM-033` 覆盖: `REQ-AGENT-VM-033`，通过 maintenance recovery、cached release、admission health 回归及隔离 Incus 的 scheduler/有效租约保护验证；`TestLegacyTimerRecoveryUsesBoundedTaskPage` 验证旧维护日志只恢复一页任务时，持久故障及扫描周期标志保持不变，新服务实例仍拒绝新准入；`TestMaintenanceTerminalizesRefusedScopedReconcile` 在维护 lane 上验证 target 删除与 `state=absent` 两种拒绝码、带与不带恢复次数的四种组合，以及 `WorkerStartFailed` 形态的 worker（`exited`、已尝试启动、无进程身份）在带与不带恢复次数时都将 row 终结为 `error` 并恢复准入；`TestRecoverableBeforeNativeStartEvidence` 直接验证重试谓词：`admin-reconcile-session` 接受被证明未留下进程的启动、拒绝仍为 `starting` 或带进程身份的形态，`port-add`、`restart` 等非 scoped 动作在同样证据下仍被拒绝；`TestMaintenanceKeepsScopedReconcileFencedWhileWorkerUnresolved` 验证 `_recovery_attempts > 0` 时可能持有存活进程的 worker（`running`，或带有 pid / process group / start time 的身份）仍保持 pending 并关闭准入；`TestMaintenanceCompletesAdmittedScopedReconcileRetry` 验证被放行的重试完成 scoped cleanup 并恢复准入。`TestMaintenanceTerminalizesRefusedScopedReconcileForPinnedSession` 在维护 lane 上验证 pin 冻结的过期 lease 与未过期 lease 两种场景分别以 `pending_acquire_settled`、`lease_unexpired` 诊断终结为 `error` 并恢复准入，且 pin 与冻结的 lease deadline 不变；`TestMaintenanceKeepsPinnedScopedReconcileFencedWithoutPreSpawnEvidence` 在 pin 场景下对已尝试启动、仅带进程身份与缺少 worker 证据三种形态同样验证 pending 与准入关闭；`TestMaintenanceTerminalizesScopedReconcileWithMissingAcquireRow` 验证引用不存在的 acquire 行同样终结为 `error`；`TestPinnedScopedReconcileFreshApplyTerminalizesOperatorRow` 验证运维者以新 operation ID 重试时自己的 row 同样确定性终结。`TestMaintenanceTerminalizesUnrecordedWorkerStart` 在维护 lane 上验证已放行启动、无进程身份的 pending acquire 在驻留、静止的宿主上被终结为 `error` 的 `operation_outcome_unknown` 并恢复准入与 `doctor`，`TestMaintenanceKeepsUnrecordedWorkerStartFenced` 验证已记录完整或部分进程身份、静止探针失败、非驻留与缺少静止能力四种形态仍保持 `pending` 并关闭准入，`TestUnrecordedWorkerStartShape` 直接固定谓词的两侧，`TestUnrecordedWorkerStartRecoveryEvidence` 验证终结只能从两个恢复边界发起且不在其他 worker 派发内或存在活动操作时拒绝，`TestUnrecordedWorkerStartLeavesDestroyToItsRearmPath` 验证 `destroy` 不经该判定终结。

- `VER-AGENT-VM-036` 覆盖：`REQ-AGENT-VM-036` 通过[VM 保留与租约区间 ADR](../../adr/0056-agent-vm-vm-hold-and-lease-bands.md)、生命周期到期与维护补偿回归、租约区间边界测试、管理 API 与 Web 销毁确认测试、`vm-hold@1` 能力标记检查及 `bin/test_agent_vm_documentation.py`。

- `VER-AGENT-VM-010` 覆盖：`REQ-AGENT-VM-010` 通过[操作运行手册](OPERATIONS.md)的拓扑与来源章节、已接受的[拓扑与恢复 ADR](../../adr/0028-agent-vm-topology-recovery-boundary.md)和 `bin/test_agent_vm_documentation.py`。
- `VER-AGENT-VM-011` 覆盖：`REQ-AGENT-VM-011` 通过[操作运行手册](OPERATIONS.md)的恢复流程、现有原生状态核对与操作日志行为测试，以及 `bin/test_agent_vm_documentation.py`。
- `VER-AGENT-VM-012` 覆盖：`REQ-AGENT-VM-012` 通过[操作运行手册](OPERATIONS.md)的稀疏磁盘和故障域章节、现有容量与回收测试，以及 `bin/test_agent_vm_documentation.py`。
- `VER-AGENT-VM-013` 覆盖：`REQ-AGENT-VM-013` 通过[观测合同](contracts/observability.md)、[容量与故障看板方案](../../solutions/agent-vm/observability-dashboard.md)和 `bin/test_agent_vm_documentation.py`。
- `VER-AGENT-VM-014` 覆盖：`REQ-AGENT-VM-014` 通过[控制面更新 ADR](../../adr/0030-agent-vm-control-plane-update-boundary.md)、[CLI 合同](contracts/cli.md)、[部署边界](../../../skills/agent-vm-ops/references/deployment.md)和公共边界检查。
- `VER-AGENT-VM-015` 覆盖：`REQ-AGENT-VM-015` 通过[CLI 合同](contracts/cli.md)的兼容性章节、[发布合同](contracts/release.md)、[部署边界](../../../skills/agent-vm-ops/references/deployment.md)中的发布清单规则，以及对支持和拒绝操作的兼容行为测试。
- `VER-AGENT-VM-016` 覆盖：`REQ-AGENT-VM-016` 通过[发布合同](contracts/release.md)、[操作运行手册](OPERATIONS.md)的发布事务和恢复章节、[控制面更新 ADR](../../adr/0030-agent-vm-control-plane-update-boundary.md)，以及暂存激活、排空、回滚、已发布产物不可变验证和失败状态行为测试。
- `VER-AGENT-VM-017` 覆盖：`REQ-AGENT-VM-017` 通过[发布合同](contracts/release.md)、[部署边界](../../../skills/agent-vm-ops/references/deployment.md)、[agent-vm-ops Skill](../../../skills/agent-vm-ops/SKILL.md)、公共边界检查和发布清单权限测试。
- `VER-AGENT-VM-018` 覆盖：`REQ-AGENT-VM-018` 通过[操作运行手册](OPERATIONS.md)的 CPU 启动压力章节、[CLI 合同](contracts/cli.md)、[观测合同](contracts/observability.md)和确定性的 CPU 压力准入测试。
- `VER-AGENT-VM-019` 覆盖：`REQ-AGENT-VM-019` 通过[观测合同](contracts/observability.md)的容量和清单章节、[容量与清单观测 ADR](../../adr/0033-agent-vm-capacity-and-inventory-observability.md)、[看板方案](../../solutions/agent-vm/observability-dashboard.md)和公共看板验证器。
- `VER-AGENT-VM-020` 覆盖：`REQ-AGENT-VM-020` 通过[管理合同](contracts/management-api.md)、[统一服务安全 ADR](../../adr/0043-agent-vm-unified-service-security-boundary.md)、固定路由、静态入口与 API 隔离、服务边界、配置检查，以及当前统一服务的浏览器/API 边界测试。
- `VER-AGENT-VM-021` 覆盖：`REQ-AGENT-VM-021` 通过[OpenAPI 合同](contracts/management-api.yaml)、其共享示例、已同步实现状态的[PRODUCT.md](../../../PRODUCT.md)、[统一服务安全 ADR](../../adr/0043-agent-vm-unified-service-security-boundary.md)、[DESIGN.md](../../../DESIGN.md)，以及 `bun run typecheck`、`bun run test:web` 和 `bun run test:e2e:auth` 对未认证、登录失败、已认证和会话过期界面状态的双语/API 合同检查。
- `VER-AGENT-VM-022` 覆盖：`REQ-AGENT-VM-022` 通过[管理合同](contracts/management-api.md)、OpenAPI 操作与错误结构、操作恢复、审计检查，以及当前 OIDC、管理员能力和机器 Token 行为测试。
- `VER-AGENT-VM-023` 覆盖：`REQ-AGENT-VM-023` 通过[管理合同](contracts/management-api.md)、[会话固定镜像 ADR](../../adr/0041-agent-vm-session-pinned-image-identity.md)、CLI 合同和镜像引用并发检查。
- `VER-AGENT-VM-024` 覆盖：`REQ-AGENT-VM-024` 通过[管理合同](contracts/management-api.md)、[发布合同](contracts/release.md)、[CLI 合同](contracts/cli.md)，以及迁移和包兼容性检查。
- `VER-AGENT-VM-025` 覆盖：`REQ-AGENT-VM-025` 通过[管理合同](contracts/management-api.md)的 OIDC 与主体章节、[统一服务安全 ADR](../../adr/0043-agent-vm-unified-service-security-boundary.md)，以及管理服务 OIDC 与会话测试、状态层 OIDC 事务测试和 `bun run test:e2e:auth` 对 `return_to` 白名单、一次性关联状态、安全失败回跳、浏览器绑定、会话建立、布局副作用中活动会话暂停的并发竞争和 SPA 会话失效恢复的验证。
- `VER-AGENT-VM-026` 覆盖：`REQ-AGENT-VM-026` 通过[Token API 合同](contracts/token-api.md)、[Agent API 合同](contracts/agent-api.md)、OpenAPI Token 路径、Agent API 边界检查和协议 4 请求测试。
- `VER-AGENT-VM-027` 覆盖：`REQ-AGENT-VM-027` 通过[管理合同](contracts/management-api.md)的敏感操作与审计章节、OpenAPI 确认与错误结构、管理员授权测试、审计测试和操作恢复检查。
- `VER-AGENT-VM-028` 覆盖：`REQ-AGENT-VM-028` 通过[状态迁移 ADR](../../adr/0044-agent-vm-state-migration-to-rqlite.md)、[管理合同](contracts/management-api.md)与[发布合同](contracts/release.md)的迁移章节，以及 `go test -race ./internal/state` 对关联表排序、本地与远程状态结构初始化、并发消费、重启恢复和既有操作 ID 语义的验证。其余发布阶段门禁仍按发布合同执行。
- `VER-AGENT-VM-029` 覆盖：`REQ-AGENT-VM-029` 通过[系统架构](../../architecture/system.md)的蓝绿章节、[发布合同](contracts/release.md)，以及活动链接、兼容窗口和回滚检查。该项属于计划目标验证，在目标面和测试存在前保持待完成。

- `VER-AGENT-VM-030` 覆盖：`REQ-AGENT-VM-030` 通过[Web Demo 决策备忘录](../../proposals/agent-vm-web-demo.md)、[Web Demo 检查面板交互合同](contracts/web-demo-inspector.md)、演示运行时与 API 隔离测试、页面级浏览器测试集、静态构建和现有管理 API 边界检查。
- `VER-AGENT-VM-031` 覆盖：`REQ-AGENT-VM-031` 通过[部署控制器合同](contracts/deployment-controller.md)、[发布合同中的部署控制器章节](contracts/release.md#deployment-controller-boundary)、[部署观测合同](contracts/observability.md#deployment-control-observation)、[蓝绿部署资源](../../deployment/blue-green.md)以及隔离的 Go/systemd/双槽位事务和恢复检查。 新增结构兼容回归必须覆盖 epoch 刷新后的完整 OIDC 登录，以及无主键行、无 rowid 表、生成列、外键与触发器的数据完整性；原生验收必须覆盖新旧槽位路径、持久化启动配置和三次启动失败预算，并在结束时清理该验收自身留下的 failed unit 状态。

验证映射的机器可读形式使用 ASCII 冒号，以保持仓库检查工具兼容：

- `VER-AGENT-VM-010` 覆盖: `REQ-AGENT-VM-010`
- `VER-AGENT-VM-011` 覆盖: `REQ-AGENT-VM-011`
- `VER-AGENT-VM-012` 覆盖: `REQ-AGENT-VM-012`
- `VER-AGENT-VM-013` 覆盖: `REQ-AGENT-VM-013`
- `VER-AGENT-VM-014` 覆盖: `REQ-AGENT-VM-014`
- `VER-AGENT-VM-015` 覆盖: `REQ-AGENT-VM-015`
- `VER-AGENT-VM-016` 覆盖: `REQ-AGENT-VM-016`
- `VER-AGENT-VM-017` 覆盖: `REQ-AGENT-VM-017`
- `VER-AGENT-VM-018` 覆盖: `REQ-AGENT-VM-018`
- `VER-AGENT-VM-019` 覆盖: `REQ-AGENT-VM-019`
- `VER-AGENT-VM-020` 覆盖: `REQ-AGENT-VM-020`
- `VER-AGENT-VM-021` 覆盖: `REQ-AGENT-VM-021`
- `VER-AGENT-VM-022` 覆盖: `REQ-AGENT-VM-022`
- `VER-AGENT-VM-023` 覆盖: `REQ-AGENT-VM-023`
- `VER-AGENT-VM-024` 覆盖: `REQ-AGENT-VM-024`
- `VER-AGENT-VM-025` 覆盖: `REQ-AGENT-VM-025`
- `VER-AGENT-VM-026` 覆盖: `REQ-AGENT-VM-026`
- `VER-AGENT-VM-027` 覆盖: `REQ-AGENT-VM-027`
- `VER-AGENT-VM-028` 覆盖: `REQ-AGENT-VM-028`
- `VER-AGENT-VM-029` 覆盖: `REQ-AGENT-VM-029`
- `VER-AGENT-VM-030` 覆盖: `REQ-AGENT-VM-030`
- `VER-AGENT-VM-031` 覆盖: `REQ-AGENT-VM-031`
- `VER-AGENT-VM-032` 覆盖: `REQ-AGENT-VM-032`，通过部署资料唯一来源与路径引用检查、发布包布局兼容检查、示例配置与文档链接校验，以及隔离 Incus/systemd 环境中的全新安装、蓝绿升级、有限回滚、失败恢复和 Prometheus/Grafana 接入验收；隔离验收必须确认有效租约与用户 VM 不被强制中断，缺失观测和不确定结果保持明确失败。

- `VER-AGENT-VM-034` 覆盖: `REQ-AGENT-VM-034`，通过无 Git/清单客户端、兼容协商及安装校验测试。
- `VER-AGENT-VM-035` 覆盖: `REQ-AGENT-VM-035`，通过名称迁移、选择幂等、权限、管理台及隔离原生验收。

- `VER-AGENT-VM-037` 覆盖: `REQ-AGENT-VM-037`，通过[验收实例回收 ADR](../../adr/0060-agent-vm-verification-instance-reclaim.md)、`InitVerification` 原生参数与执行模式回归、清单解析的未归属与损坏用例、镜像存储围栏、最小年龄、单轮上限和节流窗口的生命周期回归，以及隔离 Incus 中镜像验收完成后实例消失的原生验收。

- `VER-AGENT-VM-038` 覆盖: `REQ-AGENT-VM-038`，通过[调度簿记与业务纪元 ADR](../../adr/0061-agent-vm-scheduler-bookkeeping-epoch.md)、维护游标写入路径的纪元回归、空闲轮次不重写游标的生命周期回归、扫描前移仍必须持久化的回归，以及既有维护恢复与重试时间表测试。

- `VER-AGENT-VM-039` 覆盖: `REQ-AGENT-VM-039`，通过生命周期恢复回归验证 pinned 跳过、verified `Stopped` 不阻断无关准入、未读/过渡态仍 fail-closed，以及已停止 guest 的 `restart` 不执行 stop。

## 视觉证据

镜像名称改绑确认使用 `ui_demo` 的隔离模拟数据，桌面视口为 `1440×1000`，移动视口为 `393×852` CSS 像素。确认界面展示完整的原、新目标指纹，并说明已有会话与操作保持原指纹。

- [桌面端镜像名称改绑](assets/image-name-rebind-desktop.png)
- [移动端镜像名称改绑](assets/image-name-rebind-mobile.png)

管理台 Web 界面已通过本地 `ui_demo` 取得视觉证据。截图使用模拟数据，不包含真实后端、登录、凭据或线上部署。覆盖 Token 管理、待完成撤销预览的恢复，以及 Token 创建、确认对话框和镜像导入中 512 字符原因上限。原因超限时输入仍可编辑，修正前提交保持禁用。待完成预览截图通过延迟模拟响应展示恢复控件。移动端使用 `393x852` CSS 像素视口，桌面端展示完整渲染页面。

- [桌面系统页面](assets/agent-vm-web-system-desktop.png)
- [移动端系统页面](assets/agent-vm-web-system-mobile-list.png)
- [移动端撤销预览对话框](assets/agent-vm-web-system-mobile-revoke-dialog.png)
- [移动端待完成撤销预览](assets/agent-vm-web-system-mobile-preview-pending.png)
- [移动端确认原因长度上限](assets/agent-vm-web-system-mobile-dialog-reason-limit.png)
- [移动端 Token 创建原因长度上限](assets/agent-vm-web-system-mobile-create-reason-limit.png)
- [移动端镜像导入原因长度上限](assets/agent-vm-web-images-mobile-import-reason-limit.png)
- [桌面端公开主页](assets/agent-vm-public-home-desktop.png)
- [移动端公开主页](assets/agent-vm-public-home-mobile.png)
- [桌面端会话失效独立认证错误页](assets/agent-vm-auth-expired-desktop.png)
- [移动端会话失效独立认证错误页](assets/agent-vm-auth-expired-mobile.png)

VM 详情观测使用本地 `ui_demo` 的模拟数据取得视觉证据，桌面视口为 `1440×900`、平板 `1024×900`、移动 `390×844` CSS 像素。截图覆盖列表 chip 行内排列、保留块理由、基础信息/性能指标/动作三个标签、有效租约 badge，以及桌面与移动的指标网格；不连接真实后端、原生实例或登录会话。

- [桌面端保留 VM 基础信息](assets/vm-detail-hold-desktop.png)
- [桌面端性能指标](assets/vm-detail-metrics-desktop.png)
- [桌面端有效租约 badge](assets/vm-lease-effective-desktop.png)
- [桌面端动作标签](assets/vm-detail-actions-desktop.png)
- [平板性能指标](assets/vm-detail-metrics-tablet.png)
- [移动端保留 VM 基础信息](assets/vm-detail-hold-mobile.png)
- [移动端性能指标](assets/vm-detail-metrics-mobile.png)

- [部署容量看板](assets/deployment-capacity.png)
- [部署清单与操作看板](assets/deployment-inventory.png)
- [Deployd 双槽位看板](assets/deployment-deployd.png)
- [Web Demo 容量场景，桌面端](assets/web-demo-capacity-desktop.png)
- [Web Demo 空场景，移动端 393×852 CSS px](assets/web-demo-empty-mobile.png)
- [带面板级拖动手柄的 Web Demo 浮动检查面板](assets/web-demo-inspector-panel-handle.png)

此处用户确认仅认可已展示的界面渲染，不代表端到端后端集成或部署就绪已经通过验证。

## Ubuntu 语言镜像构建合同

提供 Ubuntu 24.04 amd64 的 Base 公共镜像及 Rust、Java、Go 三个语言镜像族，每族包含 privileged 和 unprivileged 两种 nested Docker 运行变体。一条命令构建全部八个产物；按模式复用公共工具层，再安装已锁定的官方语言二进制，不在构建宿主编译工具链。镜像包含 OpenSSH、Bun、Node.js、guest 内 Docker daemon/Compose、PG/MySQL 客户端和系统工具；Java 镜像还包含锁定版本的 Azul Zulu JDK 与 Apache Maven，不预装浏览器自动化依赖。

版本锁固定基础 fingerprint、官方二进制 URL/SHA256 及 Ubuntu/Docker APT 包的版本/SHA256。缺少锁、下载不可用或摘要不匹配必须失败，不得浮动升级或切换权限模式。相同锁固定输入与软件版本；SSH host key、文件时间和压缩元数据不构成逐字节可重复构建保证。每个产物输出 unified tar、manifest、SBOM、readiness 报告和 SHA256SUMS；manifest 记录构建源码修订、运行模式和不可变镜像指纹。PR 预览固定到 PR head，手动镜像发布固定到 workflow 选定并实际 checkout 的源码修订，不以临时 merge ref 替代源码身份；预览和手动发布共用相同构建与验收入口，常规产品 Release 不触发镜像构建或发布。CI 必须先并行构建 privileged 和 unprivileged 两种 common base，并以源码修订、lock 摘要、运行模式和 fingerprint 校验其短期 artifact；八个最终镜像槽位随后只能消费对应 variant 的 common base，不得在各自 runner 上重复构建公共层。最终镜像槽位可以并行，但必须在 common-base producer 成功后启动。Base 公共镜像同样作为两种模式的独立资产发布，包含公共工具且不包含语言专用工具链。公共缓存层和最终镜像封装前必须停止 Docker socket、daemon 和 containerd，并在数据目录及其父目录没有符号链接、目录及其子路径没有挂载时清空其运行数据，保留安装程序、服务及配置。导出包及镜像 Release/目标下载验证必须拒绝块/字符设备节点和 Docker/containerd 构建运行残留。公开产物不得携带构建期 SSH 私钥或机器身份，首次启动必须通过独立的开机任务、在任何客户端连接前重新生成 host key，同时支持 ssh.socket 激活。构建成功前必须从 sealed 镜像启动全新实例，验证自动生成的 ed25519 key、严格 SSH 登录及完整 readiness；不能由验收脚本手动生成 key 来替代首次启动行为。两种模式均须实际验证 Docker build/run、Compose、网络、卷持久化、daemon 重启及 ed25519 SSH。

管理端验收按配置的 lifecycle profile 复制特权、nesting、UID/GID 映射和 mknod/setxattr interception 白名单，不继承生产设备、网络或凭据。手动镜像 Release 的八套资产在草稿发布前完整校验，作为独立下载资产发布，不进入产品包，不允许在 immutable 发布后追加；产品发布恢复不重新构建镜像。部署地址和实际库存不进入仓库。新镜像在目标服务器下载校验、登记并通过同模式验收后才能成为默认值；导入失败时默认值和已有会话 fingerprint 不变。旧裸镜像退役后仅保留已有引用。

构建时软件源索引更新失败必须立即阻断安装，不得沿用旧索引继续产出。CI 构建宿主使用支持当前 nested Docker/runc 的受维护 Incus 二进制版本；不得通过关闭宿主安全机制、降低工具版本或跳过工作负载测试制造通过结果。临时构建网络设置不进入公开镜像，失败路径必须清理本次拥有的实例和发布 alias。

构建命令仅在所有预期镜像的实体文件存在、资产名称和清单一致、摘要匹配时报告成功；Incus 原生导出命令返回成功不能替代该检查。

## Related ADRs

- [Agent VM 拓扑与恢复边界](../../adr/0028-agent-vm-topology-recovery-boundary.md)
- [Agent VM 仅按内存预留准入](../../adr/0029-agent-vm-memory-reservation-only-admission.md)
- [Agent VM 控制面更新边界](../../adr/0030-agent-vm-control-plane-update-boundary.md)
- [Agent VM 超售的 CPU 启动压力](../../adr/0032-agent-vm-cpu-startup-pressure-for-overcommit.md)
- [Agent VM 容量与清单观测](../../adr/0033-agent-vm-capacity-and-inventory-observability.md)
- [Agent VM Go 常驻控制运行时](../../adr/0037-agent-vm-go-control-runtime.md)
- [原生 Incus Agent 容器生命周期](../../adr/0038-native-incus-agent-container-lifecycle.md)
- [Agent VM 会话固定镜像身份](../../adr/0041-agent-vm-session-pinned-image-identity.md)
- [Agent VM 统一服务安全边界](../../adr/0043-agent-vm-unified-service-security-boundary.md)
- [Agent VM SQLite 到 rqlite 状态迁移](../../adr/0044-agent-vm-state-migration-to-rqlite.md)
- [Deployd 与蓝绿事务](../../adr/0045-agent-vm-deployment-controller.md)
- [维护扫描进展与缓存释放收尾](../../adr/0047-agent-vm-maintenance-progress-and-recovery.md)
- [Agent VM 镜像运行变体](../../adr/0051-agent-vm-image-runtime-variants.md)
- [客户端运行与发布校验边界](../../adr/0052-client-runtime-release-boundary.md)
- [镜像名称与单操作固定](../../adr/0053-image-names-and-operation-pinning.md)
- [VM 保留与租约区间](../../adr/0056-agent-vm-vm-hold-and-lease-bands.md)
- [镜像验收实例的归属与回收](../../adr/0060-agent-vm-verification-instance-reclaim.md)
- [调度簿记与业务状态纪元](../../adr/0061-agent-vm-scheduler-bookkeeping-epoch.md)
- [管理台 per-VM 运行时观测](../../adr/0062-agent-vm-per-vm-runtime-observation.md)
- [被确定性拒绝的 journal operation 必须终结](../../adr/0063-agent-vm-refused-journal-operation-terminalizes.md)

## 相关材料

- [CLI 合同](contracts/cli.md)
- [控制面发布合同](contracts/release.md)
- [管理 API](contracts/management-api.yaml)
- [管理实现合同](contracts/management-api.md)
- [Token API](contracts/token-api.md)
- [Agent API](contracts/agent-api.md)
- [Web Demo 检查面板交互合同](contracts/web-demo-inspector.md)
- [回收设计](RECLAMATION-DESIGN.md)
- [保留设计](RETENTION-DESIGN.md)
- [观测合同](contracts/observability.md)
