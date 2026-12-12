# Phase 1C：统一 Go AT Broker

## 接线与所有权

```text
mock Fake Modem / Linux serialport / USBFS Manager (Interface 2)
  → atcore.Transport → atcore.Engine（单 Reader、字节流、事务终结）
  → atbroker.Hub / 当前代际 Controller（调度、URC、租约）
      ├─ 现有 Go sms.ATModem（整笔业务事务、PDU、内存状态）
      ├─ 进程内 BrokerClient → 现有呼叫协调 → Diago v0.42.2
      └─ loopback /status（健康、代际、通话租约存在、事件统计）
```

`cmd/usb4gd` 使用这一接线；旧 `cmd/gateway`、`cmd/usb4g`、Python Broker 和独立 `usb-probe` 不被替换。后两者的硬件命令不能与同一模组的 `usb4gd` 同时运行。设备选择只能是 `mock`、`serial`（显式 `/dev` 路径）、`usbfs`（可配置拓扑；多设备歧义拒绝）。没有 `auto`、没有跨后端 fallback，没有触碰 Interface 0/1/3/4 或重新实现描述符解析。两个硬件模式只执行 `AT` 同步和 `AT+CLCC` 状态核对，不接听、挂断、拨号、不读写 SIM 短信、不执行诊断命令。只在 mock 中开放业务。

## 调度、事务与证据

- 每个代际一个调度 worker：最多 8 个电话优先请求、16 个普通请求等待，1 个执行中；队列满立即反馈忙。在双队列都有工作时，连续最多四个优先项后让普通队列获得一次选择。取消尚未取得的请求不会发送 AT；已执行请求使用其 context 结束并保留不确定结果。关闭先撤销代际并等待事务 worker，再关闭 Controller/Engine；底层 Transport 结束活动 I/O 后释放资源，AT reader、URC consumer 和 watchdog 都被等待退出。
- 通话命令沿用已有 `Controller`/`LeaseBook`/watchdog。短信连同 `CSCA`、`CMGF`、`CMGS` 提示符、PDU+Ctrl+Z、最终响应和模式恢复，整个序列持有同一个业务 gate；重要 URC 同时由独立 Reader 解析。不会为了新来的电话抢断短信提交。来电仍通过已存在的事件 ID + CLCC 验证；统一路径 mock 接听用标准 `ATA`，挂断沿用 `AT+CHUP`，执行前额外用 CLCC 核对当前租约绑定的记录。模拟 SIP BYE 后释放租约；已由对端挂断时只查询，不补发挂断。
- Engine 将 `+CMTI`/`+CDSI` 与 `+CMT`/`+CDS` 区分；PDU 续行、提示符以及 RING/CRING/CLIP/终止事件不混到 SMS final。`AT+CLCC` 活动时精确 `+CLCC:` token 是响应候选（结构化校验、去重索引、final、等待先前 URC 处理），其他时刻作为异步通知。固件若在同一次查询中穿插**同形**异步 `+CLCC:`，仅靠字节无法完全区分；不会用单条异步通知授权挂断。现有一次性 CONNECT 尾部 OK 窗口保留，同一读取批次的迟到终结不可穿越到下个事务。
- AT Engine 的 URC 行队列有界；Controller 是唯一消费点，通过序列水位同步而不是第二个消费者抢读。网络注册 URC 输出状态码而非含位置字段的原文；短信通知在 mock 排队读取 `SM` 槽位，`CMGR` 不删除短信，直接 PDU/报告和存储 PDU 使用现有解码。事件队列/普通业务队列不能容纳重要通知时，标记 `resync_required`、撤销可用代际，不静默继续。此阶段未做全量短信重扫或持久收件箱。
- 内存发送状态：`queued` → `sending` → `submitted` / `failed` / `unknown`；只有每段收到 `+CMGS` 引用号及 final `OK` 才标 `submitted`。收到引用而 final 缺失时保留 `unconfirmed_reference_seen` 与内部引用，仍为 `unknown`；**不重发**。本代次明确的状态报告需要收件人、引用号、时间窗唯一匹配，且全部分段成功才标 `delivered`。尚未实现跨代次/跨重启回执、临时失败策略或 SQLite。历史容量 64，满则拒绝新任务，不挤掉未知记录；HTTP 仅返回 ID、状态、计数等，不返回 PDU/正文。

## 连接代次与故障策略

新句柄首先 `AT`，再查询 `CLCC`。未确认空闲的已有通话不归本网关接管或挂断；保留在 `reconciling`，用只读 CLCC 等待空闲。确认后发布 `connected` 或 `reconnected`，`generation_changes` 记录切换次数。每次 SIP 对话使用固定代际的本地 BrokerClient；旧 dialog 的 cleanup 不能落到新 Transport。旧 ATD/CMGS 不在代际间排队。故障后 USBFS Manager 等原枚举消失或变化；tty 监视其配置路径的删除/节点变化。不会在同一枚举上仅凭再发一个 `AT` 就消除陈旧 final 的风险；这也意味着普通 framing fault 需实际重枚举或操作方重启。硬件模式主管如遇设备歧义、未授权访问等拒绝，不切换后端。

当前真实硬件媒体和业务都禁用。已有 SIP/Digest/PCMU 回环验证的是 SIP 侧模拟媒体，不能证明蜂窝 VoLTE 媒体。看门狗、CANCEL 和长时资源使用仍须按不同设备/网络条件另验；无硬件时进程可启动并等待，不需要 Python/.NET/libusb。
