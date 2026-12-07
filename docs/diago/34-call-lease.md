# 通话 lease 与代际绑定（实验草稿，未解决不确定性）

## 之前的失败点

旧语义下,挂断后的 `AT+CLCC` 即使返回空列表,broker 也只回答
`idle unconfirmed; lease ack unavailable`:因为没有机制能证明"这条空闲答复是发给持有该通话的那一方、并且已经送达",所以通话永远停在 CallUncertain,`CallMachine` 又不允许 Uncertain→Idle,线路只能永久锁死。

## 现在的机制

1. **generation(代际)**:broker 启动时生成随机 nonce;真实设备模式下再绑定设备身份(`rdev` + USB 拓扑)。任何 `call.*` 响应都带 generation。Go 侧 `brokerCell` 第一次看到就记住,之后不一致立即锁死(`broker or device generation changed`)——broker 重启或模组重新枚举都会被识别,不会误用旧 lease。
2. **lease(通话租约)**:`ATD` 写出去且收到自身 `OK` 后,broker 生成随机 token,在 dial 响应里返回,并绑定发起连接所属进程(`SO_PEERCRED` pid + `/proc` starttime)。
3. **挂断必须出示 lease**:`call.hangup` 不带或带错 token → `call lease mismatch`,**不发送** `AT+CHUP`。归属不明的通话(`+CCWA`、外来 `+CRING`、CLCC 方向/模式/多方异常、多路通话、索引变化)仍拒绝挂断,绝不盲目 CHUP。
4. **实验性释放条件**：要求正确 lease、空闲 CLCC 和无冲突事件；broker 在 socket `send` 完成后清除 lease。**这只证明内核接受了字节，不证明客户端收到或处理答复**，因此不能作为可靠的端到端释放或重拨证明。
5. **不持有 lease 也可读**:`call.status` 不带 lease 时仍返回当前 `calls`、`lease` token 与 generation,便于崩溃/重启后的核对(reconciliation),但不能消耗租约。
6. **自身 CHUP 期间的 NO CARRIER**:此前任何远端结束事件都会把通话标记为身份不明;现在若 broker 自己已写出 `AT+CHUP`(hangup_requested),同一事件按"我们这通电话的正常收尾"处理,不再误判为外来通话;其余情况仍照旧锁死。

## 结果与边界

- PTY 回环集成测试现在断言清理**已确认**:`CallMachine` 进入 `CallIdle`,而不是永久 `CallUncertain`。
- 仍不确定的情况:身份不明/外来通话、应答未送达、lease 不匹配、generation 变化、`AT+CMGS` 后缺最终 `OK` 造成的串口状态污染。这些仍按 fail-closed 处理。
- `CallUncertain → CallIdle` 没有经验证的恢复路径；实验 lease 不能证明客户端确认，也不能证明通话索引未被复用。
- 曾真实拨出 10010：蜂窝 CLCC 显示接通，而 SIP 侧失败；随后人工独占串口挂断并查得空闲。根因未确定，不能证明 lease 正确。USB 掉线或脚本退出时，挂断和服务恢复仍可能无法确认。

测试:Python broker 套件 52×2(strict+compat harness)+ 预检/兼容单测,共 117 项通过;Go 全套(含真实二进制回环、PTY 集成)在 ARMv7 通过。
