# Phase 6B.1 原子性进度（未完成，不可启用）

审计起点 `77d2c8f`，工作树干净，保留 `sms_receive:true` 生产配置安全门禁；没有连接路由器、真实 SIM，也没有修改生产数据库。

## 已实现的局部修复

`RecordHistoryRawFenced` 在记录原始 PDU 的 SQLite 写事务开始处执行条件 `UPDATE inbound_sync SET epoch=epoch`：同时匹配 epoch、缺口、running 任务和任务 generation。此语句先取得 SQLite 写入权，后续原始记录、位置观察和检查点更新在同一事务中提交；条件不匹配时回滚。实验性补扫的原始记录路径使用此方法。原有非补扫历史导入路径不变。

这修复了已复现的“先推进 epoch、旧扫描随后写入原始记录”场景。新增 WAL 双连接测试先持有 epoch 更新事务，再让旧写入等待；更新提交后旧写入返回冲突，之前已提交的记录保留。原有 Fake Modem 故障测试改为断言旧 epoch 后续记录未保存。SQLite 写入串行化也保证反向顺序中已提交的原始记录不会因之后推进 epoch 被回滚；这不构成最终同步协议的完整证明。

## 未完成的阻断项

- 数据库尚未持久化 active generation、活动 scan ID、状态版本和完整进度；generation 发布与最终完成没有基于 SQLite 的统一事务协议。
- 解码后逻辑消息写入、标记解码、扫描初始化、WAL 恢复和已保存记录重放没有全部纳入同一 epoch/scan 约束；本次只保护补扫原始记录事务。
- 最终清除缺口仍存在 generation 检查与 SQLite 更新间的 TOCTOU；两种最终提交/新 generation 发布顺序未得到证明。
- BUSY/LOCKED、进程退出、长短信中途 epoch 变化、重复通知与所有指定组合未完成针对性验收。不可依据全量测试通过认定这些边界已满足。

本地两个 Go 模块全量测试、race、vet、JS 语法检查和 ARM64 静态编译通过；新增 WAL 两连接 epoch 竞争测试及 Fake Modem 测试通过。`usb4gd` ARM64 SHA-256 `94d32b538421c4a27f91afaed4ac5f8edcb499d3912faa71913bdae10baea2da`。Phase 6B.1 **未通过，不得进入 6B.2**。
