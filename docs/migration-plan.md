# 最小迁移计划与 Phase 0 验收记录

优先保留**已写好的 Go 短信和 SIP 注册/通讯**；两者的最短验证路径是分别以 fake transport 和现有 SIP 回归测试覆盖，再接入同一个 Broker。C# 只补行为/数据兼容，生产不引入 .NET。USBFS 单独验证，不为接入 USBFS 替换 Ubuntu 已实测的 tty 路径。

## Phase 1C 进展与下一步

统一 `usb4gd` 已实现离线端到端回归：USBFS/tty 适配到相同 Broker，内存 SMS 与 Diago 复用同一事务调度。历史 Phase 1 的物理拔插仅是独立 Probe 验收。新程序硬件模式仍是 monitor-only；真机阶段按 [integration-test.md](integration-test.md) 独立授权验证，不以本地 SIP/RTP 结果代替。SQLite、完整短信收件箱、真实媒体和安全的 auto 选择仍属于后续工作。

## 单阶段提交与准入条件

1. **Phase 1：USBFS Transport。** 在现有 Probe 包基础上拆出一个最小的 stream handle，原命令保持同一 CLI 行为；复用端点和发现数据，注入 open/ioctl/clock 测试 Claim、失败清理、Release、IN/OUT 短读写、取消、阻塞 reader 并发写/关、移除和重新枚举。只允许生产接口 2，保守处理配置/节点身份；不自动复位、解绑或尝试接口 3。每次只运行一个 owner；旧 tty 不回退式抢占同一模组。交付 `docs/usbfs-integration.md`，真机验收另见下文。
2. **Phase 2：共用 Go Broker。** 沿用 `atcore.Transport` 和 Go Controller，按架构审计先补有界调度、复合事务、单点 URC 分发、状态快照与代次 supervision，然后接 tty/USBFS 后端。最早的应用级回归把**现有** SMS `ATModem` 和 Diago 呼叫控制接到同一个 fake Broker；保持原 SIP 命令与 Unix socket 协议回归，进程内适配逐步替代生产 Python Broker。测试超时/取消、终结歧义、队列满、异步 URC、旧代次退出、未知 `ATD`/`CMGS` 结果和不重放。交付 `docs/at-broker.md`。
3. **Phase 3：在 Go 短信上加服务层。** 不重写 PDU/UDH。新增 SQLite 收/发件箱、分段持久化、去重、联系人、发送队列及状态报告关联。先持久提交完整原始/已解析分段，再允许单条、可核对的存储清理，默认关闭删除；索引回收后不得按旧索引盲删。在 modem/network 回执阶段区分 `queued/sending/submitted/delivered/failed/unknown`，逐段持久化；重启时中断发送不得复投，只有可证实未提交时按限频/额度策略重试。关联报告需校验发送范围、收件人、时间窗和 TP-MR（可能回绕），多段须全确认才 delivered。数据库先做 SQLite 一致性快照（不裸拷活跃 WAL DB），原文件只读保留；用 v0–v3 合成 fixture 核对行数、ID、内容校验、未读、联系人、旧发送方向/状态，使用版本化事务和完整性检查；失败停新服务并恢复旧 DB/旧服务，生产副本未授权时不切。交付 `docs/sms-migration.md`。
4. **Phase 4：复用 Diago SIP。** 在 Phase 2 保住现有登录/注册和通讯后，在独立提交验证注册/注销、认证、来呼/去呼、挂断、私网策略、媒体和状态。审核原 worktree Tailscale/音频补丁，请原作者先整理为干净提交，禁止为匆忙集成整批复制。PCMU 先回归，PCMA 后加真实协商测试。用本机 echo/假模组覆盖，再走授权的真实双向测试；维护台 SIP 账户不等于模组配号。交付 `docs/sip-integration.md`。
5. **Phase 5：媒体后端研究。** 从厂商 SDK/OpenCPU 和板级文档核对接口与固件；支持何种 USB/PCM/I2S 未证实前保持关闭。不将 Interface 4 上已存在的实验视作通用音频。SIP 控制、RTP PCMU 与实际蜂窝 VoLTE 听感分别验收。
6. **Phase 6：Go 内嵌手机 UI/PWA。** 先认证后 API/SSE，默认本地监听，经审核后开指定 tailnet 地址/ACL；确认 Web 登录限速、会话与 CSRF 保护、鉴权覆盖、日志脱敏和浏览器缓存策略。PWA 不缓存短信、验证码、token 或通话历史。
7. **Phase 7：正式部署。** 单 Linux ARM64 静态二进制，procd 开机启动、崩溃恢复和 SIGTERM，唯一实例等待设备、日志轮转、DB 持久挂载确认与备份。APK 目标不装 USB Serial kmod、libusb 或 C 动态运行时，不刷新 firmware。保留已验证二进制/配置/数据库的一致版本以便回滚；远端 updater 待单独评审，不是运行前提。验收启动、重启、拔插、持久化、日志与资源，再分别授权验证 SMS/SIP。

## Phase 1 真机验收门槛（尚未执行）

在 RE-CS-02 的授权维护窗口，先确认 SSH 管理走独立网络、无现存 AT owner 冲突、只使用指定 VID/PID/拓扑，不迁移或停掉生产服务来强行 claim。记录版本/SHA、系统/内核、时间、拓扑/当前 USB 节点、接口/端点、RNDIS 是否受影响：

- A–F：正常插入 → sysfs 发现 → 仅 Claim 2 → 仅发送一次 `AT\r` → 观察完整 `OK` → Release，确认无遗留占用。
- G–L：启动单一待测会话监督器，在等待读取中物理拔出，记录断开事件、旧代次关闭；重新插入，记录重新发现/新节点/新代次，重新 Claim 2，只发 `AT` 并再次收到 `OK`，正常退出并确认 Release。第二阶段中不另起 Probe 争抢。模拟测试与真实原始记录分开存放，不记录 SIM 标识、语音、号码、短信或密钥。

没有目标机维护窗口和拔插操作者时，只交付源码/模拟结果，把真机项留为未验收。不会自行发送短信、读取 SIM 内容、拨号、修改模组配置、发送诊断命令或操作固件。

## Phase 0 实际验证（基线 `0bc4c02`，仅新增文档）

- Linux x86_64，`/home/wubin/sdk/go/bin/go` 为 `go1.27.4`。仓库无根 `go.mod`，在 `experiments/diago-gateway` 与 `experiments/sip-gateway` 分别执行 `GOWORK=off go test ./...`、`go test -race ./...`、`go vet ./...`，均通过；另以 `-count=1` 重跑普通及 race 测试，两模块均通过。USBFS 测试是 fake ioctl/sysfs fixture，不是设备连通。
- 现有 Python 离线回归：根 `unittest` 63 项，Diago Python Broker/preflight/兼容 229 项、sip-gateway scheduler 8 项，均通过。未执行硬件窗口脚本。SMSATBOX 上游仅源码审计与补丁 `apply --check`，未运行 .NET 测试。
- `GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -buildvcs=false -ldflags='-s -w'` 从 Diago 模块分别构建以下命令；`file` 确认均是 Linux/ARM aarch64 静态 ELF，样品位于临时目录 `/tmp/usb4g-phase0.2ruqSc/bin/`，不是发布版。

| 现有命令 | SHA-256 |
| --- | --- |
| `cmd/usb-probe` | `fc29223ae44e1df477c3e4a5ed3ba131806dd8259e23f900635ee4a3ba724bd8` |
| `cmd/gateway` | `c64cc3a21aab2c46daef2693b976cfb6a758f63fdac6952958cabcd178d3134f` |
| `cmd/usb4g` | `dc83863c02ec94e387445e4d7d3ddc52b4ec565c5ad4c2eee89b82ac102da82a` |

既有 `/tmp/usb4g-usb-probe-arm64` 未覆盖，`file` 确认为静态 ARM64；SHA-256 与给定值 `9f46684230b5ae6339aa1401167a25e3cec8099e526ca2b8ce67fedcfd81806c` 一致，仅校验既有产物，不作可复现构建声明。

**本轮真机结果：未执行。** 新 Gateway 单二进制尚未整合；不因上述三个现有命令的交叉编译而标记为生产可部署。Phase 0 有三个文档新增、无源码修改/删除。下一阶段先提交可单独回归的 USBFS Transport 修正及模拟测试；真实拔插后才算 Phase 1 硬件通过。
