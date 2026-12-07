# 源码与依赖审计（阶段一，部分；2026-12-07）

## 范围与结论

审阅 `experiments/sip-gateway`、脱敏快照中的短信代码和 `deploy` 桥、实验室 `scripts/smspub_*` 及 pin `f917fa2e6b13a95a8a41e29eaa3cdf5894c78863` 的 `internal/voice/{device_linux,pcm,uplink}.go`。这是架构/关键路径审计，不是逐行安全审计；未检查全部第三方依赖或做模糊测试。

1. **现有 SIP 是回声，不是网关。** `main.go` 只接受 echo/600，禁止真实号码。注册是自建内存态账户，服务端认证及基于来源的约束；`media.go` 仅 PCMU、无 SRTP/RTCP 完整治理。收到的 `REGISTER` 只保留 IP/到期时间而非适合呼出至 SIP 端点的完整 Contact/flow；NAT/public/鉴权均不可直接继承。
2. **AT Scheduler 是纯模型而非 Broker。** `at_scheduler.py` 未接生产桥，只有 allowlist 和 actions，没有 IPC 身份认证、进程死亡/重连处理、保证全 URC 保序的桥集成。`+CMGS` 后无最终 OK 时保持 `pty_unattributed_final`，可能永远阻塞，这是安全缺口而非靠延时解决。PTY 的 CMGD 判断仅检查命令前缀，不能证明对任意 AT 组合/转义/未知输入都可靠，应按真实 SMSATBOX 输出设计且 fail-closed 并经端到端测试。
3. **当前生产桥**独占 serial/PTY，将入呼 `+CLCC` 变换成 `+CLIP`，阻断前缀 `AT+CMGD`；SIM 原件保留，不保证任意 AT 语法不可绕过。最近实机振铃后 USB 断开，主叫事件观察到但未接数据库无对应记录。桥串口重启期间可能丢 URC；曾观察 EAGAIN，不能与物理断连混同。`save_unknown_missed_call` 直接写库需针对上游版本/schema、重复/竞态、崩溃审计。
4. **蜂窝状态机/音频仅抽象。** `call_session.go` 仅模拟 outgoing 和一次性授权，`inbound_*` 仅 fake，`duplex.go` 假设备；未与 SIP 或硬件连接。最大时长计时器只从 active 起计算，setup 依赖调用者上下文；定时自动关闭的错误未主动上报。入呼 token 的原子性当前只是接口契约。应修复而非直接上硬件。
5. **音频证据仅单向**：一次电话端听到已注入测试音，另一次录到语音并人工确认；不是同一次实时双工。`voice.OpenDuplex` 使用 `VerifyUplink` 检查固件、13 地址和音频状态；独占诊断口，管理握手为写入，有限写运行时 RAM，不是只读；`Close()` 尝试恢复，USB 丢失时无法保证。不得调用完整 smspub 服务（含短信删除等其他行为）。移植需处理 AGPL-3.0 及其他依赖，不应复制代码后改为不兼容许可证。
6. **真实 PCM 格式**：实验上行 4 kHz、单声道 signed 16-bit little-endian、20 ms=80 样本=160 字节；接收 record payload 为 3200 字节，其中前两段各 640 字节分别代表 320 个 16 kHz s16le 样本，提取器可生成 20 ms 立体声 interleaved 1280 字节。其他 payload 内容未作为音频解释。左右方向未知且有 timestamp gaps、parser skipped/sequence jumps；不能默认固定通道代表远端。
7. **危险现状**：本地机器有周期性欠压及 USB 连续掉线；挂断、音频 RAM 恢复和来电事件均可能不确定。不能因 systemd active 就判稳定。

## Diago 版本与真实 API

- GitHub API `releases/latest` 与 tag `v0.42.2` 查询：2026-11-18 发布，非 draft、非 prerelease；tag commit `b9152bb47907a08c0150c6308ffe475ff24d07e8`。查询时间 2026-12-07，之后需重新验证。`github.com/emiago/diago v0.42.2` module sum `h1:sQX8PfL+oSEUt7gyjcS9yJxnxQVPTW3mTwQRKcksG48=`；`go.mod`/`go.sum` 锁定。
- Tagged `go.mod` 为 `go 1.24.0`、toolchain 1.24.2；本机使用 Go 1.27.4 armv6l。`go mod verify` 通过。Go `tidy` 后模块图 53 项；默认 `CGO_ENABLED=0` 的实际构建图无 cgo，Opus C 文件仅 `with_opus_c` tag，Opus 本次不启用/不验证。依赖版本和伪版本以 `go.mod`/`go.sum` 为准，不跟踪 main。
- `DialogServerSession.Answer(AnswerOptions)` 返回 `*DialogMedia`；`DialogClientSession.Invite(ctx, InviteClientOptions)` 同样返回媒体对象，低阶流程须显式 `Ack`；二者及媒体需分别关闭。项目上游 README 同页快速例子没有反映当前媒体 API，**不能照抄**；以 tagged 源码和 `WEBRTC_PION_CHANGES.md` 为准。
- `DialogMedia.AudioReader` / `AudioWriter` 是 **编码后 payload** 的 `io.Reader`/`io.Writer`，并非 PCM。需显式 `audio.EncodeUlawTo` / `DecodeUlawTo` 等进行编解码；`WithAudioReaderJitterBuffer`、RTP/RTCP、DTMF API 存在，但语义、安全和真实设备互通均未验收。写端自身有 sample clock，不能再盲目重复节拍。
- `Transport.TLSConf`、`MediaSRTP`（源码注释 0 none/1 SDES）、DTLS/WebRTC 相关 API 存在，并不等于已配置防降级、证书验证或端到端加密。TLS 与 SRTP 必须分别强制，验证 PBX 每一 hop，绝不把明文退化为成功。SDES 依赖 TLS 保护信令中的密钥。`Register` / `RegisterTransaction` 和续期相关实现存在；防阻塞、认证失败、流保持、地址变更要自行验证。
- 许可证：Diago v0.42.2 `LICENSE.txt` 为 MPL-2.0；sipgo / Pion / Go 依赖及私有音频各有许可证，需进一步生成完整依赖清单、合法审查和网络分发合规。现有原创项目未指定许可证。不能把 Diago、AGPL 代码一起重新声明为任意许可证。

## 尚未完成

逐文件独立安全审计、生产 AT Broker、硬件音频适配、SIP 来电/去电和 TLS/SRTP、云 PBX、身份认证及防盗打、NAT 故障处理、APNs 客户端实测、端到端音频及性能测试均为 NOT TESTED/未实现。
