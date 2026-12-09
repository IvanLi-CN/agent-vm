import i18n from "i18next";
import { initReactI18next } from "react-i18next";
import type { Locale } from "./types";

const resources = {
  "zh-CN": {
    translation: {
      product: "Agent VM",
      productSub: "检修工作台",
      nav: { overview: "概览", vms: "VM", images: "镜像", operations: "操作与审计", system: "系统" },
      shell: { openMenu: "打开导航", closeMenu: "关闭导航", language: "语言", operator: "维护者", administrator: "单一管理员", synthetic: "合成合同数据", controlObservations: "控制服务观测", managementSession: "已认证管理会话", managementTitle: "Agent VM · 管理台", oidcOnly: "仅支持 OIDC 登录", sessionPending: "正在确认会话", sessionPendingText: "正在确认当前浏览器会话，管理数据将在认证完成后加载。", signedOut: "未登录", signIn: "登录管理台", signInOidc: "使用 OIDC 登录", signInText: "请使用配置的身份提供方登录后继续。", signInAgain: "重新使用 OIDC 登录", sessionExpired: "会话已失效", sessionExpiredText: "当前页面状态已保留。重新登录后会继续查询，未确认的操作不会自动重放。", authFailed: "登录未完成", authFailedText: "身份提供方未完成登录。请重新开始，系统不会显示提供方诊断信息。", authUnavailable: "无法确认会话", authUnavailableText: "认证服务暂时不可用，请重试。", refresh: "刷新", lastUpdated: "观测于 {{time}}" },
      public: { title: "Agent VM", documentTitle: "Agent VM · 公开状态", subtitle: "公开运行状态", intro: "查看服务是否可用和最近一次公开观测。管理操作需要使用配置的 OIDC 身份登录。", signIn: "登录管理台", statusTitle: "服务状态", statusHint: "公开状态按固定间隔更新，不包含管理员身份或管理资源详情。", statusAvailable: "服务可用", statusDegraded: "服务受限", statusUnknown: "状态未知", statusLoading: "正在读取公开状态", statusUnavailable: "公开状态暂时不可用", statusUnavailableText: "状态源没有返回可验证结果，请稍后重试。", statusSummary: "这是面向访客的延迟状态，不代表管理权限或资源明细。", activeSessions: "当前活动会话", observedAt: "最近观测", observation: "观测新鲜度", staleWindow: "允许延迟 {{seconds}} 秒", statusDelayed: "公开状态可能有延迟；管理台需要 OIDC 登录。", authFailed: "登录未完成", authFailedText: "身份提供方未完成登录。你仍可以查看公开状态，然后重新发起 OIDC 登录。", retryStatus: "重新读取" },
      demo: { eyebrow: "安全演示", inspector: "演示控制面板", openInspector: "打开演示控制面板", closeInspector: "收起演示控制面板", dragInspector: "拖动控制面板", dragHandle: "拖动面板", dragHint: "拖动", safeTitle: "仅内存模拟", safeText: "不会连接真实管理 API 或资源。", layout: "面板布局", layoutButton: "控制面板位置", layoutMenu: "选择控制面板位置", layoutLeft: "固定左栏", layoutRight: "固定右栏", layoutFloating: "悬浮", layoutMinimized: "最小化", layoutDocked: "嵌入页面", scene: "场景", persona: "模拟身份", data: "数据密度", network: "网络", access: "操作权限", status: "模拟连接", networkOnline: "在线", networkOffline: "故障", copyShare: "复制分享链接", copied: "链接已复制", copyFailed: "复制失败", copyFailedText: "请从地址栏手动复制安全分享链接。", reset: "重置场景", urlHint: "链接只包含场景、权限、网络和数据设置。", bootFailed: "演示无法启动", bootFailedText: "模拟环境没有准备完成，已阻止应用渲染。", scenes: { normal: "正常运行", capacity: "容量或数据异常", conflict: "冲突或结果不确定", empty: "空状态" }, personas: { admin: "管理员（允许操作）", viewer: "只读访客（拒绝操作）" }, dataModes: { full: "完整数据", minimal: "精简数据" } },
      common: { all: "全部", search: "搜索", clear: "清除", copy: "复制", copied: "已复制", cancel: "取消", confirm: "确认", retry: "重试", loading: "加载中", noData: "暂无记录", viewAll: "查看全部", page: "第 {{page}} 页", previous: "上一页", next: "下一页", close: "关闭", reason: "原因", reasonPlaceholder: "说明这次受控操作的原因（可选）", reasonTooLong: "原因不能超过 512 个字符。", required: "必填", optional: "可选", selected: "已选择", selectedTarget: "当前目标" },
      status: { available: "可用", stale: "已过期", unverified: "未验证", missing: "缺失", failed: "失败", active: "运行中", cached: "已缓存", preparing: "准备中", closing: "收尾中", deleting: "删除中", absent: "不存在", effective: "有效租约", expired: "已过期租约", ready: "就绪", degraded: "降级", unavailable: "不可用", unknown: "未知", passed: "通过", retired: "已退役", verifying: "验证中", running: "运行中", queued: "排队中", reconciling: "恢复核对", succeeded: "已完成", outcome_unknown: "结果未知" },
      overview: { title: "概览", subtitle: "容量、准入、压力与来源新鲜度分开呈现。", admission: "准入", accepting: "可承接新会话", draining: "正在排空", admissionUnknown: "准入状态未知", capacity: "容量余量", cpuRemaining: "逻辑 CPU 余量", cpuTotal: "容器 CPU 容量", memoryRemaining: "逻辑内存余量", memoryTotal: "容器可用内存", disk: "物理磁盘", pressure: "运行压力", pressureDescription: "CPU PSI 与容器内存压力。", cpuSome: "CPU some.avg10", cpuFull: "CPU full.avg10", threshold: "启动压力阈值", memoryPressure: "内存压力", workload: "工作环境计数", sources: "来源新鲜度", noReasons: "没有阻断原因", staleNote: "数据源已超过允许新鲜度，数值不以零替代。", unknownNote: "观测尚未验证，不能据此判定健康。" },
      vms: { title: "VM", subtitle: "定位会话、核对固定镜像与租约，再执行受控动作。", filterState: "状态", filterLease: "租约", filterSearch: "按 task ID 或 session ID 搜索", allStates: "全部状态", allLeases: "全部租约", listTitle: "已有会话 VM", count: "{{count}} 个目标", detailEmpty: "选择一个目标查看身份、影响与动作。", identity: "身份", session: "会话", generation: "generation", image: "固定镜像", resources: "资源", lease: "租约", expires: "到期时间", ports: "端口映射", stateEvidence: "状态依据", updated: "更新时间", actions: "受控动作", actionHint: "动作会重新校验当前版本、generation 与租约。", noResults: "没有符合筛选的 VM。", impact: "影响范围", actionConfirm: "确认 {{action}}", actionConfirmText: "这会影响当前目标及其会话。请核对身份、影响与原因后提交。", previewUnavailable: "无法生成当前操作预览。", submitted: "操作已提交", operationId: "操作 ID", conflict: "目标已变化，请重新核对后再试。", targetChanged: "目标版本已变化", lastError: "安全错误", port: "{{host}} → {{guest}} / {{protocol}}", cpuVcpu: "CPU（vCPU）", memoryBytes: "内存（bytes）", diskBytes: "磁盘（bytes）", portName: "端口名称", protocol: "协议", guestPort: "来宾端口", hostPort: "主机端口" },
      images: { name: "镜像名称", unnamed: "未设置名称", editName: "设置或改绑名称", clearName: "清除名称", confirmName: "名称绑定", nameHint: "名称只影响后续新建；已有会话和操作保持原指纹。目标已有名称时，请先清除。", oldTarget: "原目标", newTarget: "新目标", title: "镜像", subtitle: "管理不可变版本、默认选择和引用安全。", listTitle: "镜像目录", count: "{{count}} 个版本", selected: "已选择", created: "创建时间", detailEmpty: "选择镜像查看验证、引用与可用动作。", version: "版本标签", fingerprint: "fingerprint", architecture: "架构", source: "来源", references: "引用", default: "默认镜像", defaultForNew: "仅影响新会话", integrity: "完整性", suitability: "适用性", findings: "验证发现", import: "导入镜像", trusted: "可信源", local: "本地包", sourceId: "来源 ID", expectedFingerprint: "预期 fingerprint", packageFormat: "包格式", unified: "unified", split: "metadata + rootfs", expectedSize: "预期大小（bytes）", expectedSha: "预期 SHA-256", importReason: "导入原因", startImport: "开始导入", importStarted: "导入操作已创建", changeDefault: "切换默认", retire: "退役", delete: "删除", cannotDelete: "当前不可删除", deleteBlocked: "仍有引用或是默认镜像，后端会拒绝删除。", safeToDelete: "没有已知引用，可请求删除预览。", referenceDefault: "默认", referenceActive: "活跃 VM", referenceCached: "缓存", referenceReleasing: "收尾/清理中", referencePending: "待创建", referenceVerify: "验证中", legacy: "legacy 配置", uploadHint: "完整接收后才进行完整性与适用性验证；本地上传不可续传。" },
      operations: { title: "操作与审计", subtitle: "跟踪持久操作直到明确终态；请求错误不等于 native 失败。", operations: "持久操作", audit: "审计记录", filter: "状态筛选", allStatuses: "全部状态", phase: "阶段", target: "目标", actor: "操作身份", outcome: "结果", occurred: "发生时间", reason: "原因", operation: "操作", safeCode: "安全错误码", runningHint: "运行中的操作每 2 秒重新查询。", unknownHint: "结果未知，先恢复核对，不自动重提。", failedHint: "该操作被 authority 拒绝或失败，可查看安全错误码。", noAudit: "暂无审计事件" },
      system: { title: "系统", subtitle: "组件就绪、状态能力与维护围栏。", productVersion: "产品版本", components: "组件状态", capabilities: "状态能力", maintenance: "受控维护", draining: "排空", reconciliation: "待恢复核对", garbage: "待回收缓存", maintainHint: "维护动作先预览影响，再确认并记录审计。", enterDrain: "进入排空", exitDrain: "退出排空", releaseManaged: "排空期间由发布事务管理恢复准入。", reconcile: "恢复核对", gc: "回收缓存", source: "来源" },
      tokens: { title: "Agent Token", subtitle: "为 Agent API 创建和撤销机器凭据；浏览器不会再次显示已消费的明文。", listTitle: "机器 Token", count: "{{count}} 个 Token", create: "创建 Token", created: "创建时间", expires: "到期时间", scopes: "Scopes", tokenId: "Token ID", active: "有效", revoked: "已撤销", expired: "已过期", noTokens: "暂无机器 Token", createHint: "Token 没有管理员或会话归属；有效 Token 可按 scope 访问允许的会话。", expiresAt: "到期时间", reason: "审计原因", scopeRead: "读取状态与操作结果", scopeOperate: "执行 Agent 操作", scopeSync: "同步会话内容", scopeObserve: "读取管理员观测", operateNeedsRead: "agent:operate 必须显式同时包含 agent:read。", plaintextTitle: "仅显示一次的 Token 明文", plaintextWarning: "请立即复制并安全保存。关闭此提示后，服务不会再次返回 bearer 值。", dismissPlaintext: "隐藏明文", plaintextConsumed: "本次请求返回了安全元数据；明文披露状态已消费，不能重新显示。", createSuccess: "Token 已创建", revoke: "撤销", revokedAt: "撤销时间", revokeConfirm: "撤销后新的 Agent API 授权会被拒绝。", revokeRecoveryHint: "撤销请求的结果可能在连接中断前已提交。请先查询原操作 {{operationId}}，不要创建新的撤销意图。", revokePreviewPending: "撤销预览尚未完成。可以重试预览或取消这次撤销意图。", retryRevokePreviewButton: "重试撤销预览", retryRevokeButton: "按原操作重试撤销", adminSession: "当前管理员会话", principal: "主体", issuer: "Issuer", role: "角色", capabilities: "Capabilities" },
      dialog: { reasonRequired: "请填写操作原因。", confirmDanger: "该动作需要二次确认。", impactSessions: "受影响会话", impactRefs: "受影响镜像引用", expires: "预览有效期至 {{time}}", changes: "变更", preview: "预览依据", submit: "确认提交", noImpact: "没有额外影响。" },
      errors: { image_name_invalid: "名称格式无效", image_name_conflict: "目标已有名称，请先清除", image_not_found: "镜像不存在", authentication_required: "管理员会话已失效，请重新登录。", oidc_unavailable: "身份提供方暂时不可用，请稍后重试。", administrator_required: "当前会话不是管理员会话。", csrf_invalid: "会话安全校验失败，请刷新后重试。", origin_invalid: "请求来源未获允许。", invalid_request: "请求参数无效，请检查后重试。", invalid_state: "请求状态已失效，请重新开始。", stale_target: "目标版本已变化，已拒绝本次操作。请重新加载并预览。", operation_conflict: "相同操作 ID 对应了不同请求。请使用新的操作 ID。", not_found: "请求的资源或操作不存在。", unsupported_action: "当前资源不支持此操作。", permission_denied: "当前模拟身份不允许执行此操作。", token_expired: "Token 已过期，不能继续使用。", token_revoked: "Token 已撤销，不能继续使用。", source_not_allowed: "请求来源未获允许。", upload_too_large: "上传内容超过允许的大小。", staging_capacity_low: "上传暂不可用：预留磁盘空间不足。", fingerprint_mismatch: "上传内容摘要不匹配。", image_not_applicable: "镜像未通过 Agent VM 适用性验证。", image_referenced: "镜像仍被引用，不能删除。", default_image_required: "请先切换默认镜像，再删除此镜像。", capacity_unverified: "容量观测尚未验证，暂不能执行此操作。", admission_denied: "当前准入状态拒绝此操作。", precondition_required: "预览已失效，请重新打开并核对操作。", service_unavailable: "服务暂时不可用，请稍后重试。", state_unavailable: "状态暂时不可用；结果可能未知，请查询操作记录。", rate_limited: "请求过于频繁，请稍后重试。", lease_expired: "租约已过期，请重新加载目标。", task_not_active: "目标会话当前不处于可操作状态。", draining: "系统正在排空，暂不能执行此操作。", mapping_unverified: "网络映射尚未验证，暂不能执行此操作。", cleanup_incomplete: "上一次清理尚未完成，请先查询操作状态。", resource_unverified: "目标资源尚未验证，暂不能执行此操作。", startup_reconcile_required: "启动恢复核对尚未完成，请稍后重试。", internal_error: "请求未完成，未公开内部诊断。", authority_unavailable: "控制权威暂时不可用；结果可能未知，请查询操作记录。", sqlite_unavailable: "状态数据库暂不可用；结果可能未知，请查询操作记录。", action_not_allowed: "当前 VM 状态不允许执行该动作。", network_unavailable: "模拟网络不可用；请求没有离开演示环境。", observation_stale: "来源观测已过期。", observation_unverified: "来源观测尚未验证。", generic: "请求未完成，未公开内部诊断。" },
    },
  },
  en: {
    translation: {
      product: "Agent VM",
      productSub: "Maintenance desk",
      nav: { overview: "Overview", vms: "VMs", images: "Images", operations: "Operations & Audit", system: "System" },
      shell: { openMenu: "Open navigation", closeMenu: "Close navigation", language: "Language", operator: "Operator", administrator: "Sole administrator", synthetic: "Synthetic contract data", controlObservations: "Control service observations", managementSession: "Authenticated management session", managementTitle: "Agent VM · Management desk", oidcOnly: "OIDC sign-in only", sessionPending: "Checking session", sessionPendingText: "The browser session is being verified. Management data will load after authentication.", signedOut: "Signed out", signIn: "Sign in to management", signInOidc: "Continue with OIDC", signInText: "Use the configured identity provider to continue.", signInAgain: "Sign in again with OIDC", sessionExpired: "Session expired", sessionExpiredText: "The current page state is preserved. Sign in again to resume queries; unconfirmed mutations are never replayed automatically.", authFailed: "Sign-in did not complete", authFailedText: "The identity provider did not complete sign-in. Start again; provider diagnostics are not shown.", authUnavailable: "Session unavailable", authUnavailableText: "The authentication service is temporarily unavailable. Try again.", refresh: "Refresh", lastUpdated: "Observed {{time}}" },
      public: { title: "Agent VM", documentTitle: "Agent VM · Public status", subtitle: "Public operational status", intro: "Check service availability and the latest public observation. Management actions require the configured OIDC identity.", signIn: "Sign in to management", statusTitle: "Service status", statusHint: "Public status updates at a fixed interval and excludes administrator identity and management resource details.", statusAvailable: "Service available", statusDegraded: "Service limited", statusUnknown: "Status unknown", statusLoading: "Reading public status", statusUnavailable: "Public status is temporarily unavailable", statusUnavailableText: "The status source did not return a verifiable result. Try again later.", statusSummary: "This is a delayed visitor-facing status and does not represent management access or resource detail.", activeSessions: "Active sessions", observedAt: "Latest observation", observation: "Observation freshness", staleWindow: "Stale after {{seconds}} seconds", statusDelayed: "Public status may be delayed; management access requires OIDC sign-in.", authFailed: "Sign-in did not complete", authFailedText: "The identity provider did not complete sign-in. You can still view public status, then start OIDC sign-in again.", retryStatus: "Read again" },
      common: { all: "All", search: "Search", clear: "Clear", copy: "Copy", copied: "Copied", cancel: "Cancel", confirm: "Confirm", retry: "Retry", loading: "Loading", noData: "No records", viewAll: "View all", page: "Page {{page}}", previous: "Previous", next: "Next", close: "Close", reason: "Reason", reasonPlaceholder: "Explain why this controlled action is needed (optional)", reasonTooLong: "The reason cannot exceed 512 characters.", required: "Required", optional: "Optional", selected: "Selected", selectedTarget: "Selected target" },
      demo: { eyebrow: "SAFE DEMO", inspector: "Demo inspector", openInspector: "Open demo inspector", closeInspector: "Close demo inspector", dragInspector: "Drag inspector", dragHandle: "Drag panel", dragHint: "Drag", safeTitle: "In-memory simulation", safeText: "No real management API or resource is connected.", layout: "Inspector layout", layoutButton: "Inspector position", layoutMenu: "Choose inspector position", layoutLeft: "Left rail", layoutRight: "Right rail", layoutFloating: "Floating", layoutMinimized: "Minimize", layoutDocked: "Docked in page", scene: "Scene", persona: "Simulated identity", data: "Data density", network: "Network", access: "Action access", status: "Simulated connection", networkOnline: "Online", networkOffline: "Fault", copyShare: "Copy share link", copied: "Link copied", copyFailed: "Copy failed", copyFailedText: "Copy the safe share link manually from the address bar.", reset: "Reset scene", urlHint: "The link contains only scene, access, network and data settings.", bootFailed: "Demo could not start", bootFailedText: "The simulated environment was not ready, so the app was not rendered.", scenes: { normal: "Normal operation", capacity: "Capacity or data fault", conflict: "Conflict or unknown outcome", empty: "Empty state" }, personas: { admin: "Admin (actions allowed)", viewer: "Read-only visitor (actions denied)" }, dataModes: { full: "Full data", minimal: "Minimal data" } },
      status: { available: "Available", stale: "Stale", unverified: "Unverified", missing: "Missing", failed: "Failed", active: "Active", cached: "Cached", preparing: "Preparing", closing: "Closing", deleting: "Deleting", absent: "Absent", effective: "Effective lease", expired: "Expired lease", ready: "Ready", degraded: "Degraded", unavailable: "Unavailable", unknown: "Unknown", passed: "Passed", retired: "Retired", verifying: "Verifying", running: "Running", queued: "Queued", reconciling: "Reconciling", succeeded: "Succeeded", outcome_unknown: "Outcome unknown" },
      overview: { title: "Overview", subtitle: "Capacity, admission, pressure and source freshness stay separate.", admission: "Admission", accepting: "Ready for new sessions", draining: "Draining", admissionUnknown: "Admission is unknown", capacity: "Capacity remaining", cpuRemaining: "Logical CPU remaining", cpuTotal: "Container CPU capacity", memoryRemaining: "Logical memory remaining", memoryTotal: "Container memory available", disk: "Physical disk", pressure: "Runtime pressure", pressureDescription: "CPU PSI and container memory pressure.", cpuSome: "CPU some.avg10", cpuFull: "CPU full.avg10", threshold: "Startup pressure threshold", memoryPressure: "Memory pressure", workload: "Workload counts", sources: "Source freshness", noReasons: "No blocking reasons", staleNote: "This source is older than its freshness window; the value is not shown as zero.", unknownNote: "This observation is not verified and cannot be treated as healthy." },
      vms: { title: "VMs", subtitle: "Locate a session, verify its pinned image and lease, then take a controlled action.", filterState: "State", filterLease: "Lease", filterSearch: "Search task ID or session ID", allStates: "All states", allLeases: "All leases", listTitle: "Existing session VMs", count: "{{count}} targets", detailEmpty: "Select a target to see its identity, impact and actions.", identity: "Identity", session: "Session", generation: "Generation", image: "Pinned image", resources: "Resources", lease: "Lease", expires: "Expires", ports: "Port mappings", stateEvidence: "State evidence", updated: "Updated", actions: "Controlled actions", actionHint: "Actions re-check the current version, generation and lease.", noResults: "No VMs match these filters.", impact: "Impact", actionConfirm: "Confirm {{action}}", actionConfirmText: "This will affect the selected target and its session. Verify identity, impact and reason before submitting.", previewUnavailable: "The current action preview could not be created.", submitted: "Operation submitted", operationId: "Operation ID", conflict: "The target changed. Review it again before retrying.", targetChanged: "Target version changed", lastError: "Safe error", port: "{{host}} → {{guest}} / {{protocol}}", cpuVcpu: "CPU (vCPU)", memoryBytes: "Memory (bytes)", diskBytes: "Disk (bytes)", portName: "Port name", protocol: "Protocol", guestPort: "Guest port", hostPort: "Host port" },
      images: { name: "Image name", unnamed: "No name", editName: "Set or rebind name", clearName: "Clear name", confirmName: "name binding", nameHint: "Names affect new sessions only. Existing sessions and operations keep their fingerprint. Clear the target name before rebinding.", oldTarget: "Previous target", newTarget: "New target", title: "Images", subtitle: "Manage immutable versions, default selection and reference safety.", listTitle: "Image catalog", count: "{{count}} versions", selected: "Selected", created: "Created", detailEmpty: "Select an image to review verification, references and actions.", version: "Version label", fingerprint: "Fingerprint", architecture: "Architecture", source: "Source", references: "References", default: "Default image", defaultForNew: "Applies to new sessions only", integrity: "Integrity", suitability: "Suitability", findings: "Verification findings", import: "Import image", trusted: "Trusted source", local: "Local package", sourceId: "Source ID", expectedFingerprint: "Expected fingerprint", packageFormat: "Package format", unified: "Unified", split: "Metadata + rootfs", expectedSize: "Expected size (bytes)", expectedSha: "Expected SHA-256", importReason: "Import reason", startImport: "Start import", importStarted: "Import operation created", changeDefault: "Select default", retire: "Retire", delete: "Delete", cannotDelete: "Cannot delete now", deleteBlocked: "There are references or this is the default; the authority will reject deletion.", safeToDelete: "No known references; request a deletion preview.", referenceDefault: "Default", referenceActive: "Active VMs", referenceCached: "Cached", referenceReleasing: "Releasing or cleanup", referencePending: "Pending creation", referenceVerify: "Verifying", legacy: "Legacy config", uploadHint: "Integrity and suitability checks start after the complete stream is received; local uploads cannot resume." },
      operations: { title: "Operations & Audit", subtitle: "Track durable operations to a clear terminal state; a request error is not native failure.", operations: "Durable operations", audit: "Audit records", filter: "Status filter", allStatuses: "All statuses", phase: "Phase", target: "Target", actor: "Actor", outcome: "Outcome", occurred: "Occurred", reason: "Reason", operation: "Operation", safeCode: "Safe error code", runningHint: "Running operations refresh every 2 seconds.", unknownHint: "The outcome is unknown. Reconcile before starting another operation.", failedHint: "The authority rejected or failed this operation; inspect its safe error code.", noAudit: "No audit events" },
      system: { title: "System", subtitle: "Component readiness, state capabilities and maintenance fences.", productVersion: "Product version", components: "Components", capabilities: "State capabilities", maintenance: "Controlled maintenance", draining: "Draining", reconciliation: "Reconciliation pending", garbage: "Garbage collection pending", maintainHint: "Preview impact, confirm, and record an audit event for maintenance actions.", enterDrain: "Enter drain", exitDrain: "Exit drain", releaseManaged: "Admission recovery is managed by the active release transaction while draining.", reconcile: "Reconcile", gc: "Garbage collect", source: "Source" },
      tokens: { title: "Agent tokens", subtitle: "Create and revoke machine credentials for the Agent API; consumed plaintext is never returned again.", listTitle: "Machine tokens", count: "{{count}} tokens", create: "Create token", created: "Created", expires: "Expires", scopes: "Scopes", tokenId: "Token ID", active: "Active", revoked: "Revoked", expired: "Expired", noTokens: "No machine tokens", createHint: "Tokens have no administrator or session ownership; a valid scope may access any permitted session.", expiresAt: "Expiration", reason: "Audit reason", scopeRead: "Read status and operation results", scopeOperate: "Run Agent actions", scopeSync: "Sync session content", scopeObserve: "Read administrator observations", operateNeedsRead: "agent:operate must explicitly include agent:read.", plaintextTitle: "Token plaintext — show once", plaintextWarning: "Copy and store it securely now. After this notice is dismissed, the service will not return the bearer value.", dismissPlaintext: "Hide plaintext", plaintextConsumed: "This request returned safe metadata only; the plaintext disclosure latch is consumed and cannot be reopened.", createSuccess: "Token created", revoke: "Revoke", revokedAt: "Revoked", revokeConfirm: "New Agent API authorization using this Token will be rejected after revocation.", revokeRecoveryHint: "The revoke request may have committed before the connection failed. Check the original operation {{operationId}} before creating a new revoke intent.", revokePreviewPending: "The revoke preview is still pending. Retry the preview or cancel this revoke intent.", retryRevokePreviewButton: "Retry revoke preview", retryRevokeButton: "Retry the original revoke", adminSession: "Current administrator session", principal: "Principal", issuer: "Issuer", role: "Role", capabilities: "Capabilities" },
      dialog: { reasonRequired: "Enter a reason for this action.", confirmDanger: "This action requires a second confirmation.", impactSessions: "Affected sessions", impactRefs: "Affected image references", expires: "Preview valid until {{time}}", changes: "Changes", preview: "Preview basis", submit: "Confirm and submit", noImpact: "No additional impact." },
      errors: { image_name_invalid: "Invalid image name", image_name_conflict: "Clear the target name before rebinding", image_not_found: "Image not found", authentication_required: "The administrator session is no longer valid. Sign in again.", oidc_unavailable: "The identity provider is temporarily unavailable. Try again later.", administrator_required: "The current session is not an administrator session.", csrf_invalid: "The session security check failed. Refresh and try again.", origin_invalid: "The request origin is not allowed.", invalid_request: "The request parameters are invalid. Check them and try again.", invalid_state: "The request state is no longer valid. Start again.", stale_target: "The target version changed, so this action was rejected. Reload and preview again.", operation_conflict: "This operation ID was used for a different request. Use a new operation ID.", not_found: "The requested resource or operation was not found.", unsupported_action: "This action is not supported for the current resource.", permission_denied: "The simulated identity is not allowed to perform this action.", token_expired: "The Token has expired and cannot be used.", token_revoked: "The Token has been revoked and cannot be used.", source_not_allowed: "The requested source is not allowed.", upload_too_large: "The uploaded content exceeds the allowed size.", staging_capacity_low: "Upload is temporarily unavailable because the staging reserve is low.", fingerprint_mismatch: "The uploaded content digest does not match.", image_not_applicable: "The image has not passed Agent VM suitability checks.", image_referenced: "The image is still referenced and cannot be deleted.", default_image_required: "Select another default image before deleting this one.", capacity_unverified: "Capacity has not been verified, so this action is blocked.", admission_denied: "The current admission state rejects this action.", precondition_required: "The preview expired; open it again and verify the action.", service_unavailable: "The service is temporarily unavailable. Try again later.", state_unavailable: "State is temporarily unavailable; query the operation because the outcome may be unknown.", rate_limited: "Too many requests. Try again later.", lease_expired: "The lease has expired. Reload the target.", task_not_active: "The target session is not currently actionable.", draining: "The system is draining, so this action is blocked.", mapping_unverified: "The network mapping is not verified, so this action is blocked.", cleanup_incomplete: "Previous cleanup is incomplete; query the operation first.", resource_unverified: "The target resource is not verified, so this action is blocked.", startup_reconcile_required: "Startup reconciliation is incomplete. Try again later.", internal_error: "The request did not complete. Internal diagnostics were not exposed.", authority_unavailable: "The control authority is temporarily unavailable; the outcome may be unknown. Query operations.", sqlite_unavailable: "The state database is temporarily unavailable; query the operation because the outcome may be unknown.", action_not_allowed: "This VM state does not allow that action.", network_unavailable: "The simulated network is unavailable; no request left the demo.", observation_stale: "The source observation is stale.", observation_unverified: "The source observation is unverified.", generic: "The request did not complete. Internal diagnostics were not exposed." },
    },
  },
};

function browserLocale(): Locale {
  if (typeof navigator !== "undefined" && navigator.language.toLowerCase().startsWith("zh")) return "zh-CN";
  return "en";
}

export function resolveLocale(): Locale {
  if (typeof window === "undefined") return "en";
  const saved = window.localStorage.getItem("agent-vm-locale");
  return saved === "zh-CN" || saved === "en" ? saved : browserLocale();
}

function syncDocumentLanguage(language: string): void {
  if (typeof document === "undefined") return;
  document.documentElement.lang = language === "zh-CN" ? "zh-CN" : "en";
}

i18n.on("languageChanged", syncDocumentLanguage);
void i18n.use(initReactI18next).init({ resources, lng: resolveLocale(), fallbackLng: "en", interpolation: { escapeValue: false } }).then(() => syncDocumentLanguage(i18n.language));

i18n.addResource("zh-CN", "translation", "vms.selectedTarget", "已选择");
i18n.addResource("en", "translation", "vms.selectedTarget", "Selected");
i18n.addResource("zh-CN", "translation", "vms.columnVM", "VM / 会话");
i18n.addResource("en", "translation", "vms.columnVM", "VM / session");
i18n.addResource("zh-CN", "translation", "vms.columnState", "状态");
i18n.addResource("en", "translation", "vms.columnState", "State");
i18n.addResource("zh-CN", "translation", "vms.columnCPU", "CPU（使用 / 分配）");
i18n.addResource("en", "translation", "vms.columnCPU", "CPU (usage / allocation)");
i18n.addResource("zh-CN", "translation", "vms.columnMemory", "内存（使用 / 分配）");
i18n.addResource("en", "translation", "vms.columnMemory", "Memory (usage / allocation)");
i18n.addResource("zh-CN", "translation", "vms.columnDisk", "磁盘（使用 / 分配）");
i18n.addResource("en", "translation", "vms.columnDisk", "Disk (usage / allocation)");
i18n.addResource("zh-CN", "translation", "vms.columnLeaseUpdated", "租约 / 更新");
i18n.addResource("en", "translation", "vms.columnLeaseUpdated", "Lease / updated");
i18n.addResource("zh-CN", "translation", "vms.tableLabel", "VM 列表");
i18n.addResource("en", "translation", "vms.tableLabel", "VM table");
i18n.addResource("zh-CN", "translation", "vms.usagePartial", "部分 VM 使用量已过期或不可用，表格中显示为 —。");
i18n.addResource("en", "translation", "vms.usagePartial", "Some VM usage values are stale or unavailable and shown as —.");
i18n.addResource("zh-CN", "translation", "vms.usageUnavailable", "使用量观测暂时不可用。");
i18n.addResource("en", "translation", "vms.usageUnavailable", "Usage observation is temporarily unavailable.");
i18n.addResource("zh-CN", "translation", "vms.usageUnknown", "使用量未观测。");
i18n.addResource("en", "translation", "vms.usageUnknown", "Usage is unobserved.");
i18n.addResource("zh-CN", "translation", "vms.usageStale", "使用量已过期。");
i18n.addResource("en", "translation", "vms.usageStale", "Usage is stale.");
i18n.addResource("zh-CN", "translation", "vms.backToList", "返回列表");
i18n.addResource("en", "translation", "vms.backToList", "Back to list");
i18n.addResource("zh-CN", "translation", "vms.closeDetail", "关闭详情");
i18n.addResource("en", "translation", "vms.closeDetail", "Close details");
i18n.addResource("zh-CN", "translation", "vms.detailTitle", "VM 详情");
i18n.addResource("en", "translation", "vms.detailTitle", "VM details");
i18n.addResource("zh-CN", "translation", "vms.observation.observation_failed", "使用量观测失败。");
i18n.addResource("en", "translation", "vms.observation.observation_failed", "Usage observation failed.");
i18n.addResource("zh-CN", "translation", "vms.observation.observation_timeout", "使用量观测超时。");
i18n.addResource("en", "translation", "vms.observation.observation_timeout", "Usage observation timed out.");
i18n.addResource("zh-CN", "translation", "vms.observation.observation_canceled", "使用量观测已取消。");
i18n.addResource("en", "translation", "vms.observation.observation_canceled", "Usage observation was canceled.");
i18n.addResource("zh-CN", "translation", "vms.observation.observation_deferred", "使用量观测排队超时，稍后重试。");
i18n.addResource("en", "translation", "vms.observation.observation_deferred", "Usage observation was deferred; retry later.");
i18n.addResource("zh-CN", "translation", "vms.observation.not_active", "工作环境未运行，无使用量。");
i18n.addResource("en", "translation", "vms.observation.not_active", "The work environment is not running, so there is no usage.");
i18n.addResource("zh-CN", "translation", "images.expectedMetadataSha", "预期 metadata SHA-256");
i18n.addResource("zh-CN", "translation", "images.expectedRootfsSha", "预期 rootfs SHA-256");
i18n.addResource("zh-CN", "translation", "images.packageFile", "unified 镜像包");
i18n.addResource("zh-CN", "translation", "images.metadataFile", "metadata 文件");
i18n.addResource("zh-CN", "translation", "images.rootfsFile", "rootfs 文件");
i18n.addResource("zh-CN", "translation", "images.chooseFile", "选择文件");
i18n.addResource("zh-CN", "translation", "images.fileRequired", "请先选择完整的镜像文件。");
i18n.addResource("zh-CN", "translation", "images.expectedShaRequired", "请填写预期 SHA-256。");
i18n.addResource("zh-CN", "translation", "images.targetUnavailable", "镜像目录版本不可用，请刷新后重试。");
i18n.addResource("en", "translation", "images.expectedMetadataSha", "Expected metadata SHA-256");
i18n.addResource("en", "translation", "images.expectedRootfsSha", "Expected rootfs SHA-256");
i18n.addResource("en", "translation", "images.packageFile", "Unified image package");
i18n.addResource("en", "translation", "images.metadataFile", "Metadata file");
i18n.addResource("en", "translation", "images.rootfsFile", "Rootfs file");
i18n.addResource("en", "translation", "images.chooseFile", "Choose a file");
i18n.addResource("en", "translation", "images.fileRequired", "Select the complete image content first.");
i18n.addResource("en", "translation", "images.expectedShaRequired", "Enter the expected SHA-256.");
i18n.addResource("en", "translation", "images.targetUnavailable", "The image catalog version is unavailable. Refresh and try again.");
i18n.addResource("zh-CN", "translation", "images.uploadHint", "完整接收后才进行完整性与适用性验证；上传中断后可重新选择内容继续原操作。");
i18n.addResource("en", "translation", "images.uploadHint", "Integrity and suitability checks start after the complete stream is received; reselect the content to continue an interrupted upload.");
i18n.addResource("zh-CN", "translation", "errors.resource_insufficient", "可用资源不足，暂不能执行此操作。");
i18n.addResource("zh-CN", "translation", "errors.watermarks_unreachable", "资源水位观测不可验证，暂不能执行此操作。");
i18n.addResource("zh-CN", "translation", "errors.controller_lease_required", "控制器租约尚未建立，暂不能执行此操作。");
i18n.addResource("zh-CN", "translation", "errors.state_unverified", "目标状态尚未验证，暂不能执行此操作。");
i18n.addResource("en", "translation", "errors.resource_insufficient", "Available resources are insufficient for this action.");
i18n.addResource("en", "translation", "errors.watermarks_unreachable", "Resource watermark observations could not be verified.");
i18n.addResource("en", "translation", "errors.controller_lease_required", "A controller lease is required before this action can proceed.");
i18n.addResource("en", "translation", "errors.state_unverified", "The target state is not verified, so this action is blocked.");
i18n.addResource("zh-CN", "translation", "tokens.scopeRequired", "至少选择一个 Token scope。");
i18n.addResource("zh-CN", "translation", "tokens.expiryRequired", "请输入未来的到期时间。");
i18n.addResource("zh-CN", "translation", "tokens.retryCreate", "可使用同一操作 ID 重试本次请求：{{operationId}}");
i18n.addResource("zh-CN", "translation", "tokens.retryCreateButton", "重试同一操作");
i18n.addResource("zh-CN", "translation", "tokens.permissionDenied", "当前管理员会话没有 manage_tokens 能力；Token 端点不可用。");
i18n.addResource("zh-CN", "translation", "tokens.operationRecoveryHint", "请求结果可能在连接中断前已提交。请先查询操作 {{operationId}}，不要直接重提未知请求。");
i18n.addResource("zh-CN", "translation", "tokens.checkOperation", "查询操作状态");
i18n.addResource("zh-CN", "translation", "tokens.operationStatus", "操作状态：{{status}}。只有明确失败且未产生结果时才允许复用原操作 ID。");
i18n.addResource("zh-CN", "translation", "tokens.operationNotFound", "暂时没有权威的操作结果，不能据此创建替代 Token。请稍后再次查询；在明确确认原操作未提交前不要重提。");
i18n.addResource("zh-CN", "translation", "tokens.roleAdministrator", "管理员");
i18n.addResource("zh-CN", "translation", "common.copyFailed", "复制失败，请手动复制。");
i18n.addResource("en", "translation", "tokens.scopeRequired", "Select at least one Token scope.");
i18n.addResource("en", "translation", "tokens.expiryRequired", "Enter an expiration time in the future.");
i18n.addResource("en", "translation", "tokens.retryCreate", "Retry this request with the same operation ID: {{operationId}}");
i18n.addResource("en", "translation", "tokens.retryCreateButton", "Retry same operation");
i18n.addResource("en", "translation", "tokens.permissionDenied", "This administrator session lacks manage_tokens; Token endpoints are unavailable.");
i18n.addResource("en", "translation", "tokens.operationRecoveryHint", "The request may have committed before the connection failed. Query operation {{operationId}} before retrying.");
i18n.addResource("en", "translation", "tokens.checkOperation", "Check operation status");
i18n.addResource("en", "translation", "tokens.operationStatus", "Operation status: {{status}}. Reuse the operation ID only after an authoritative failure with no result.");
i18n.addResource("en", "translation", "tokens.operationNotFound", "No authoritative operation result is available, so a replacement Token is blocked. Check again later; do not retry until the original operation is confirmed not to have committed.");
i18n.addResource("en", "translation", "tokens.roleAdministrator", "Administrator");
i18n.addResource("en", "translation", "common.copyFailed", "Copy failed; copy it manually.");
i18n.addResource("zh-CN", "translation", "operationRecovery.title", "操作恢复核对");
i18n.addResource("zh-CN", "translation", "operationRecovery.checking", "正在查询原操作，确认连接中断前是否已经提交。");
i18n.addResource("zh-CN", "translation", "operationRecovery.resolved", "原操作已确定为{{status}}，现在可以开始新的操作意图。");
i18n.addResource("zh-CN", "translation", "operationRecovery.blocked", "原操作仍为{{status}}，在得到权威终态前不会允许新的操作。");
i18n.addResource("zh-CN", "translation", "operationRecovery.notFound", "暂时没有找到原操作的权威结果；请再次查询，确认前不要发起新的操作。");
i18n.addResource("zh-CN", "translation", "operationRecovery.error", "无法核对原操作；请再次查询，确认前不要发起新的操作。");
i18n.addResource("zh-CN", "translation", "operationRecovery.retry", "再次查询");
i18n.addResource("zh-CN", "translation", "errors.operationRecoveryRequired", "请先完成原操作核对，再发起新的操作。");
i18n.addResource("en", "translation", "operationRecovery.title", "Operation recovery");
i18n.addResource("en", "translation", "operationRecovery.checking", "Checking the original operation to confirm whether it committed before the connection failed.");
i18n.addResource("en", "translation", "operationRecovery.resolved", "The original operation is confirmed {{status}}. You can start a new intent.");
i18n.addResource("en", "translation", "operationRecovery.blocked", "The original operation is still {{status}}. New actions stay blocked until an authoritative terminal result exists.");
i18n.addResource("en", "translation", "operationRecovery.notFound", "No authoritative result for the original operation is available. Check again before starting a new action.");
i18n.addResource("en", "translation", "operationRecovery.error", "The original operation could not be reconciled. Check again before starting a new action.");
i18n.addResource("en", "translation", "operationRecovery.retry", "Check again");
i18n.addResource("en", "translation", "errors.operationRecoveryRequired", "Reconcile the original operation before starting a new action.");
i18n.addResource("zh-CN", "translation", "status.pinned", "保留中");
i18n.addResource("en", "translation", "status.pinned", "Held");
i18n.addResource("zh-CN", "translation", "vms.pinnedAt", "保留时间");
i18n.addResource("en", "translation", "vms.pinnedAt", "Held at");
i18n.addResource("zh-CN", "translation", "vms.pinReason", "保留理由");
i18n.addResource("en", "translation", "vms.pinReason", "Hold reason");
i18n.addResource("zh-CN", "translation", "vms.pinnedDestroyWarning", "该 VM 处于保留状态：{{reason}}。原到期时间 {{at}}；销毁会删除这个受保护的工作环境。");
i18n.addResource("en", "translation", "vms.pinnedDestroyWarning", "This VM is held: {{reason}}. The frozen expiry was {{at}}; destroying it removes this protected work environment.");
i18n.addResource("zh-CN", "translation", "errors.lease_pinned", "VM 处于保留状态，请先取消保留。");
i18n.addResource("en", "translation", "errors.lease_pinned", "The VM is held; clear the hold first.");
i18n.addResource("zh-CN", "translation", "errors.already_pinned", "VM 已经处于保留状态。");
i18n.addResource("en", "translation", "errors.already_pinned", "The VM is already held.");
i18n.addResource("zh-CN", "translation", "errors.not_pinned", "VM 当前没有保留。");
i18n.addResource("en", "translation", "errors.not_pinned", "The VM is not held.");
i18n.addResource("zh-CN", "translation", "dialog.pinnedVmDestroyed", "销毁保留中的 VM");
i18n.addResource("en", "translation", "dialog.pinnedVmDestroyed", "Destroy held VM");
i18n.addResource("zh-CN", "translation", "dialog.holdStateChanged", "VM 保留状态变更");
i18n.addResource("en", "translation", "dialog.holdStateChanged", "VM hold changed");
i18n.addResource("zh-CN", "translation", "vms.tabs", "VM 详情标签");
i18n.addResource("en", "translation", "vms.tabs", "VM detail tabs");
i18n.addResource("zh-CN", "translation", "vms.tabDetail", "基础信息");
i18n.addResource("en", "translation", "vms.tabDetail", "Basics");
i18n.addResource("zh-CN", "translation", "vms.tabMetrics", "性能指标");
i18n.addResource("en", "translation", "vms.tabMetrics", "Metrics");
i18n.addResource("zh-CN", "translation", "vms.tabActions", "动作");
i18n.addResource("en", "translation", "vms.tabActions", "Actions");
i18n.addResource("zh-CN", "translation", "vms.filterHold", "保留");
i18n.addResource("en", "translation", "vms.filterHold", "Hold");
i18n.addResource("zh-CN", "translation", "vms.allHolds", "全部保留");
i18n.addResource("en", "translation", "vms.allHolds", "All holds");
i18n.addResource("zh-CN", "translation", "vms.notHeld", "未保留");
i18n.addResource("en", "translation", "vms.notHeld", "Not held");
i18n.addResource("zh-CN", "translation", "vms.resourceAllocation", "资源分配");
i18n.addResource("en", "translation", "vms.resourceAllocation", "Resource allocation");
i18n.addResource("zh-CN", "translation", "vms.leaseFrozen", "已冻结");
i18n.addResource("en", "translation", "vms.leaseFrozen", "Frozen");
i18n.addResource("zh-CN", "translation", "vms.holdTitle", "保留详情");
i18n.addResource("en", "translation", "vms.holdTitle", "Hold details");
i18n.addResource("zh-CN", "translation", "vms.frozenExpires", "冻结到期");
i18n.addResource("en", "translation", "vms.frozenExpires", "Frozen expiry");
i18n.addResource("zh-CN", "translation", "vms.notRecorded", "未记录");
i18n.addResource("en", "translation", "vms.notRecorded", "Not recorded");
i18n.addResource("zh-CN", "translation", "vms.observedAt", "观测时间");
i18n.addResource("en", "translation", "vms.observedAt", "Observed");
i18n.addResource("zh-CN", "translation", "vms.nativeState", "原生状态");
i18n.addResource("en", "translation", "vms.nativeState", "Native state");
i18n.addResource("zh-CN", "translation", "vms.guestAvailability", "Guest 可用性");
i18n.addResource("en", "translation", "vms.guestAvailability", "Guest availability");
i18n.addResource("zh-CN", "translation", "vms.guestReady", "就绪");
i18n.addResource("en", "translation", "vms.guestReady", "Ready");
i18n.addResource("zh-CN", "translation", "vms.guestUnavailable", "不可用");
i18n.addResource("en", "translation", "vms.guestUnavailable", "Unavailable");
i18n.addResource("zh-CN", "translation", "vms.guestUnknown", "未知");
i18n.addResource("en", "translation", "vms.guestUnknown", "Unknown");
i18n.addResource("zh-CN", "translation", "vms.cpuUsage", "CPU 使用率");
i18n.addResource("en", "translation", "vms.cpuUsage", "CPU usage");
i18n.addResource("zh-CN", "translation", "vms.cpuQuota", "{{count}} vCPU 配额");
i18n.addResource("en", "translation", "vms.cpuQuota", "{{count}} vCPU quota");
i18n.addResource("zh-CN", "translation", "vms.memoryUsed", "内存使用");
i18n.addResource("en", "translation", "vms.memoryUsed", "Memory used");
i18n.addResource("zh-CN", "translation", "vms.memoryPeak", "内存峰值");
i18n.addResource("en", "translation", "vms.memoryPeak", "Peak memory");
i18n.addResource("zh-CN", "translation", "vms.diskUsed", "根磁盘使用");
i18n.addResource("en", "translation", "vms.diskUsed", "Root disk used");
i18n.addResource("zh-CN", "translation", "vms.networkReceived", "网络接收（累计）");
i18n.addResource("en", "translation", "vms.networkReceived", "Network received (cumulative)");
i18n.addResource("zh-CN", "translation", "vms.networkSent", "网络发送（累计）");
i18n.addResource("en", "translation", "vms.networkSent", "Network sent (cumulative)");
i18n.addResource("zh-CN", "translation", "vms.processCount", "进程数");
i18n.addResource("en", "translation", "vms.processCount", "Processes");
i18n.addResource("zh-CN", "translation", "vms.sampling", "采样中");
i18n.addResource("en", "translation", "vms.sampling", "Sampling");
i18n.addResource("zh-CN", "translation", "vms.observationUnavailable", "观测不可用");
i18n.addResource("en", "translation", "vms.observationUnavailable", "Observation unavailable");
i18n.addResource("zh-CN", "translation", "vms.observation.unavailable", "观测不可用。");
i18n.addResource("en", "translation", "vms.observation.unavailable", "Observation is unavailable.");
i18n.addResource("zh-CN", "translation", "vms.observation.native_unavailable", "无法读取原生状态。");
i18n.addResource("en", "translation", "vms.observation.native_unavailable", "Native status could not be read.");
i18n.addResource("zh-CN", "translation", "vms.observation.native_missing", "原生实例不存在。");
i18n.addResource("en", "translation", "vms.observation.native_missing", "The native instance is missing.");
i18n.addResource("zh-CN", "translation", "vms.observation.native_unverified", "原生观测尚未验证。");
i18n.addResource("en", "translation", "vms.observation.native_unverified", "Native observation is not verified.");
i18n.addResource("zh-CN", "translation", "vms.observation.state_unverified", "原生状态无法验证。");
i18n.addResource("en", "translation", "vms.observation.state_unverified", "Native status could not be verified.");
i18n.addResource("zh-CN", "translation", "vms.observation.ownership_unverified", "原生实例归属无法验证。");
i18n.addResource("en", "translation", "vms.observation.ownership_unverified", "Native instance ownership could not be verified.");
i18n.addResource("zh-CN", "translation", "vms.observation.guest_unavailable", "有效租约没有运行中的 guest。");
i18n.addResource("en", "translation", "vms.observation.guest_unavailable", "The effective lease has no running guest.");
i18n.addResource("zh-CN", "translation", "vms.observation.stale", "观测已过期，最后一次成功的值不再新鲜。");
i18n.addResource("en", "translation", "vms.observation.stale", "The observation is stale; the last successful values are no longer fresh.");
i18n.addResource("zh-CN", "translation", "vms.observation.refreshFailed", "刷新失败，显示最后一次观测。");
i18n.addResource("en", "translation", "vms.observation.refreshFailed", "Refresh failed; showing the last observation.");
i18n.addResource("zh-CN", "translation", "vms.observation.firstLoadFailed", "无法读取观测，请重试。");
i18n.addResource("en", "translation", "vms.observation.firstLoadFailed", "The observation could not be read. Try again.");
i18n.addResource("zh-CN", "translation", "vms.observation.notRunning", "VM 未运行，没有运行时指标。");
i18n.addResource("en", "translation", "vms.observation.notRunning", "The VM is not running; no runtime metrics are available.");
i18n.addResource("zh-CN", "translation", "shell.theme", "主题");
i18n.addResource("en", "translation", "shell.theme", "Theme");
i18n.addResource("zh-CN", "translation", "shell.themeLight", "浅色");
i18n.addResource("en", "translation", "shell.themeLight", "Light");
i18n.addResource("zh-CN", "translation", "shell.themeDark", "深色");
i18n.addResource("en", "translation", "shell.themeDark", "Dark");
i18n.addResource("zh-CN", "translation", "shell.themeSystem", "跟随系统");
i18n.addResource("en", "translation", "shell.themeSystem", "Follow system");
i18n.addResource("zh-CN", "translation", "shell.themeCurrent", "主题：{{theme}}，点击切换");
i18n.addResource("en", "translation", "shell.themeCurrent", "Theme: {{theme}}. Activate to switch.");

export async function changeLocale(locale: Locale): Promise<void> {
  if (typeof window !== "undefined") window.localStorage.setItem("agent-vm-locale", locale);
  await i18n.changeLanguage(locale);
}

export default i18n;
