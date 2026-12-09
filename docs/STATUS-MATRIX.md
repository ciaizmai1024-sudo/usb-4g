# 功能矩阵:源码 / 离线测试 / 真机验证 / 真实通话验收

图例:`—` 未实现 · `impl` 已写代码但未测 · `sim` 模拟/回环通过 · `host` PC/CI 通过 ·
`hw` 真机硬件通过(单向或单项) · `call` 真实蜂窝通话验收通过

| 能力 | 状态 | 依据 |
| --- | --- | --- |
| AT 引擎、PDU/文本短信、分段/UDH、状态报告 | sim+hw | `usb4g` 63 项测试;真机中文/长短信收发记录 |
| Go SMS 编码与 SMS-SUBMIT | sim | `internal/sms` 有 GSM 7-bit、UTF-16BE、数字 TP address/SMSC、UDH concat、SMS-SUBMIT 纯组包；短 PDU/地址使用 Python golden vectors，分片/140-octet 边界测试通过。尚无 DELIVER/STATUS-REPORT 解码、UDH 重组、AT/CLI/生产集成；Go UCS-2 16-bit UDH 每段限 66 code units（Python 现状 67，待差异审查） |
| Go 阶段 2: device inventory / serial port 抽象 | sim(PTY) | `modemdevice.Scanner/Watch`、`serialport.Port`、generation/fingerprint 与 Linux raw 8N1/exclusive open；PTY 测试通过。未对真实 modem open/验收，未接入生产服务 |
| Go 阶段 3: AT transaction core | sim(fake transport) | `internal/atcore` 有界事务、URC/continuation、prompt、超时锁定、CONNECT duplicate-OK opt-in 测试通过；未接入生产 broker，Python AT client 保留 |
| Go 阶段 4: Python broker migration | sim(PTY) | `internal/atbroker.Controller` 已接 IPC、AT core、出呼/CLCC/挂断、owner/generation lease 与响应写回确认后释放；内存 fake transport 与 Linux OS PTY+Unix IPC roundtrip 通过，非真实 modem。incoming answer/reject 有显式 opt-in 的 fake/PTY event-bound 测试但未接生产 CLI/真机；Linux owner-death/deadline watchdog 已有 fake transport 测试；异常/重连和 Python 229 用例等价仍缺，不部署，生产仍由 Python broker 管理 |
| SMSATBOX 保短信桥(flock、阻断 `AT+CMGD`、`+CLIP` 由 `+CLCC` 推导) | hw | 部署的 `smsatbox-serial-bridge.py`,桥与 SMSATBOX active,短信在收发 |
| AT broker IPC(`call.incoming`/`call.answer`/`call.reject`/status/dial/hangup) | sim+HW(出呼；远端结束修复待复测) | PTY 覆盖 event-bound ATA/CHUP、CLCC/lease、已绑定出呼的 `NO CARRIER`→空 CLCC→lease release；Go client/controller 与 Python broker 测试通过。真实出呼曾在 `NO CARRIER` 时触发 broker 停机；修复后的硬件行为未验证。入呼未做硬件验证。
| broker 真实设备模式(`--real-device`,字符设备校验、flock、代际绑定) | HW(一次窗口) | Ubuntu 上成功取得 `/dev/ttyUSB2` 独占；generation 与 USB 接口绑定；一次呼出后 CLCC 空闲确认。未验 USB 重连及 SMS owner 协同 |
| 号码策略、单线路、owner 绑定、时长守卫、崩溃清理 | sim+HW(部分) | 可信 LAN 配置允许任意格式有效号码并取消网关计时器；生产 broker 仍保留 3600 秒硬看门狗、单线路和 lease/CLCC 清理。真实呼叫曾建立；开放策略/长呼以及 `NO CARRIER` 修复均待硬件复测。崩溃清理、USB 故障恢复仍仅模拟或未验 |
| 开放目的 + 网关不限时(可信 LAN) | sim+PTY；HW 刚部署未测 | `call.authorized_number=""` 与 `max_duration_seconds=0`；broker 需 `--allow-any-number`,并保留 `--call-max-seconds`(1..7200,默认 60)硬看门狗。PTY 集成在一进程内连拨两号并完成 lease/CHUP/空闲确认；号码校验、单线路与 fail-closed 边界不变。详见 `docs/diago/44-open-destinations-unlimited-call-2026-12-08.md` |
| 通话 lease 与 generation 绑定 | sim+一次 HW | 本次 Go gateway/Broker real-mode 使用代际绑定完成拨号与清理；事后 call.status 对同一 generation 返回空 CLCC。Broker 重启、崩溃恢复和跨 owner 仍未验证 |
| `AT+CMGS` 缺最终 `OK` 的同步边界 | fail-closed | 设计上锁死,**未**证明短信与通话可安全并发 |
| Digest 认证(CSPRNG nonce、qop=auth、nc 重放、源 IP 绑定) | sim+一次 localhost HW 呼出 | Digest UAC 对 real-modem gateway 完成 loopback SIP 呼叫；不是 iPhone/Linphone 互通或远程 LAN 安全验收 |
| SIP Registrar（Digest REGISTER、多账号/多 Contact、expiry/CSeq） | sim | UDP loopback 挑战/注册/多 Contact/通配符注销通过；绑定仅内存、重启丢失、NAT 路由未实现。详见 `docs/diago/39-lan-sip-registrar-2026-12-08.md` |
| Diago v0.42.2 协商与 `DialogMedia` 编码 I/O | sim+host | 回环 INVITE/SDP/ACK/RTP/BYE;API 契约测试 |
| AudioBridge:PCMU↔PCM、16k→8k→4k、限长抖动缓冲 | sim | 500 帧双向假设备压力测试 |
| 私有诊断音频**上行**(4kHz 单声道注入) | hw | 真机通话中对方听到注入音(`ml307a-volte-lab/reports/15`) |
| 私有诊断音频**下行**(16kHz 采集) | hw(单向) | 录音可懂(`reports/16`);**声道方向未确定**,有跳变。smspub 文档显示设备会回报 `channels:1|2`,所以不能把双声道当成常量 |
| 注入采样率能否高于 4kHz | 证据不足 | pinned 代码只允许向 HAL 采样率地址写 4000 或固件默认 8000,其他值直接拒绝;16k 注入需要重新核算帧几何与缓冲(`docs/diago/35-audio-rate-evidence.md`) |
| SIP↔蜂窝实时双向媒体帧 | hw(单向听感确认；近期能量仅) | 既有一次 13.3 秒真实呼叫中，操作者确认 modem→SIP 能清楚听见对方；反向可懂度未确认。2026-12-09 最近一段会话两方向曾有非静音峰值(`capture_peak=19049`,`inject_peak=7642`)，但无录音、无法判断语音可懂；另一段会话 modem capture 峰值仅 7 且 499 静音帧。近期 `NO CARRIER` 使服务退出，修复后尚未硬件复测。RTCP 混入 RTP 端口造成 `RTCP Unmarshal error` 日志噪声,未调查 |
| 私有诊断音频上行注入在网关路径上的听感 | hw(早期 lab) | 对方听到注入音来自 `ml307a-volte-lab` 报告，非本次网关通话；网关→蜂窝方向在本次通话未单独确认 |
| 采集声道选择正确性 | impl | `capture_channel` 必须显式指定,但 0/1 语义未实测 |
| 呼入(RING/CLCC → Registrar Contact INVITE → ATA/lease → 媒体桥) | sim+PTY/loopback；HW 未测 | 二进制集成以 Digest REGISTER 的本地 SIP UAS 验证 INVITE、SIP 接听后 ATA、媒体桥启动及 BYE/CHUP/idle 清理。仅选首个允许的 UDP/LAN Contact；未实现 NAT/并行振铃，未做真实硬件呼入。真实模式需显式 `-allow-real-incoming`；详情见 `docs/diago/43-sip-incoming-loopback-2026-12-08.md` |
| Go unified CLI (`cmd/usb4g`) | sim | `gateway` 子命令复用 `internal/gatewayapp`，`scan` 只读输出 USB inventory，`sms-pdu` 仅离线组包不发送；旧 `cmd/gateway` 入口保留。未整合 Go broker daemon、SMS AT 收发或部署生命周期 |
| 可运行网关命令(echo/mock/real、状态端点、优雅退出) | sim+HW(单次) | PTY 二进制回环通过；Ubuntu real-modem 启动预检/固件匹配通过并承载一次真实呼出。硬件执行超时，不代表完整可靠性验收 |
| 真实蜂窝拨号(SIP → ATD) | HW(呼叫建立/挂断单次通过，媒体受时限) | Ubuntu 一次授权呼叫：Digest SIP UAC 得到 answered，真实 modem 预检固件匹配；单次呼叫 15 秒预算结束后 gateway 报 timeout。随后 broker `call.status`=`final=OK,calls=[]` 确认空闲。历史 10010 失败案例仍保留；本次非 E2E 语音质量验收 |
| 拨号结果码 `CONNECT` 建模与失败后可恢复 | hw(日志观察)+ sim | 真机日志显示语音 `ATD<num>;` 被以裸 `CONNECT`+重复 `OK` 应答，旧实现当未建模输出→broker 停机→线路永久锁死(表现为“秒挂断”)。现在 `CONNECT` 被接受为 ATD 已接受、仅 CLCC 证明通话存在；查询被呼叫进度打断时有界重试；broker 停机时网关退出交由 systemd 重启。详见 `docs/diago/45-connect-dial-final-2026-12-09.md`；修复后的真机复测待做 |
| 短信与通话同时可用(生产 broker) | — | 生产 broker 未实现;窗口内短信会中断 |
| 4G 数据(RNDIS)与通话并存 | hw(仅数据) | 数据通路稳定;与通话并存未测 |
| 供电/USB 只读检查(欠压标志、journal 计数、by-id 解析) | sim+hw | `real_preflight.py` + 窗口脚本 check 模式在真机通过 |
| 维护窗口脚本(备份+校验+恢复) | 不安全，apply 已禁用 | 曾短时切换并恢复服务；异常处理和崩溃恢复未经充分验证 |
| CI(Python/Go/交叉/竞态) | impl | workflow 已加入,尚未在 GitHub 上跑过结果 |

## 结论（2026-12-09 更新）

Ubuntu 局域网 real-modem 网关完成过真实 SIP→ATD 呼叫；既有听感确认仅覆盖 modem→SIP 方向。2026-12-09 的能量遥测显示一段呼叫两向均有非静音样本，但无录音、不能证明双向语音可懂；另一段下行采集几乎静音。该次 `NO CARRIER` 触发 broker 退出的问题已在代码/PTy 中修复，硬件复测尚未进行。同日已把号码与时长限制改为显式策略（开放目的 + 网关不限时，
broker 保留 3600 秒看门狗），该策略目前只有 Go/PTY/Python 模拟证据，真机长通话待实测。
上述修复后的 broker/gateway 已部署；systemd 服务当前 active，SIP 仅监听 `172.22.22.131:5060/UDP`，`Restart=no` 仍保留以避免重启风暴。此次启动完成固件校验，未发起呼叫。此前一次 18811939349 无应答尝试与本次媒体会话分开记录。ModemManager 保持
inactive/enabled；SMSATBOX 服务未运行,短信与通话并发未测。完整运行证据见
`docs/diago/38-ubuntu-real-call-2026-12-08.md` 与 `docs/diago/44-open-destinations-unlimited-call-2026-12-08.md`。
