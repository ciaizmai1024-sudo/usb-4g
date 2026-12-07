# 通话 lease 与代际绑定(解决不可恢复的 CallUncertain)

## 之前的失败点

旧语义下,挂断后的 `AT+CLCC` 即使返回空列表,broker 也只回答
`idle unconfirmed; lease ack unavailable`:因为没有机制能证明"这条空闲答复是发给持有该通话的那一方、并且已经送达",所以通话永远停在 CallUncertain,`CallMachine` 又不允许 Uncertain→Idle,线路只能永久锁死。

## 现在的机制

1. **generation(代际)**:broker 启动时生成随机 nonce;真实设备模式下再绑定设备身份(`rdev` + USB 拓扑)。任何 `call.*` 响应都带 generation。Go 侧 `brokerCell` 第一次看到就记住,之后不一致立即锁死(`broker or device generation changed`)——broker 重启或模组重新枚举都会被识别,不会误用旧 lease。
2. **lease(通话租约)**:`ATD` 写出去且收到自身 `OK` 后,broker 生成随机 token,在 dial 响应里返回,并绑定发起连接所属进程(`SO_PEERCRED` pid + `/proc` starttime)。
3. **挂断必须出示 lease**:`call.hangup` 不带或带错 token → `call lease mismatch`,**不发送** `AT+CHUP`。归属不明的通话(`+CCWA`、外来 `+CRING`、CLCC 方向/模式/多方异常、多路通话、索引变化)仍拒绝挂断,绝不盲目 CHUP。
4. **释放需要三方条件**:`call.status` 只有在①出示正确 lease、②`AT+CLCC` 返回空闲且查询期间没有 URC、③没有 foreign/identity-uncertain 锁定 时才回复 `lease_released:true`;并且 broker **只有把该应答真正写出到该 socket 后**才清除 dial_started/hangup_confirming/lease(写失败或客户端断开 → 状态保持待定)。
5. **不持有 lease 也可读**:`call.status` 不带 lease 时仍返回当前 `calls`、`lease` token 与 generation,便于崩溃/重启后的核对(reconciliation),但不能消耗租约。
6. **自身 CHUP 期间的 NO CARRIER**:此前任何远端结束事件都会把通话标记为身份不明;现在若 broker 自己已写出 `AT+CHUP`(hangup_requested),同一事件按"我们这通电话的正常收尾"处理,不再误判为外来通话;其余情况仍照旧锁死。

## 结果与边界

- PTY 回环集成测试现在断言清理**已确认**:`CallMachine` 进入 `CallIdle`,而不是永久 `CallUncertain`。
- 仍不确定的情况:身份不明/外来通话、应答未送达、lease 不匹配、generation 变化、`AT+CMGS` 后缺最终 `OK` 造成的串口状态污染。这些仍按 fail-closed 处理。
- `CallUncertain → CallIdle` 的"已验证恢复"路径现在只由 lease 释放构成;没有 lease 的历史状态不会自动恢复。
- 真实设备模式:lease 与设备身份同源,但真实拨号仍未验证;窗口的 `read -t` 超时或 USB 掉线时,挂断确认可能无法建立——脚本会在退出时恢复短信服务,但不能证明蜂窝侧已断开。

测试:Python broker 套件 52×2(strict+compat harness)+ 预检/兼容单测,共 117 项通过;Go 全套(含真实二进制回环、PTY 集成)在 ARMv7 通过。
