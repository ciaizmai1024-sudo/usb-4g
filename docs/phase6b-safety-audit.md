# Phase 6B 同步安全审计（未通过）

审计基线 `a69da4d`，目标分支 `feature/immortalwrt-pure-go-gateway`。用户提供的 `fffbabd` 不是有效提交，按实际存在的 `ffbfabd` 至 `a69da4d` 审计。开始时工作树和暂存区干净。

## 生产接线

`gatewayapp/gateway.go` 根据 `sms_receive` 调用 `ConfigureStoredInbound` 并给生产 `smsweb.Web` 设置 `SetInboundSync`；`POST /api/v1/sms/reconcile` 在普通认证、CSRF、确认和限速后调用 Broker。不是仅测试模式的路由。HTTPS 由既有 `usb4g-https` 代理提供。SSE 会反映状态变化，但当前没有服务端扫描进度或持久任务结果；请求同步等待完成，浏览器关闭后任务可以继续，但客户端不能可靠查询结果。

## 阻断项

1. 审计时 `history.go` 在扫描中使用独立后台 context 执行原始记录保存、解码后消息写入与标记，这些写入没有在各自 SQLite 事务内验证 epoch。后续已局部修复补扫原始记录写入，测试改为 `TestEpochChangeRejectsStaleRawWrite`；解码等其他写入仍未完成约束，详见 [6B.1 进度](phase6b1-atomicity-progress.md)。
2. `inbound_reconcile.go` 队列屏障先调用 `ReadyGeneration` 再调用 `CompleteInboundScan`，存在检查和 SQLite 提交之间的并发窗口。SQLite 比较 epoch 不能单独证明 generation 仍然有效。需要设计能够串行化 generation 失效和最终提交的协议，并覆盖断开/重连与旧任务恢复。
3. 逐条持久化、扫描开始和最终完成需要统一的 generation+epoch 约束；数据库恢复、已保存原始 PDU 的安全续处理和同槽复用的去重语义也需在这一模型下重新验收。
4. 需提供可查询的运行进度、明确的完成/失败结果及 SSE 通知，并证明重复请求和浏览器关闭不造成第二次扫描。

为避免意外启用未完成代码，配置校验暂时拒绝 `sms_receive:true`；不改变已经部署的程序或生产配置。假模组和内部测试仍可直接构造实验 Hub。此门禁不是上述竞态的修复。

## 本轮离线验证

两个 Go 模块全量测试、全量 race、vet，JavaScript 语法，以及 Linux ARM64 静态 `usb4gd` 编译均通过。既有 Fake Modem、SQLite 崩溃/重放及 Web 授权测试在全量测试中执行，但**不证明用户要求的全部故障组合**；例如 epoch 中途变化反而已确认存在缺陷。ARM64 构建 SHA-256：`57aceca6e870f19fb6e404ee158ce62470896f0a3f75ab964ae4c8b86e71a1a6`。未运行 GitHub Actions、未操作路由器、未读取或删除 SIM、未发送短信、未拨号、未迁移生产数据库。

Phase 6B **未完成，不可部署或开启真实接收**。下一步应先完成原子状态模型及失败注入，而不是以测试通过代替并发安全证明。
