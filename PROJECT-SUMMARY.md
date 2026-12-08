# 项目总结与验证边界

整理日期：2026-12-07。实验环境为 Raspberry Pi、ML307A（特定 DSLN 固件）、SMSATBOX 和可信 LAN 上的 iPhone SIP 客户端。此文件仅概述，不包含号码、短信、口令或录音。

## 能力与证据

| 项目 | 状态 | 证据和限制 |
|---|---|---|
| Python 短信 PDU/文本 | 部分实机通过 | 读取已存短信、PDU/文本发送和编码测试；模组接受不代表投递。实时 `watch()` URC 未独立实机验证。 |
| SMSATBOX 保护 | 已部署，受限制 | 串口桥独占 AT 并阻止 `AT+CMGD`；SIM 容量有限，不能保证数据库重启后不重复导入。实时发送、接收仍需端到端验证。 |
| 来电号码适配 | 部分通过 | 真实呼入中，桥观察 `+CRING` 并从入呼 `+CLCC` 提取号码。一次验证中途 USB 断连，未生成未接记录；端到端未通过。 |
| USB 标准音频 | 不支持/未发现 | 当前 USB 描述符无标准 USB Audio 接口，AT PCM 命令返回错误；不排除私有接口。 |
| 蜂窝上行音频 | 单方向实机 PASS | 用户确认电话端听到通过私有诊断接口注入的测试音；仅该受限实验，不代表长期稳定。 |
| 蜂窝下行音频 | 单方向实机 PASS | 用户确认录音中可听到电话声音。存在捕获缺口；左右声道对应关系未确认。 |
| 同一通电话实时双向媒体 | 一次 HW 帧级证据，未完整验收 | 同一通短测两向 RTP 与 AudioBridge 都有帧，但预算超时、未录音/确认听感；两向包计数不等于可懂度、稳定双工或语音质量达标。 |
| iPhone ↔ Pi SIP/RTP | 回声 PASS | 用户确认本地 PCMU 回声；不连接蜂窝模组。 |
| SIP ↔ 蜂窝呼出 | 单次 HW 呼叫建立/挂断确认；语音 E2E 未通过 | 2026-12-08 Ubuntu 真实模组窗口：Go `cmd/gateway` real-modem + Python real-device broker，Digest UAC 呼叫得到 answered；双向 RTP/AudioBridge 计数非零。15 秒总预算触发 timeout，媒体约 7.8 秒；随后 `call.status` `final=OK,calls=[]`。无录音/远端听感确认，不能标记完整通话或可懂双工 PASS。详见 `docs/diago/38-ubuntu-real-call-2026-12-08.md`。 |
| 呼出状态可确认性 | 模拟 PASS | broker 下发与进程/代际绑定的通话 lease,挂断必须出示 lease,释放需应答真正送达;PTY 集成断言清理进入 `CallIdle`。 |
| SIP Registrar | 模拟通过（本次新增） | Digest REGISTER 支持最多 32 账号、每 AOR 最多 8 个多 Contact、短期内存绑定/expiry/CSeq/通配符注销；不提供持久化或 NAT 路由，未做设备互通验收。详见 `docs/diago/39-lan-sip-registrar-2026-12-08.md`。 |
| SIP ↔ 蜂窝呼出 | hw(单次呼出 + 首次人工听感确认) | Ubuntu 局域网部署：一次 10010 呼出持续 13.3 秒，`rtp_in=248`/`rtp_out=664`，操作者确认可懂(听到对端)。旧一次(18811939349)未获 SIP 应答与 RTP，不计入通话证据。呼出策略可为固定号码+15..120s 上限，或可信 LAN 下开放目的+不限时(broker 3600s 看门狗)，后者真机长通话未实测。见 `docs/diago/38`、`docs/diago/44`。 |
| SIP ↔ 蜂窝呼入 | sim+PTY/loopback；HW 未测 | 二进制测试用 Digest REGISTER 的本地 SIP UAS 验证事件轮询、Contact INVITE、SIP 接听后 ATA/lease、媒体桥启动及 BYE/CHUP/空闲确认。当前仅首个允许的 UDP/LAN Contact；NAT 与并行振铃未实现；real-modem 答接需要显式 `-allow-real-incoming`。详见 `docs/diago/43-sip-incoming-loopback-2026-12-08.md`。 |

## 架构

```text
短信: SMSATBOX <─PTY─> 独占串口桥 <─AT─> ML307A
                         └─拦截 CMGD，保留 SIM 原件
实验: iPhone SIP <─LAN SIP/PCMU─> Pi 回声（不连接 ML307A）
网关: iPhone SIP <─Digest/PCMU─> cmd/gateway <─broker IPC/lease─> atbroker <─AT─> ML307A
                              └─ mock-modem 已全链路回环;real-modem 未拨号
      PCM ↔ 私有诊断音频(上行注入 4kHz、下行采集 16kHz 双声道,声道未定)
```

真实接入仍需:生产级 AT broker(保留 SMSATBOX 短信语义与 `+CMGS` 无最终 OK 的同步边界)、SIP Registrar 持久化/NAT/并行振铃策略、受控诊断音频与恢复、硬件呼入及端到端双工验收。`scripts/real_call_window.sh` 提供只读预检/备份/恢复,`apply` 才会临时交出 AT 口(窗口内短信不可用)。私有路径涉及固件特定运行时 RAM 写入,不是厂商稳定 ABI;USB 断开可能使挂断或状态恢复无法确认。应先处理反复欠压和 USB 掉线,再逐项开展明确授权的限时测试。

`AT+CEMODE` 曾在一次授权试验中改为 0 且一个模组重启后仍为 0；不能因此认定短信故障原因、SGs 状态、IMS 可用性或断电持久性。发布快照默认不改变该配置。`AT+CLAC` 曾未返回最终响应，命令列表不完整。

## 脱敏与快照差异

此快照排除原始短信、录音、日志、数据库、密钥、凭据、硬件串号、SDK 和设备厂商资料。真实 PDU 测试替换为合成数据，故不再保留真实样本覆盖；目录/文档中的示例值仅供演示。基于安全考虑，本快照的 `Sms.configure()` / CLI `sms config` 默认 `ce_mode=None/off`，与原运行目录中曾有的默认值不同；无自动部署操作。发布前仍需检查第三方许可证和隐私。
