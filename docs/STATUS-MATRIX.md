# 功能矩阵:源码 / 离线测试 / 真机验证 / 真实通话验收

图例:`—` 未实现 · `impl` 已写代码但未测 · `sim` 模拟/回环通过 · `host` PC/CI 通过 ·
`hw` 真机硬件通过(单向或单项) · `call` 真实蜂窝通话验收通过

| 能力 | 状态 | 依据 |
| --- | --- | --- |
| AT 引擎、PDU/文本短信、分段/UDH、状态报告 | sim+hw | `usb4g` 63 项测试;真机中文/长短信收发记录 |
| SMSATBOX 保短信桥(flock、阻断 `AT+CMGD`、`+CLIP` 由 `+CLCC` 推导) | hw | 部署的 `smsatbox-serial-bridge.py`,桥与 SMSATBOX active,短信在收发 |
| AT broker IPC(`call.incoming`/`call.answer`/status/dial/hangup) | sim+HW(仅一次受控呼出) | PTY 覆盖只读来电快照、事件 ID 绑定 `ATA`、前后 `CLCC` 身份校验、lease、挂断/空闲确认及远端结束；Go client 与 Python broker PTY 回环通过。没有硬件呼入或 SIP 路由验证。Ubuntu 上一次 Go gateway 呼出后 `call.status` 返回 `final=OK,calls=[]`。
| broker 真实设备模式(`--real-device`,字符设备校验、flock、代际绑定) | HW(一次窗口) | Ubuntu 上成功取得 `/dev/ttyUSB2` 独占；generation 与 USB 接口绑定；一次呼出后 CLCC 空闲确认。未验 USB 重连及 SMS owner 协同 |
| 一次性号码策略、单线路、时长上限、owner 绑定、崩溃清理 | sim+一次 HW 呼出 | 本次 config/CLI 一致授权单个目标、最大 15 s、一次尝试；预算结束后线路已由 CLCC 确认为空闲。崩溃清理、USB 故障恢复仍仅模拟或未验 |
| 通话 lease 与 generation 绑定 | sim+一次 HW | 本次 Go gateway/Broker real-mode 使用代际绑定完成拨号与清理；事后 call.status 对同一 generation 返回空 CLCC。Broker 重启、崩溃恢复和跨 owner 仍未验证 |
| `AT+CMGS` 缺最终 `OK` 的同步边界 | fail-closed | 设计上锁死,**未**证明短信与通话可安全并发 |
| Digest 认证(CSPRNG nonce、qop=auth、nc 重放、源 IP 绑定) | sim+一次 localhost HW 呼出 | Digest UAC 对 real-modem gateway 完成 loopback SIP 呼叫；不是 iPhone/Linphone 互通或远程 LAN 安全验收 |
| SIP Registrar（Digest REGISTER、多账号/多 Contact、expiry/CSeq） | sim | UDP loopback 挑战/注册/多 Contact/通配符注销通过；绑定仅内存、重启丢失、NAT 路由未实现。详见 `docs/diago/39-lan-sip-registrar-2026-12-08.md` |
| Diago v0.42.2 协商与 `DialogMedia` 编码 I/O | sim+host | 回环 INVITE/SDP/ACK/RTP/BYE;API 契约测试 |
| AudioBridge:PCMU↔PCM、16k→8k→4k、限长抖动缓冲 | sim | 500 帧双向假设备压力测试 |
| 私有诊断音频**上行**(4kHz 单声道注入) | hw | 真机通话中对方听到注入音(`ml307a-volte-lab/reports/15`) |
| 私有诊断音频**下行**(16kHz 采集) | hw(单向) | 录音可懂(`reports/16`);**声道方向未确定**,有跳变。smspub 文档显示设备会回报 `channels:1|2`,所以不能把双声道当成常量 |
| 注入采样率能否高于 4kHz | 证据不足 | pinned 代码只允许向 HAL 采样率地址写 4000 或固件默认 8000,其他值直接拒绝;16k 注入需要重新核算帧几何与缓冲(`docs/diago/35-audio-rate-evidence.md`) |
| SIP↔蜂窝实时双向媒体帧 | HW(一次短测，未完整验收) | 同一真实通话内 SIP/RTP 双向计数非零：`rtp_rx=396,rtp_tx=390`，AudioBridge `387/390`；媒体约 7.8 秒后 15 秒总预算超时。没有录音/远端听感确认，故可懂度、时延、丢包及持续双工仍未验收 |
| 采集声道选择正确性 | impl | `capture_channel` 必须显式指定,但 0/1 语义未实测 |
| 呼入(RING/CRING/CLIP/CLCC → ATA/lease → Registrar Contact INVITE) | broker 部分 sim；E2E 未实现 | Broker `call.answer` / `call.reject` 均绑定 event ID 并核验 CLCC；answer 需 lease 管理，reject 需 CHUP 后空闲确认。Go client/controller 与 Python broker PTY 回环通过。Go SIP 网关尚未消费事件，未做 Contact 路由、媒体桥或硬件呼入测试；详见 `docs/diago/41-broker-incoming-answer-lease-2026-12-08.md`、`docs/diago/42-broker-incoming-reject-2026-12-08.md` |
| 可运行网关命令(echo/mock/real、状态端点、优雅退出) | sim+HW(单次) | PTY 二进制回环通过；Ubuntu real-modem 启动预检/固件匹配通过并承载一次真实呼出。硬件执行超时，不代表完整可靠性验收 |
| 真实蜂窝拨号(SIP → ATD) | HW(呼叫建立/挂断单次通过，媒体受时限) | Ubuntu 一次授权呼叫：Digest SIP UAC 得到 answered，真实 modem 预检固件匹配；单次呼叫 15 秒预算结束后 gateway 报 timeout。随后 broker `call.status`=`final=OK,calls=[]` 确认空闲。历史 10010 失败案例仍保留；本次非 E2E 语音质量验收 |
| 短信与通话同时可用(生产 broker) | — | 生产 broker 未实现;窗口内短信会中断 |
| 4G 数据(RNDIS)与通话并存 | hw(仅数据) | 数据通路稳定;与通话并存未测 |
| 供电/USB 只读检查(欠压标志、journal 计数、by-id 解析) | sim+hw | `real_preflight.py` + 窗口脚本 check 模式在真机通过 |
| 维护窗口脚本(备份+校验+恢复) | 不安全，apply 已禁用 | 曾短时切换并恢复服务；异常处理和崩溃恢复未经充分验证 |
| CI(Python/Go/交叉/竞态) | impl | workflow 已加入,尚未在 GitHub 上跑过结果 |

## 结论（2026-12-08 更新）

Ubuntu 上已完成一次明确授权的真实 SIP→ATD 呼出：远端接听后 SIP/RTP 与私有音频桥两向均有数据，且通话后 CLCC `final=OK,calls=[]` 确认线路空闲。但总时限到达后 gateway 记录 timeout，媒体只持续约 7.8 秒；本次没有录音或远端听感确认。因此状态仅为单次 HW 呼叫/双向媒体帧证据，**不是可懂语音、稳定全双工或完整 E2E PASS**。ModemManager 按用户本次要求保持 inactive/enabled；SMSATBOX 服务未运行，短信与通话并发未测。完整运行证据见 `docs/diago/38-ubuntu-real-call-2026-12-08.md`，受限原始日志在开发机 `/tmp/usb4g-call-window-20261208/session.log`。
