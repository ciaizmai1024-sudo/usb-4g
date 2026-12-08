# Ubuntu ML307A 一次真实 SIP 呼出记录（2026-12-08）

## 代码与保护点

- 分支：`refactor/go-core`，本次测试实际源码版本为 `2bf0e60`。
- 本地标签：`hw/ubuntu-dial-2026-12-08`，指向上述代码提交；标签尚未推送。
- 受限原始运行日志：开发机 `/tmp/usb4g-call-window-20261208/session.log`，权限 `0600`。日志未纳入 Git，含本次测试相关号码信息。
- 呼叫前 SSH 管理路由确认在 `enp7s0`，不经 ML307A；ModemManager 当时 active/enabled，3GPP 注册状态为 home；AT tty 端口释放后才启动 Broker。SMSATBOX 服务在此 Ubuntu 主机上 inactive。

## 实际调用链

```text
Diago SIP UAC (`cmd/sipdial`, 127.0.0.1)
  → Digest 认证（挑战/应答）
  → Go `cmd/gateway` real-modem（一次性号码、单次、15 s 总预算）
  → Python `atbroker.py --real-device` 独占 `/dev/ttyUSB2`
  → 只读启动检查：`modem.status`、`AT+CLCC`、`AT+CGMR`
  → 固件匹配
  → SIP INVITE 被接受，broker 执行单次 ATD
  → 远端应答，Go Gateway 打开 ML307A 私有诊断音频（运行时 RAM 写入许可已显式启用）
  → SIP UAC 向蜂窝侧发送 1 kHz 合成测试音；不录音
  → 双向 RTP / AudioBridge 帧计数
  → 15 s 呼叫预算到期，SIP UAC 结束对话
  → broker `call.status`: `final=OK`, `calls=[]`
  → 收尾确认空闲，关闭 Gateway 和 Broker
```

## 结果与边界

- Gateway dry-run 与固件检查通过；日志仅报告 `firmware match=true`，不暴露固件串。
- UAC 在约 7.07 s 后得到 answered；发送 411 个 RTP 包，接收 62,400 字节。Gateway 记录 `rtp_rx=396`、`rtp_tx=390`，AudioBridge 记录 `rtp_in=387`、`rtp_out=390`。
- 实际媒体运行约 7.8 s。Gateway 按配置的 15 s 总预算记录 `timeout / context deadline exceeded`，最后一个 UAC 写入遇到已关闭 UDP connection。故该次呼叫并非干净的 E2E 软件 PASS。
- 唯一一次通话后，Broker 的只读 CLCC 核验返回 `final=OK,calls=[]`，支持“当前线路空闲已确认”；无重拨。
- 没有录音，也没有得到可核验的远端听感/可懂度报告。包计数不能证明测试音可听、采集声道正确、语音可懂、持续稳定或满足质量/时延要求。状态定为一次 HW 呼叫建立及双向媒体帧证据，不定为完整 E2E 全双工验收。
- 本次没有发送/删除短信。测试后 ModemManager 保持 `inactive`、UnitFileState `enabled`（按当次用户变更要求）；短信服务保持 inactive。USB/RNDIS 与 tty 节点仍在，RNDIS link 为 UP/LOWER_UP。由于 ModemManager 未重启，测试后没有再次通过 MM 查询注册状态；本次仅有停机前的 `home` 注册证据。
- 临时配置、凭据和测试二进制已删除；Broker、Gateway、监听端口均关闭。原始日志单独保留且不提交。

## 可声称的范围

- `HW`：本机 Ubuntu 上，固定目标的一次真实蜂窝呼出被接听；同一通呼叫期间双向 RTP/AudioBridge 有计数；呼叫后 CLCC 空闲确认。
- `NOT E2E`：可懂双向语音、音频方向映射、持续实时全双工、完整挂断竞态恢复、SIP 入呼、SMS 与通话并行、ModemManager 自动所有权协调。
- 此结果只对应 `2bf0e60` 及此次测试配置；不能推断 Raspberry Pi 3B 或其他平台已验收。不得自动重拨或在 CI 中拨真实号码。
