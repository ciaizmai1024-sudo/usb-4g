# SIP CANCEL 与假蜂窝呼叫清理

两台真实 Diago UA 在 127.0.0.1 测试：UAS 先发 180，假 `CellController` 停在等待接通；UAC 取消后，sipgo server transaction 的 `OnCancel` 观察到真实 SIP CANCEL，dialog context 被取消，协调器执行假 Hangup 和空闲确认，media 未启动。重复 3 次通过。SIP CANCEL 被 transaction layer 消费，不能依靠普通请求 middleware 收到独立 CANCEL 来判定；测试使用交易回调观察。

日志重复出现已知 UDP refcount 警告，其中一次出现 CANCEL 后 ACK 未匹配对话 warning，根因待查，不能忽略为必然无害。没有丢包、真实 iPhone、认证、PTY 或实际 modem；单个测试不能证明完整 SIP CANCEL/重传边界。仍无真实拨号实现。
