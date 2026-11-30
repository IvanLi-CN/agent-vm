# ADR 0060：镜像验收实例的归属标记与回收

状态：已接受。

## 背景

`IncusClient.VerifyImage` 为每个候选镜像创建临时 system container 执行验收，随后在单个 `defer` 中删除。该删除只执行一次；失败时错误并入 `UncertainError` 返回给管理操作，没有重试路径。验收实例创建时为非 ephemeral，也没有任何 `user.agent-vm.*` 配置，因此它既不会被 Incus 在停机时回收，也无法进入会话 ownership 校验（要求 `managed`、`task`、`session`、`generation` 四键齐全），任何维护扫描都不会认出它。

实际后果是：一次删除失败即可永久留下一个占用根卷的实例；`incus storage volume list` 显示 `USED BY 1`，而会话清单仍报告健康。重复的验收失败会累积。

## 决定

验收实例必须自证归属并可被自动回收。

创建时使用 `--ephemeral`，由 Incus 在实例停机后回收；同时写入 `user.agent-vm.image-check=<镜像 fingerprint>`。该标记不复用 `user.agent-vm.managed`：后者是会话所有权入口，配合缺失的 task/session/generation 会让既有 ownership 校验进入"配置不完整"分支，制造新的误判面。`InitVerification` 同时要求镜像参数本身是合法 fingerprint，避免把一个无法归属的值写进标记。

`ephemeral` 只覆盖"自行停机后被回收"，无法覆盖"仍在运行就失败"和"删除请求本身失败"，因此必须另设清扫。

新增 `native.VerificationInventory`，从 `/1.0/instances?recursion=2` 枚举实例并分为两类：名字前缀与标记同时成立、且标记值匹配 fingerprint 模式的，是可回收候选；只满足其中一半的，进入 unattributed 报告，永不被删除。清单任何一项无法解析时整轮返回错误，不返回部分结果，因为部分清单在下游会被读成"其余都不存在"。缺 `created_at` 的候选同样降级为 unattributed：年龄是唯一证明验收已结束的正向证据，读不到就不能当作无限早的残留。

清扫挂在 age-GC lane，每轮至多删除 8 个，使用 lane 预算的四分之一，最多每小时一次。守卫顺序为：跨进程 `management-resource:image-storage` 锁 try-lock 成功，然后才读取清单。该锁是"没有验收在飞"的可验证证据——管理侧在整个导入（含镜像验收）期间持有它，双槽位共享同一锁目录；持锁失败时本轮放弃且不消耗小时配额，控制器崩溃时 flock 随进程释放，正是需要清扫的场景。

删除沿用既有 `Guest.Delete`；"实例已不存在"的诊断视为成功，覆盖"ephemeral 已被 Incus 回收"的竞态。该判断使用独立的 `IsInstanceGone`，不复用 `IsNotFound`：后者为持久 destroy 收尾要求整行精确匹配，而 `incus delete` 会把同一个 not-found 包在 `Failed checking instance exists "local:<name>"` 前缀里，用严格谓词会把它误判为失败。`IsInstanceGone` 仍要求诊断中出现确切实例名与 `Instance not found`，且永不信任被截断的输出。失败只记录并继续下一个候选，下一轮重试。清扫不使用 mutation worker 身份、不写持久状态、不推进 maintenance cursor，因此不进入 admission 闸门；`VerifyImage` 原有的 `UncertainError` 上报保持不变，清扫只是兜底而非替代。

## 取舍

不复用 `managed` 标记换取的是新增一个配置键和一条独立的枚举路径；相比之下，复用会让验收实例在半可信状态下进入会话归属比较，风险更大。

选择"标记 + 前缀同时成立"而非"仅按前缀删除"：前缀是可猜的命名约定，仅凭它删除等于对外来实例的猜测，一旦运维在同一 project 用一个相似名字创建了无关容器就会被误删。代价是 Issue 中已泄漏的那个实例没有标记，清扫不会处理它，只能由运维核对后手工删除；这是 fail-closed 的必然结果。

选择 age-GC lane 而非新增独立 lane：省去一个持久游标字段和新的时间门控，代价是清扫最长延迟一个 age-GC 周期（15 分钟）加上一小时节流。验收本身有 2 分钟上限，15 分钟的最小年龄阈值保证不会与在飞验收竞争。

不采用"在 `defer` 中重试删除"：重试仍可能全部失败，且把失败处理塞回验收路径会拉长一次验收的阻塞时间。清扫是最终一致的安全网，验收路径保持单次、可解释的语义。

镜像构建实例（`images/scripts/build_images.ts`）同样只有 `user.agent-vm.image-build` 标记且非 ephemeral，属于同一类泄漏面，但不在本决定范围内。

## 验证

`native` 覆盖：`InitVerification` 的 argv 必须包含 `--ephemeral` 与标记键，非 fingerprint 镜像在调用 Incus 之前被拒绝；清单解析区分已归属与未归属，名字前缀单独出现、标记单独出现、标记值非法、缺 `created_at` 均不得成为删除候选，其中缺 `created_at` 必须降级为未归属而非整轮失败；结构损坏的清单整轮报错；清单查询必须带配置的 project 与 `recursion=2`。`lifecycle` 覆盖：只删除达到最小年龄的候选；镜像存储锁被占用时零删除且不消耗小时配额；未归属实例零删除；删除返回 not-found 计为成功，并以回收计数区分“已回收”与“删除失败”；单轮上限截断；清单读取失败不计入节流。节流状态是进程内的，重启后从零值开始，下一次 age-GC tick 会立即清扫并重新开始一小时窗口。隔离 Incus 验收在既有镜像验收流程前后对比清单，断言本次验收没有改变实例清单且夹具实例仍可归属；另有一项隔离验收故意不清理验收实例，断言它仍可归属、一次清扫恰好回收它、随后清单为空。以上证据在授权环境的嵌套 Incus 上实际运行通过。
