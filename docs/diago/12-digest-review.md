# Diago v0.42.2 Digest 认证审查（阻止部署）

`diago.NewDigestServer().AuthorizeRequest` 不能直接作为本项目完整的认证边界：读取 v0.42.2 源码发现挑战不设置 qop，成功后 nonce 没有一次性消费或 nonce-count 防重放；它使用请求凭证中的 URI 计算摘要但没有在该函数内比对实际 Request-URI，且没有显式检查提供的用户名、realm 是否匹配。该函数进行响应摘要比对，因此不意味着不知道密码即可生成有效摘要；但不能依此推断其满足网关对重放、目标绑定和密钥保护的要求。

另外，nonce 记录插入缓存后才设置 `expireTimer`，`Close` 遍历时调用 `v.expireTimer.Stop()`；并发关闭与挑战创建可能存在空指针/生命周期竞争风险，尚未在 race detector 证实。不要对真实 LAN 或公网启用此默认 helper，亦不要记录 Authorization 或密码。

下一阶段需采用严格限制源地址/传输的测试服务，并独立实现或审计具 URI、method、username、realm 绑定，CSPRNG nonce、有效期和 nonce-count 重放防护、并发限制以及常量时间摘要比较的认证，再用多种 SIP 客户端验证。Digest over UDP 不提供信令或 RTP 保密，LAN 实验也不能作为互联网安全方案。Diago 依然固定 v0.42.2。
