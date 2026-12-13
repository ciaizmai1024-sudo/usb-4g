# Phase 4A — Ubuntu SIP 基线审计

## 审计范围与版本

- ImmortalWrt 工作树：`/home/wubin/github/usb-4g-immortalwrt`，`feature/immortalwrt-pure-go-gateway`，审计前 HEAD `92fd0b6`、工作区干净。
- Ubuntu 工作树：`/home/wubin/github/usb-4g`，`refactor/go-core`、HEAD `b5db923`，已有未提交修改和未跟踪文件，均未更改。2026-12-08 的硬件证据归属标签 `hw/ubuntu-dial-2026-12-08` → `2bf0e60`，不归属当前 dirty tree。12-12 的本地文档 47/48 是后续试验记录，不视作可复现的 Git 发布版本。
- 本轮只查看源码、手册和已有历史摘要，读取路由器 sysfs/进程/HTTP 状态；未执行 AT、未变更配置、未重新部署或操作生产数据库。没有重放旧通话或把含号码的原始日志纳入仓库。

## Ubuntu 的成功究竟证明什么

| 证据 | 可判定 | 不能判定 |
|---|---|---|
| [38：一次真实呼出](diago/38-ubuntu-real-call-2026-12-08.md) | 本机 Diago UAC 完成 Digest，单次蜂窝呼出被接听（约 7.07 s）；网关 RTP RX/TX 396/390 包，桥计数 387/390，结束后 CLCC 空闲 | 时限到期并伴随关闭套接字错误，并非干净 E2E；无远端可懂度报告，不能由计数推出双向可懂语音 |
| [46：媒体计数与远端释放](diago/46-outgoing-no-carrier-2026-12-09.md) | 一次双向非静音样本；另一次下行接近全静音；真实远端释放曾使 Broker 退出 | 远端释放修复有 PTY/Go 覆盖，无修复后硬件结论 |
| Ubuntu 本地未提交记录 47/48（12-12） | Tailnet SIP/SDP 绑定部署有记录；部分通话的下行队列计数改善；某些 IVR 场景仍见补帧、USB 丢块和本地应答超时 | 不能证明 IVR 音调正确、持续稳定、真实来电双向媒体或最新未提交修复已在现场验收 |
| [39：注册](diago/39-lan-sip-registrar-2026-12-08.md)、[43：来电](diago/43-sip-incoming-loopback-2026-12-08.md) | UDP Digest 注册/注销、合成来电触发 SIP INVITE 与相关清理，有 loopback 证据 | 不等价于真机蜂窝来电接听及语音验收 |

## 逐项对照

| 项目 | Ubuntu 实现 | ImmortalWrt 现况 / 移植建议 |
|---|---|---|
| 入口 / 依赖 | 标签版 `experiments/diago-gateway/cmd/gateway`、测试 UAC `cmd/sipdial`；Diago v0.42.2、sipgo v1.7.2。后续实现移到 `internal/gatewayapp` | `cmd/usb4gd` 统一入口，复用 Diago 与现有运行时；不复制旧 Python 服务或另开 AT 串口 |
| Digest / 注册 | `authenticator`、内存 registrar，nonce、重放限制、Contact/到期；早期测试覆盖单账号多 Contact | 已有账号 map、独立密码文件、CSeq/到期及 `TestMultiAccountAuthenticatedRegistrations`；已部署配置仅监听 loopback，不等同 Linphone 已接入 |
| SIP 事务 | INVITE 驱动协调器，Diago 处理对话、ACK/BYE；CANCEL、超时、挂断测试；受限注册 Contact 作为被叫 | 复用 `gatewayapp`、`call_coordinator.go`、`cell_broker.go`。来电目标仍为配置用户的合规 Contact，不能把多用户注册误作同时振铃/多路通话 |
| AT 控制 | 历史实测为 Python Broker 独占 tty，校验固件、CLCC、通话租约后处理；不确定拨号禁止重拨 | `internal/atbroker` 独占 generation 与传输，真实 USBFS/serial 的通话动作仍拒绝；Fake 支持调度及租约测试。移植不得仅打开一个开关：先证明音频归属、异常退出及清理 |
| RTP/RTCP | `diago_media.go` 协商 PCMU，`audio_bridge.go` 帧桥与重采样；普通测试路径可配置 Diago 抖动缓冲。Ubuntu dirty tree 另有真实路径队列/补静音和抖动策略调整 | 保留 PCMU/8000 Hz/单声道，典型 20 ms/160 样本；以 SDP 和实测为准。后续队列不能从 dirty tree 原样复制并宣称验证；先用合成帧比较延迟、上/下行丢帧与静音 |
| 音频端点 | `OpenVerifiedAudio` + `internal/smspubvoice`，按 AT tty 的同设备 sysfs 关系找到诊断 tty，执行固件限定私有媒体；不是 ALSA、PipeWire 或 PulseAudio 音频桥 | 当前 USBFS AT 在 Interface 2；旧诊断 tty 定位假设不适用。物理/私有候选见 [音频路径](phase4a-audio-path.md)；不接真实媒体 |
| DTMF | 已盘点的桥和配置只协商 PCMU，未找到经验证的蜂窝 DTMF 映射 | 需独立验证 SIP `telephone-event`/兼容方案、蜂窝端能力和接收端观察；不假设语音带内传送可靠 |
| 网络 | 资料记录测试机 SIP/UDP 5060，有 LAN 及专用 Tailnet 绑定试验；按信任网段过滤，尾网方案直接传送 SDP/RTP，不经 HTTP 反代，未证明跨 NAT | SIP 与 HTTPS 分离。现有代码未设固定 RTP/RTCP 范围，Diago 的 `media.RTPPortStart/End` 默认 0；下一阶段限定端口、源地址、SDP 和可信防火墙区域，禁止 WAN 监听。Digest 不加密 SIP/RTP |
| 部署 | Ubuntu Linux tty + systemd；历史测试曾人为协调 ModemManager 所有权 | 维持静态 `usb4gd`、现有 procd 与 ext4/UUID 保护；日志路由/轮转和重启后的长期稳定性需另验收，不部署语音版 |

## 回归、产物与真机只读观察

- 两个 Go 模块的 `go test ./...`、`go test -race ./...`、`go vet ./...` 通过（包含缓存结果）。覆盖已有 Digest/多账号、CANCEL/BYE、RTP PCMU 回环、来电/租约、短信调度与设备代次测试；不是本阶段新写的硬件测试。
- ARM64 基线：`/tmp/usb4g-phase4a.ebemdv/usb4gd-linux-arm64`，`CGO_ENABLED=0`，`file`/`readelf` 确认 AArch64 静态、无动态段。SHA-256 `6b8b496a5eed0726fba3b453c289c1dd5858ddec8dcf72078b9cad7b27b31d75`。与部署中的 UI 版同哈希，不是新语音版。
- 路由器 `6.18.60 aarch64`，现有网关 `dial_allowed=false`。约 15 秒空闲样本：CPU 时间 +270 ms（约单核 1.8%），RSS 18,584 → 18,732 KiB，FD 13、goroutines 20、线程 10。采样时 uptime 131–146 秒，仅空闲短样本，不代表通话或长期负载。

**阶段结论：** 可复用 SIP/Broker 框架；Ubuntu 不具备可无条件移植的完整双向语音验收。Phase 4B 在确认目标音频承载与固件安全边界后开始，先写模拟适配及测试，不打开真实动作。
