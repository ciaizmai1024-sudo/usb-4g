# 独立 Digest 原型（仅测试）

`digest_auth.go` 是未导出、尚未接入服务的实验代码。针对 v0.42.2 自带认证 helper 的已知不足，添加基于 CSPRNG 和 HMAC-SHA256 的源 IP 绑定短期 nonce、Digest qop=auth、用户名/realm/实际 Request-URI/method 绑定、并发保护的 nonce-count 防重放、容量限制和常量时间摘要比较。MD5 用于旧 SIP 兼容，**不加密信令或 RTP，不适合公网**。不记录密码、nonce 或 Authorization。

测试：错误密码、IP、URI、method、过期、重复请求、32 个并发重放；两台真实 Diago UA 的 127.0.0.1 测试中一次 401 challenge 后成功 INVITE/BYE。全部 ARMv7/CGO=0 Go 测试和 14 项 PTY 测试通过。此测试未覆盖真实 iPhone、丢包重传下的事务处理、REGISTER、NAT、重启后的认证体验、源地址伪造、DoS 或外部审计；尚不能作为生产认证，也没有启动 LAN listener。iPhone 与公网接入仍需另外的信令/媒体加密与安全设计。
