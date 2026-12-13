# Phase 4B — 私有诊断媒体复用与证据

## 复用边界

| 文件/层 | 复用与限制 |
|---|---|
| `modem_audio.go` / `audio_bridge.go` | 沿用 `ModemAudio`、独立采集/注入回路、关闭和 resample；不把 USB 包长当作音频帧长。旧 `OpenVerifiedAudio` 不允许凭通用 USB 描述符直接启动。 |
| `diago_media.go` | 沿用协商 PCMU/8000 Hz/单声道、典型 20 ms/160 样本、既有抖动/超时行为。本阶段不重写 Diago、Registrar、Digest、协调器或通话租约。 |
| `internal/smspubvoice/device_linux.go` | tty 枚举、同设备定位、flock/TIOCEXCL、termios/恢复以及打开时 legacy DiagSaver 管理握手是 **旧路径**。读写现在提供通用上下文接口；tty 写有既有 2 s 上限，尊重调用方取消，错误返回已写字节数。USBFS claim 不发送握手。 |
| `internal/smspubvoice/pcm.go` | 增量 Decoder 按记录长度/序号校验，可处理拆分/粘连并重同步；Extractor 只取已识别且符合形状的媒体记录；诊断日志或命令应答不是 PCM。Ubuntu 工作区后续窄记录解析和 playout 补帧改动未合入。 |
| `internal/smspubvoice/uplink.go` | 协议泵通过 `ReadContext/WriteContext/Close` 消费 transport；旧 tty、Fake 与 USBFS 均具备此形状，USBFS 仅做离线适配，**不会传给生产 Duplex**。短写/传输错误立即返回，不重发不确定 OUT；旧路径的应答等待、校验值、受限写入、恢复逻辑没有被拓宽。 |

## 固件及帧格式

- Ubuntu 实际呼出标签 `2bf0e60` 的配置/固件门槛是 `ML307A-DSLN-MTSH1S00`；Phase 3B 实机记录如此，且本阶段读取现有 localhost `/status` 的同 generation 缓存，版本字符串同样完全匹配。**这不是二进制、DB/符号或 RAM 版图同一性的证据**。未发起新的查询或运行 `VerifyUplink`。
- [Phase 4A](phase4a-audio-path.md) 和 [手册索引](ml307a-reference-index.md) 所列原厂资料不证明该 USB 私有路径。普通诊断日志、媒体形状、管理握手、原生回复与状态修改必须区分。旧写入会改变 RAM 中的运行时状态；即使不触及 NV 也不是只读，不能因版本字符串匹配而启用。
- 已知记录的媒体负载 3200 字节中只提取定义区域；名义下行 s16le 16 kHz，20 ms=320 样本/声道，可能单/双声道，双声道交错呈现，不保证某一声道等于远端。旧上行是 s16le 4 kHz 单声道，每 20 ms 80 样本/160 字节，不是 SIP 的 8 kHz。USB 512 字节仅为包长。格式证据来自旧代码与 [采样率记录](diago/35-audio-rate-evidence.md)，后续窄块和声道解释仍需验证。
- pump 的诊断输入缓冲与上行队列有界；命令应答匹配独立于消费者是否取走 raw chunks。现有 raw 队列满时会丢块，可能引起重同步和媒体空洞；尚未在真实 USBFS 的小包节奏下证明合适，也没有移入 Ubuntu 未提交的修复。旧路径继续处理取消、结束、恢复和错误，不放宽现有等待/重试约束。
- 历史硬件证据仍只是接通、部分会话双向非静音；另一次下行近乎静音，后续还有 IVR 超时与窄记录问题。见 [38](diago/38-ubuntu-real-call-2026-12-08.md)、[46](diago/46-outgoing-no-carrier-2026-12-09.md) 及原 Ubuntu 工作区本地记录 48。RTP 包计数不能证明可懂度。

## SIP 及媒体离线回归

实际执行现有 `TestMultiAccountAuthenticatedRegistrations`、`TestUnifiedGatewayDigestInviteRTPAndSMS`、`TestDiagoToFakeCellFullDuplexAndBye`、`TestDiagoLoopbackDialogAndPCMU`、`TestLANDigestDiagoLoopback`、`TestDiagoCancelDuringFakeCellSetup`。已验证 fake 呼出 INVITE/ACK、双向 PCMU、第二客户端 486、BYE/释放、通话中模拟 SMS、CANCEL；模拟来电沿用全量 Broker event/answer/reject 与租约测试，未新增完整入呼 SIP+RTP 端到端。现有关闭期 UDP ref 告警仍可见，未在本阶段改上游。旧媒体 fixture 覆盖分包/恢复、有界队列、取消、超时与恢复；这与新的假 USBFS 子实例覆盖互补，不是完整真实媒体链路。

没有修改短信历史、联系人、HTTPS，不开启真实通话。Tailnet/RTP 端口限制及 Linphone 实机仍待验收。

## 转接板备用证据

不购置硬件。若继续核查，请提供转接板**正反面清晰照片**，重点拍板号/版本、ML307A 附近的标注焊盘、排针及音频插座；如有，可提供该版原理图或引脚表。照片请遮挡 SIM、IMEI、二维码等标识。需要辨认 MIC±、SPK±、是否有 codec/插座，以及可疑的 PCM/I²S 标注；仅凭模块手册不能判断转接板是否实际引出。
