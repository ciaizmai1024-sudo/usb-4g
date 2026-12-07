# Diago 真实 API loopback 验证（2026-12-07）

新增 `experiments/diago-gateway/dialog_loopback_test.go`，完全绑定 127.0.0.1、无真实 AT/诊断/电话：

1. 两个 Diago v0.42.2 UA 完成真实 UDP INVITE、SDP、ACK、PCMU RTP 单向发送及原样回声、BYE；服务端使用已实现的 `NewNegotiatedPCMU`（含 3/10 帧有界 jitter）。PASS。不是双向电话、对讲、认证或 iPhone 验收。
2. Diago server request middleware 拒绝匿名 INVITE、阻止到达对话 handler。PASS，但只是固定拒绝，不是 Digest 认证。一次运行中 sipgo 打印 UDP ref negative 警告，需在集成阶段复现调查，不应忽略。
3. 审计 Diago v0.42.2 的 `diago.go` 服务端初始 INVITE 处存在 `TODO authentication`；`WithAuth` 不应被当成自动保护所有呼叫。`digest_auth.go` 的示例实现缺乏目前项目原有安全策略的完整 source binding、qop replay 防护等；公开 LAN listener 前必须实现并测试明确的认证和注册，不能只用默认配置。

这轮没有启动 LAN 监听服务，也没有发起蜂窝电话。仍欠生产 AT Broker、呼叫状态/媒体的实际 SIP 接线、完整认证、SIP CANCEL/BYE 和 USB 故障测试、单次号码授权及音频 RAM 安全恢复。当前供电仍显示实时欠压和降频；用户已明确要求继续，但 USB 断开仍可能令挂断和恢复无法确认。
