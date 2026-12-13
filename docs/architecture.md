# 架构审计与整合决策

## Phase 3B：只读能力探测（进行中）

统一 Hub 固定查询列表经过 generation 的普通优先级 scheduler 与 transaction gate；明确启用 `capability_probe` 后每代一次，不向 Web 暴露任意 AT。快照仅属于当前已就绪代次，断开即失效。Web 读取缓存并通过既有 SSE 提示刷新，任何页面访问不触发 AT；CPIN、CSQ、CEREG 和 CPMS 默认每 60 秒低频补查。结果与未完成项见 [Phase 3B](phase3b-modem-capabilities.md)。硬件短信读写、删除和通话动作仍然关闭。

## Phase 1C：实际接线

`experiments/diago-gateway/cmd/usb4gd` 是新的统一入口，旧 SIP 实验命令及独立 USB Probe 保留。`gatewayapp` 复用 Diago、Digest、Registrar、呼叫协调和 PCMU；以进程内 BrokerClient 适配到 `internal/atbroker.Hub`，保留原 Unix socket 适配。`Hub` 接收 `atcore.Transport`，使用既有 `atcore.Engine` 和通话 Controller。`internal/sms.ATModem` 复用 PDU 与交互发送，通过同一 Controller gate 执行整笔短信事务；不会自行打开设备。

| 入口模式 | AT owner 与能力 |
| --- | --- |
| `mock` | 内存 Fake Modem；本地 SIP/RTP、模拟 SMS 发送与通知处理共用同一个 Broker。 |
| `serial` | 显式 Linux tty 路径，现有 `serialport`；仅状态观察和 `AT`/`CLCC` 核对。 |
| `usbfs` | 现有 USBFS Manager/Transport，Interface 2；仅状态观察和 `AT`/`CLCC` 核对。 |

Phase 1C 未启用真实拨号、读写短信或诊断音频。`auto` 未引入，任何串口打开失败都不会改走 USBFS。行为边界见 [AT Broker](at-broker.md)，测试层级见 [集成验收](integration-test.md)。下文记录 **Phase 0 基线**，其中未接线的历史结论应结合本节阅读。

## 基线与出处

- 整合 worktree：`/home/wubin/github/usb-4g-immortalwrt`，分支 `feature/immortalwrt-pure-go-gateway`，从 `0bc4c02` 建立。它直接包含 `6975b07`、本地 Go core `b5db923`、Diago `2bf0e60` 及历史 `65aa56a`，无需 cherry-pick。`main`/`origin/main` 均为 `f064c8f`；`origin/feature/diago-gateway` 为 `b18b4df`。`git ls-remote origin` 与已存远端头一致。`origin/refactor/go-core` 的 `34a0b20` 与本地 `b5db923` 是等价补丁，其另外包含 SIP WAV 探针 `61a09e30`、发布/updater `d9a65ee` 和两个合并；本轮未引入这些变更。
- 原 `usb-4g` 工作区在 `refactor/go-core`，31 个跟踪文件存在未暂存更改，另有未跟踪内容（含 Tailscale/音频证据、音频测试、部署和 eSIM 代码、`ML307A.rar`）；`usb-4g-usbfs` 工作区干净。原工作区最新改动是待评审输入，不属于本分支的测试基线，未复制、暂存或提交。`docs/diago/47-*`、`48-*` 的未提交记录不能替代这条分支的 Tailscale 去回程验收。
- 本机未找到 SMSATBOX C# 工作副本或实际部署 DB。`deploy/README.md` 和 `THIRD-PARTY.md` 指向 `beibing173/smsatbox`。已从 GitHub 获取 [v4.1.0](https://github.com/beibing173/smsatbox/tree/708d9846e430155c75a53959dff12ecef2095335) 源码并核对 `708d9846e430155c75a53959dff12ecef2095335`；`git apply --check deploy/smsatbox-multipart.patch` 成功（从上游目录用绝对补丁路径执行）。没有证据表明另有一份不同的 TBox fork；若实机运行的是其他 fork，需要提供其 commit。没有将上游树、配置、DB 或日志导入本仓库。

## 复用边界

| 现有入口 | 决策 |
| --- | --- |
| `experiments/diago-gateway/internal/sms` | 首选短信实现：保留 GSM7/UCS2/8-bit、PDU、UDH、状态报告解码与 `ATModem`；在它外面补接收、持久化、队列，不按 C# 重写。 |
| `experiments/diago-gateway/internal/gatewayapp`、`internal/sip/registrar`、`broker_client.go`、`cell_broker.go` | 首选 SIP 实现：保留 Diago v0.42.2、Digest、REGISTER/OPTIONS、联系人绑定、拨号/来电/挂断协调、PCMU RTP。现有入口用 Unix socket Broker；先保持协议和会话行为，不改写 Registrar。PCMA 不是当前网关协商能力。 |
| `internal/serialport`、`internal/atcore`、`internal/atbroker`（在 Diago 模块内） | 保留 tty 实现和 Go AT 引擎；在 Controller 的代次/租约/CLCC/看门狗之上补接线、仲裁与恢复，不另建一个业务 AT owner。 |
| `internal/usbfsprobe`、`cmd/usb-probe`、`internal/modemdevice` | 复用描述符、ioctl 和发现代码；保留独立 Probe；复用扫描/监听经验而非同时运行两个互相竞争的 watcher。 |
| `usb4g/` Python CLI，`deploy/smsatbox-*`，`experiments/diago-gateway/atbroker.py` | 现存短信/拨号参考和回归，不删除，不作为最终运行依赖。`experiments/sip-gateway` 的 sipgo echo 和 AT scheduler 模型不是生产 AT Broker。`tools/esim`、`internal/mobiledata` 不是本轮任务，独立打开 tty 的旧 CLI 不可和网关同时运行。 |

不把整个实验模块迁到根目录。优先在 `experiments/diago-gateway` 内按现有包边界实现，根 `go.mod` 与最终命令路径在发布阶段按实际收益决定。目标拓扑：

```text
USBFS interface 2 / Linux tty（每次仅一种）
  → 有生命周期的 Transport → 单代次 AT Engine
  → Broker / 有界调度 / 按类型路由的 URC
      ├─ Go SMS PDU + 收发服务 → SQLite
      ├─ Go Call Controller / 代次绑定的租约 ← 现有 Diago SIP
      └─ 模组状态 → 认证后的 HTTP / SSE
Diago RTP ↔ 独立可禁用 ModemAudio（按固件及已验证后端启用）
```

现有 `cmd/gateway` 对应 SIP 实验入口；现有 `cmd/usb4g` 的 Go SMS、移动数据命令各自打开 tty，不能原样嵌进常驻服务。内部调用可通过小接口接入 Go Controller；旧 Unix socket 协议保留给回归/分进程场景（按 UID/进程和权限隔离），最终同一进程注入 Broker，不强制再开第二个 daemon。SIP 不直接打开 AT，不把诊断设备作为 AT 备用通道。

## USBFS 两个提交的实际内容

`6975b07` 新增 Linux Probe。读取 sysfs `idVendor/idProduct/busnum/devnum/descriptors`，按拓扑选择并用当前枚举号构造节点；多台时拒绝猜测。校验指定 AT 接口 alt 0 的已知 bulk 端点，打开 usbfs 节点后非阻塞 `flock`、重读设备 VID/PID，claim 后用 bulk OUT 发一次 `AT\r`，累积跨包 IN 查完整 final，随后 release/close。CLI 默认只发现，必须显式选 AT 接口；2 和 3 都可显式选择，生产仅 2。未调用 CONTROL、RESET、解绑、断开 Claim、切配置或 RNDIS 访问。

`0bc4c02` 要求 Probe context 有 deadline，新增 `ErrPermission` 对 `EACCES/EPERM` 的归类；没有增加重连循环。测试覆盖 fixture 发现/端点、fake ioctl IN 超时后读到一整个 `OK`、关闭/release、部分错误与取消；尚无跨多个成功 IN 的分片测试。fake Handle 不是经 `OpenAT` 注入，不能说实际 CLAIM 流程已被完整模拟。设备号变化的模拟来自 `internal/modemdevice/watch_test.go`（added/changed/removed），不等于 USBFS 会话已经自动重连。

**进入常驻前必须修正**：当前 `Handle.transfer` 在 mutex 内反复重试 IN timeout；长期 reader 会饿死写和 `Close`。生产每次 syscall 只占一个有限时片，生命周期取消先于等待并发退出和 fd 释放；不要靠给每个 ioctl 起 goroutine。描述符当前拍平不同配置且未核对接口所在的 active 配置，节点只复核同 VID/PID；要明确配置/alt 边界，防止扫描至 open 的重新枚举竞争；有歧义则拒绝 claim。`flock` 冲突 errno（如 `EWOULDBLOCK`）需和 kernel claim 的 `EBUSY` 归到忙但不能绕过。保留明确超时、断开、忙、权限、协议错误，不在生产盲试接口 3。

## AT Broker 评审

优点：`atcore.Engine` 有唯一读循环、单命令 gate、分片行解码、响应/URC 限额、prompt + Ctrl+Z、连接尾部 OK 窗口与 `ErrUncertain` 失同步锁死；`atbroker.Controller` 另有请求 gate、代次绑定租约、CLCC 再确认、应答提交与看门狗。保留这些失效保护与 PTY/并发回归。`atbroker.Serve` 的 IPC 策略不能替代进程内业务仲裁。

必须补的缺口：

1. 命令 gate 不是有界待处理队列，外部等待者数无上限；`atcore.Execute` 不要求 deadline。生产入口要在副作用发生前限流、拒绝过载并记录取消阶段。`SMS.ATModem` 的 `CMGF 查询→切换→CMGS/CMGL→恢复` 只逐条串行，不是业务级原子操作；需要有界独占序列或统一 PDU 模式约定，不能只在 SMS 层加锁。
2. 当前前缀匹配不精确：`+CMTI` 会命中 `expectsURCData` 中的 `+CMT`；空闲分支不追踪多行 URC，`+CLIP` 不在活动请求的 URC 前缀表里。Controller 的后台 `readURCs` 和 `drainURCs` 还从同一队列消费，异步处理可能乱序。只保留一个 URC 消费/路由点，按精确 token 和续行状态分帧；测试 `CMTI` 与 `CMGR/CMGL` PDU、`CDS`/`CMT` 与 `CLCC`、`RING/CLIP/NO CARRIER` 穿插，并处理 prompt 与 final 竞态。
3. `ErrUncertain` 目前混合了通信失步和命令结果，协议错误后可能继续读到 Close，Controller 没有创建新 Engine 的监督器。会话管理器必须退出旧读写并释放句柄，再创建新代次；区分未发送与可能已发，保留 `ATD`、`CMGS` 等的未知结果。重连只做安全同步/状态核对（CLCC、注册/短信存储状态按授权），不重放副作用；AT 探测 OK 不代表既有通话已经清除。
4. 只记录命令类别、代次、耗时、结果，不输出 AT 原文、PDU、手机号、SIM 标识或 SDP/认证秘密。旧 Python/C# 调试日志不能沿用到生产。

## 路由器与媒体边界

ImmortalWrt 默认仅 USBFS AT Interface 2（`0x81/0x0a`）。接口 0/1 是 RNDIS；接口 3 不自动启用；接口 4 仅确认 Mobile Diag，不等于 USB Audio Class/PCM。现有实验有独立固件受限诊断音频路径，部分模式需明确允许运行时 RAM 写入；默认禁用，未经证实不移植到路由器。历史 [Ubuntu 记录](diago/38-ubuntu-real-call-2026-12-08.md) 是 tty 条件下的一次真实被接听蜂窝呼出与双向 RTP/桥计数，不等于当前分支上的 USBFS、来电、听感或 Tailscale 双向蜂窝媒体验收。Phase 5 另核 SDK/OpenCPU 音频 API、USB 数字音频、PCM/I2S 和私有协议证据，不探测未知指令。

部署必须默认离线可启动；私有监听/认证后再开放手机端。使用 procd 单实例，USB 热插拔只唤醒发现或由服务轮询，不启第二进程。持久 DB 用经重启/挂载验证的存储；不假定 `/var/lib` 或 `/mnt/mmcblk0p19` 持久。不得为不匹配的 kmod ABI 更换固件或解绑网络接口。
