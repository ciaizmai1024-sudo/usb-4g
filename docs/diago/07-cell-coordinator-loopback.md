# SIP→蜂窝协调的 loopback + 假设备验证

2026-12-07：加入 `OutboundCoordinator` 和 `CellController` 接口；只允许预先指定单个号码、一次性授权、单路、15–120 秒（包括呼叫建立），必须确认空闲和 active 才启动媒体。拨号一旦尝试，无论返回什么都以独立超时尝试挂断及重新确认 idle；任何清理不确定将状态锁定为 uncertain。锁不提供自动恢复：生产实现必须独立确认物理状态后才能恢复。

`TestDiagoToFakeCellFullDuplexAndBye` 使用真实 loopback Diago INVITE/SDP/RTP/BYE，加假 CellController 和假 ModemAudio，双方分别验证一个 PCM/PCMU 帧，BYE 后检查一次 fake hangup。该测试没有凭据/真实号码/调制解调器，监听只在 127.0.0.1，不能称为蜂窝电话或 iPhone 验收。模拟测试还覆盖单次授权、取消、并发和挂断不确定。

实现依赖未来 Controller 对 context 有界响应，并在真实 call/session 中按 generation 原子性匹配；media 回调也必须遵守 ctx。真实 AT port、Diag PCM、SIP 监听及认证尚未连接；没有生产实现/可执行程序，不能拨打电话。不可将本测试里未鉴权的 loopback server 直接暴露 LAN。接入真实设备前仍需完成 AT/SMS 边界及 CMGS 模糊同步、供电/USB 故障恢复和独立安全审计；用户允许忽略欠压，但 USB 丢失意味着软件可能无法挂断和恢复 RAM，应准备电话端手动挂断。
