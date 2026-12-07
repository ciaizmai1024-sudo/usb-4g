# 功能矩阵:源码 / 离线测试 / 真机验证 / 真实通话验收

图例:`—` 未实现 · `impl` 已写代码但未测 · `sim` 模拟/回环通过 · `host` PC/CI 通过 ·
`hw` 真机硬件通过(单向或单项) · `call` 真实蜂窝通话验收通过

| 能力 | 状态 | 依据 |
| --- | --- | --- |
| AT 引擎、PDU/文本短信、分段/UDH、状态报告 | sim+hw | `usb4g` 63 项测试;真机中文/长短信收发记录 |
| SMSATBOX 保短信桥(flock、阻断 `AT+CMGD`、`+CLIP` 由 `+CLCC` 推导) | hw | 部署的 `smsatbox-serial-bridge.py`,桥与 SMSATBOX active,短信在收发 |
| AT broker IPC(`modem.status`/`call.status`/`call.dial`/`call.hangup`/`at.query`) | sim | PTY harness 117 项测试;真机仅做过只读身份+锁探测 |
| broker 真实设备模式(`--real-device`,字符设备校验、flock、代际绑定) | impl+只读探测 | 真机预检返回 `lock=busy`,证明单 owner 生效;尚未在真机跑通完整 broker |
| 一次性号码策略、单线路、时长上限、owner 绑定、崩溃清理 | sim | broker + coordinator 测试;真实拨号未做 |
| 通话 lease 与 generation 绑定、挂断需出示 lease、释放需应答送达 | sim | 新增 broker/Go 测试;PTY 集成断言清理已确认(`CallIdle`) |
| `AT+CMGS` 缺最终 `OK` 的同步边界 | fail-closed | 设计上锁死,**未**证明短信与通话可安全并发 |
| Digest 认证(CSPRNG nonce、qop=auth、nc 重放、源 IP 绑定) | sim | 单元测试 + Diago 回环 401 挑战;真机 iPhone 侧未做过认证拨号 |
| Diago v0.42.2 协商与 `DialogMedia` 编码 I/O | sim+host | 回环 INVITE/SDP/ACK/RTP/BYE;API 契约测试 |
| AudioBridge:PCMU↔PCM、16k→8k→4k、限长抖动缓冲 | sim | 500 帧双向假设备压力测试 |
| 私有诊断音频**上行**(4kHz 单声道注入) | hw | 真机通话中对方听到注入音(`ml307a-volte-lab/reports/15`) |
| 私有诊断音频**下行**(16kHz 采集) | hw(单向) | 录音可懂(`reports/16`);**声道方向未确定**,有跳变。smspub 文档显示设备会回报 `channels:1|2`,所以不能把双声道当成常量 |
| 注入采样率能否高于 4kHz | 证据不足 | pinned 代码只允许向 HAL 采样率地址写 4000 或固件默认 8000,其他值直接拒绝;16k 注入需要重新核算帧几何与缓冲(`docs/diago/35-audio-rate-evidence.md`) |
| SIP↔蜂窝实时全双工 + 可懂度 + 时延 + 丢包统计 | — | 从未在同一通真实通话中同时建立两方向 |
| 采集声道选择正确性 | impl | `capture_channel` 必须显式指定,但 0/1 语义未实测 |
| 呼入(RING/CRING/CLIP/CLCC → SIP INVITE → ATA) | — | 只有事件解析与模拟协调,无真实呼入 |
| 可运行网关命令(echo/mock/real、状态端点、优雅退出) | sim | `TestGatewayBinaryWithPTYBroker` 通过;真实模式启动检查只在真机做过只读预检 |
| 真实蜂窝拨号(SIP → ATD) | — | **从未通过网关拨出任何号码**,包括 10010 |
| 短信与通话同时可用(生产 broker) | — | 生产 broker 未实现;窗口内短信会中断 |
| 4G 数据(RNDIS)与通话并存 | hw(仅数据) | 数据通路稳定;与通话并存未测 |
| 供电/USB 只读检查(欠压标志、journal 计数、by-id 解析) | sim+hw | `real_preflight.py` + 窗口脚本 check 模式在真机通过 |
| 维护窗口脚本(备份+校验+恢复) | sim(只读) | `check` 模式已生成并校验备份;`apply` 未执行(需授权) |
| CI(Python/Go/交叉/竞态) | impl | workflow 已加入,尚未在 GitHub 上跑过结果 |

## 结论

代码与离线测试面已经很宽,但**真实蜂窝语音通话(SIP→ATD→双向音频)仍未做过一次**。私有音频的上下行分别在真机上单项通过,这不等于实时双工。下一步的最小可信证据是:一次受控窗口内、一次性号码、双向可懂、挂断可确认、短信服务恢复且数据库中旧短信仍在。
