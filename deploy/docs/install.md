# 首次安装

本文的命令在要承载 Agent VM 的 Linux amd64 或 arm64 控制环境现场执行。实际安装需要 root；预检不会修改系统文件、生成安装记录或启动服务。先完成全部输入，再运行预检，最后显式使用 `--apply` 安装。正在使用的生产环境不得用作本流程的隔离验收环境。

## 准备环境与制品

控制环境必须已经运行 systemd 和 Incus，提供发行版安装的 `/usr/bin/incus`，并具备专属项目、profile、网络、network ACL、存储池及已验证的容器镜像。安装器只读取和校验这些条件，不安装 Incus，不改动虚拟化平台、CT 权限、挂载或配额。域名、OIDC 应用及回调地址须事先注册，提供对应 TLS 证书。缺失条件会汇总为预检阻塞项。

嵌套控制环境还须按[权限准备手册](nested-incus.md)验证 UID/GID 范围、subordinate ID 授权、helper 权限和目标 guest 模式。安装器的 Incus 检查只确认项目、profile、网络、存储池和镜像可查询，不启动测试 guest，也不校验嵌套映射覆盖关系。项目/profile 初始化器的 `aligned` 同样不包含权限验收。声明支持非特权 guest 时，应保存显式 `security.privileged=false` 的启动和 Docker 实证，不能用特权 profile 的成功替代。权限准备缺失时，先完成获授权的环境维护，不能把安装预检无阻塞解释为所有运行前提均已满足。

准备相同 `source_revision` 的 Linux 产品 tar 包和部署资料目录。产品包必须同时包含槽位控制服务 `bin/agent-vm-server`、槽位外控制器与 CLI `bin/agent-vm-deploy`（`serve` 启动部署服务）、format-2 客户端支持文件、`release-manifest.json` 和 systemd 资源；资料目录包含 `materials-manifest.json`。安装完成后，`/opt/agent-vm-native/bin/agent-vm-server` 是本机固定 request adapter 的必需文件，不能只安装部署二进制或只把控制服务放在 `/var/lib/agent-vm-native/slots/*/bin/`。执行发布方提供的摘要校验后，将制品放入 root 拥有且其他用户不可写的目录。不要通过运行未验证的二进制来代替摘要校验。匹配资料的生成方法见 [资料入口](../README.md)。

```sh
sudo install -d -m 0700 /etc/agent-vm-install-inputs
sudo install -d -m 0700 /var/tmp/agent-vm-install
```

以下命令假定已验证的产品包位于 `/var/tmp/agent-vm-install/product.tar`，同修订部署资料位于 `/var/tmp/agent-vm-install/materials/`，用于发起安装的已验证 CLI 位于 `/var/tmp/agent-vm-install/agent-vm-deploy`。这些位置属于本次输入，不改变服务器固定安装布局。

将与产品包同版本、已完成摘要校验的部署资料附件放到 `/var/tmp/agent-vm-install/deployment-materials.tar`。在上述受保护目录中执行下面的命令，从产品包只读取 CLI 这一项，并把资料附件展开到全新目录；不要使用正在存放其他文件的目录，也不要跳过前面的制品来源与摘要校验。

```sh
sudo sh -eu -c 'tar -xOf /var/tmp/agent-vm-install/product.tar bin/agent-vm-deploy > /var/tmp/agent-vm-install/agent-vm-deploy'
sudo chmod 0700 /var/tmp/agent-vm-install/agent-vm-deploy
sudo mkdir -m 0700 /var/tmp/agent-vm-install/materials
sudo tar --extract --file /var/tmp/agent-vm-install/deployment-materials.tar \
  --directory /var/tmp/agent-vm-install/materials \
  --no-same-owner --same-permissions --keep-old-files
```

## 准备受保护输入

将 [`install.json.example`](../assets/install.json.example) 复制到 `/etc/agent-vm-install-inputs/install.json`。它引用的每个文件必须由执行安装的用户拥有、不是符号链接，权限使用 `0600`；文件路径不能包含符号链接父目录。不要把真实输入提交到仓库。

| 输入 | 内容与来源 |
| --- | --- |
| `blue.json`、`green.json` | 以 [`config.json.example`](../assets/config.json.example) 为字段示例，填入同一套已验证 Incus 条件，分别设置 `slot=blue`、`slot=green`，`socket` 分别为 `/run/agent-vm-native/blue/app.sock` 和 `/run/agent-vm-native/green/app.sock`；两个槽位共享同一 `state_db`，使用带 HTTP Basic authentication 的 `https://<username>:<URL编码password>@127.0.0.1:4001`，不得使用示例中的旧 SQLite 路径。 |
| Web/OIDC | 在两个槽位配置的 `management` 中启用 Web，使用 [`web.json.example`](../assets/web.json.example) 的 `management` 子树，填写实际 issuer、client ID、secret、external origin、redirect URI 和管理员主体；具体字段以 [Web 合同](../../docs/specs/agent-vm/contracts/management-api.md) 为准。 |
| `deployd.json` | 以 [`deployd.json.example`](../assets/deployd.json.example) 为基础，保留固定状态、socket、slot 和 active 路径；本机观测使用 loopback 监听，跨主机接入另见[观测说明](observability.md)。 |
| `incus-client.crt`、`incus-client.key`、`incus-server.crt` | Incus TLS 专用客户端证书、匹配的私钥，以及用于固定服务端身份的证书。Incus HTTPS 必须监听 `127.0.0.1:8443`。本机信任记录必须将该客户端证书限制到配置中的唯一非默认项目；安装预检验证目标项目及其实例可读，并要求读取 `/1.0/projects/default` 返回 403。默认项目的实例列表可能返回 200 和过滤后的空集合，不能用列表响应判定项目权限。 |
| `Caddyfile`、`caddy.env` | 复制 [`Caddyfile.example`](../assets/blue-green/Caddyfile.example) 和 [`caddy.env.example`](../assets/blue-green/caddy.env.example)，填写已注册域名。Caddy 只代理 active 槽位，不代理指标。 |
| `rqlite-auth.json` | 根据 [`rqlite-auth.json.example`](../assets/blue-green/rqlite-auth.json.example) 设置独立的 control 和 backup 凭据；control 凭据必须与两个槽位的 `state_db` 一致。安装器只向备份客户端导出 backup 密码，拒绝给该账号授予普通业务写权限。 |
| `rqlite.crt`、`rqlite.key` | 匹配的服务端证书与私钥；证书必须包含 IP SAN `127.0.0.1`。槽位和初始化命令通过固定 `SSL_CERT_FILE` 信任该证书。 |
| `caddy.crt`、`caddy.key` | 覆盖已注册域名的匹配证书与私钥。 |

```sh
sudo chmod 0600 /etc/agent-vm-install-inputs/install.json /etc/agent-vm-install-inputs/blue.json /etc/agent-vm-install-inputs/green.json /etc/agent-vm-install-inputs/deployd.json /etc/agent-vm-install-inputs/Caddyfile /etc/agent-vm-install-inputs/caddy.env /etc/agent-vm-install-inputs/rqlite-auth.json /etc/agent-vm-install-inputs/rqlite.crt /etc/agent-vm-install-inputs/rqlite.key /etc/agent-vm-install-inputs/caddy.crt /etc/agent-vm-install-inputs/caddy.key /etc/agent-vm-install-inputs/incus-client.crt /etc/agent-vm-install-inputs/incus-client.key /etc/agent-vm-install-inputs/incus-server.crt
```

## 预检与安装

先运行不带 `--apply` 的命令，检查 JSON 中的 `mode`、`source_revision`、`bundle_sha256` 和 `blockers`。`blockers` 非空或命令退出非零时，按报告补齐条件，不要继续安装。产品包直接通过读取 tar 验证，不在预检中解包落盘。

```sh
sudo /var/tmp/agent-vm-install/agent-vm-deploy install \
  --config /etc/agent-vm-install-inputs/install.json \
  --bundle /var/tmp/agent-vm-install/product.tar \
  --materials /var/tmp/agent-vm-install/materials
```

确认 `mode=fresh`、修订与预期一致且无阻塞后，使用相同输入安装：

```sh
sudo /var/tmp/agent-vm-install/agent-vm-deploy install \
  --config /etc/agent-vm-install-inputs/install.json \
  --bundle /var/tmp/agent-vm-install/product.tar \
  --materials /var/tmp/agent-vm-install/materials \
  --apply
```

安装器先把产品包、部署资料及受保护配置复制到仅本次安装进程可读写的临时目录，再验证实际使用的副本；安装记录绑定的配置摘要与后续安装使用同一份字节，原始输入后续变化不会改变本次执行。迁移配置必须保留示例中的固定本机路径与 `https://127.0.0.1:4001` 地址。安装器验证固定版本 Caddy 和 rqlite 的下载摘要，安装专用用户、目录、配置、二进制与 systemd 资源，再启动 rqlite 和 Deployd。Deployd 的首次安装事务委托控制服务直接初始化空 rqlite，验证 blue 后授予唯一 controller lease、启用 traffic 并原子创建 active；Caddy 最后启动。Deployd 的部署 SQLite 位于独立部署目录，不能将它误认为业务 SQLite。

全新安装为主服务和部署服务分别启用 `agent-vm-server` 和 `agent-vm-deploy` 专用账户。部署服务的事务数据库在 `/var/lib/agent-vm-native/deployment/runtime/`，安装账本仍由 root 持有。辅助入口只执行[部署合同](../../docs/specs/agent-vm/contracts/deployment-controller.md#本机-api-与授权)列出的固定操作；请勿开放 Incus 管理 socket、添加宽泛 sudo 规则或放宽 root 执行路径的写权限。

全新安装在请求部署事务前最多等待 30 秒，通过受保护 HTTPS 接口确认 rqlite 状态与 strong read 均正常。若这一步超时，检查 `agent-vm-rqlite.service` 后用相同输入重新运行 `install --apply` 即可，无需执行事务恢复。冷启动时，槽位也会验证 rqlite 状态与 strong read，再启动控制进程；进程健康接口建立后 Deployd 才开始组合观测。

安装命令的总时限为三十分钟，每个固定组件的下载时限为十分钟，TLS 握手和响应头分别最多等待三十秒，下载内容仍必须通过清单摘要验证。下载超时发生在服务启动前，可使用相同输入重试，保留原安装事务身份；超时不会放宽证书、摘要或路径校验。网络错误报告保留原因，不包含重定向地址中的临时签名。

## 核验与重试

SSH 管理连接使用固定请求适配器和 `/run/agent-vm-native/control.sock`。`agent-vm-request.socket` 由 root 持有、模式为 `0600`，按请求启动同一部署二进制中的转发入口；入口核对 root 对端，并以活跃槽 socket 的实际 UID 连接业务服务。它不执行生命周期操作、不持有部署角色、不访问数据库，也不自动重放请求。主服务与部署控制服务仍使用各自的专用账户，root 转发进程只在该请求期间存在。不要把 SSH 入口配置为槽位的 `app.sock`；Caddy 和部署控制服务继续使用各自原有入口。

```sh
sudo /opt/agent-vm-native/bin/agent-vm-deploy status --json
sudo systemctl is-active agent-vm-rqlite.service agent-vm-deployd.service agent-vm-native@blue.service agent-vm-caddy.service
curl --fail http://127.0.0.1:9911/metrics
test -x /opt/agent-vm-native/bin/agent-vm-server
test -f /opt/agent-vm-native/release-manifest.json
```

成功结果必须同时包含新鲜一致观测、`active_slot=blue`、blue 就绪且拥有 controller 与 traffic、green 不拥有角色、没有恢复中的事务，以及固定 request adapter 与 release manifest 均存在。若安装输入为包含 Bun 客户端的 bootstrap 包，还须确认 `/opt/agent-vm-native/client-release.json` 存在。再按[验收说明](acceptance.md)验证 VM 的创建、执行、续租、释放和销毁。服务进程启动不等于 VM 功能通过。

安装记录为 `/var/lib/agent-vm-native/deployment/install.json`，仅保存阶段、修订、摘要和原事务 ID。文件安装失败后可使用完全相同的输入重试；不匹配的已有文件不会被覆盖。已发送首次启动请求而结果不确定时，安装器不会重放，请先查询原事务：

```sh
sudo /opt/agent-vm-native/bin/agent-vm-deploy transaction --transaction '<原事务ID>' --json
```

active 尚不存在时，可以显式请求 `recover --transaction '<原事务ID>' --action resume-bootstrap`，它会先停止两个固定槽位 unit，清除中断启动留下的 systemd failed 状态，并重新核验槽位确已停止，再验证无业务任务的初始 rqlite，保留原事务身份；不要求尚未启动的槽位提供角色 socket。active 已存在时，此动作会被拒绝，按[蓝绿手册](blue-green.md)的 `finalize` 合同恢复。原事务完成后，再次运行相同安装命令以完成尚未启动的 Caddy。不要删除安装记录、Deployd 数据库或业务状态来绕过恢复。

已有蓝绿安装只核验并指向升级入口，不覆盖配置、不排空实例；升级命令见[蓝绿手册](blue-green.md)。存在旧业务 SQLite 时必须走既有发布封装与 `migrate` 事务，不能当作空环境初始化；Go 安装器识别 `mode=legacy` 后，通过本机发布适配器委托既有发布封装和 Deployd 迁移事务，保留已有配置、原事务和不确定结果证据；必须已经存在受保护的 `/etc/agent-vm-native/release-wrapper.json`。迁移结果不确定时不会自动重放，先查询该原始发布事务和 Deployd 的迁移事务。
