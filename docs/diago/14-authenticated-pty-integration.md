# 已认证的 Diago→假模组整链测试

`TestBrokerCellWithActualPTYHarness` 加入 Digest 认证：错误密码 INVITE 被拒绝且未进入呼叫处理器；随后正确认证完成 127.0.0.1 Diago INVITE、模拟 Broker 一次性 `10010`、假 PCM 两方向和 BYE/CHUP。连续 5 次通过；sipgo UDP reference-count warning 每次出现，原因未明。依然仅有假 PTY、假音频，不代表 iPhone、真实模组或实际通话通过。

一次测试命令超时后复测及连续 5 次通过，超时原因未确认，不能视为稳定性证明。系统当前 uptime 显示 20:32 左右启动，跨先前执行过程发生过重启；本轮未下发重启命令，缺少前次持久内核日志，原因未知，不推断为供电造成。检查时短信服务 active，`get_throttled=0x50000` 表示历史欠压/节流标志、当前低位标志未置位；设备/链路复位仍可能导致呼叫清理不确定。
