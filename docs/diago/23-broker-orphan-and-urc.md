# PTY 模拟 Broker：孤儿终结行和 SMS 续行

修复 `NO CARRIER` 在模拟 CHUP 时向应用重复转发；当无活动事务时遇到不可归属的最终结果行，进入 fail-closed，避免迟到 `OK` 被下一事务误消费（这可能在真实 unsolicited `NO CARRIER` 出现时过于保守，尚不支持生产）。SMS 续行优先解释为 SMS 内容，即使内容恰好是 `RING` 等字符串也不能当作通话 URC 或触发其他状态变化。

ARMv7 Go 全套和 29 项 PTY 测试通过。本设计并未解决任意迟到 final 恰好在后续事务已开始时的歧义，生产前仍须建立有证据的同步和重新连接策略。
