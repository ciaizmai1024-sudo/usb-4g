# 断连、迟到响应和模拟 hangup 的不确定性

增加 PTY 测试：CLCC 预检期间客户端断开时不得 ATD；ATD 已发送后客户端断开保留呼叫状态并由截止 watchdog 在模拟边界清理；事务超时后的迟到 OK 不得完成后续命令。等待呼叫、来电、终止事件分别处理，避免在空闲核验期间将新来电影响误认为安全。

发现并收紧先前模拟：`CHUP OK` 和后续空 CLCC 的响应可能在 IPC 丢失，客户端无法知道 broker 是否已释放呼叫 owner。由于当前没有代际绑定的 lease/reconciliation 协议，PTY broker 在此阶段拒绝确认 idle，协调器进入 `CallUncertain`；截止 watchdog 可在隔离模组内再次清理。故此更新后，`09-pty-end-to-end.md`、`14-authenticated-pty-integration.md` 的“最终 idle”仅表示假模组曾返回空 CLCC，**不再视为客户端和 broker 一致确认释放**。该保守行为可能让 fake line 保持锁定，不是生产解决方案，也不保证真实线路已挂断。

ARMv7/CGO=0 Go 全套和 27 项 PTY 测试通过；无真实 AT、短信或呼叫。
