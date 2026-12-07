# 结构化 Broker 客户端及蜂窝状态解析（隔离阶段）

2026-12-07：加入 Go Unix Socket 客户端和 `brokerCell`，以结构化 `call.status` / `call.dial` / `call.hangup` 表达预期调用；严格限制号码字符，解析 `+CLCC` 主叫方向、状态、通话类型和多方标志，拒绝多个呼叫、状态异常、格式错误和状态不明。响应带 request id 校验、长度限制和 context/deadline；丢失响应为不确定，不自动重试。新增只读 `cmd/brokercheck` 仅请求 `modem.status`，不执行电话或任意 AT。

**仍不能真实通话。** 现有 `atbroker.py` 只接 fake PTY、拒绝 `call.dial` 和 `call.hangup`。`brokerCell` 与 coordinator 尚未接入可运行 SIP 服务。真实 Broker 必须支持请求方身份绑定、不可伪造且具 generation 的 call lease、idle 检查与拨号原子化、进程死亡和失败恢复；单独依赖 CLCC→dial 两条命令存在竞争，特别是外部来电在两者间到达。Go 客户端目前没有服务端 peer credentials 校验，也不能以 socket 文件权限检查替代该校验。不能将其指向生产 AT 口或部署为网关。

模拟测试覆盖结构化请求、响应 ID 不匹配、取消、CLCC 格式和 fake broker 禁止拨号。ARMv7/CGO=0 全部 Go 测试及 7 项 PTY 测试通过。未访问真实 AT、诊断口或电话；供电采样仍为 `0x50005`，用户要求忽略但 USB 断开会使挂断与 RAM 恢复不确定。
