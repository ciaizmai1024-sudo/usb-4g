# 拨号后的 CLCC“暂时看不到通话”窗口（dial pending grace）

## 现场证据（两个真实窗口）

新加的脱敏错误详情给出了一条稳定链条：

```text
err="cellular state uncertain"
detail="active state unconfirmed: broker operation outcome uncertain
        broker rejected or failed request
        cell hangup not confirmed: broker operation outcome uncertain"
```

随后同一窗口里的每次拨号都是：

```text
err="media or call failure" detail="line unavailable"
```

也就是第一次拨号后线路被判为 uncertain 并上锁，后面的尝试全部被保护逻辑拒绝
（这是设计行为：不能证明上一通已释放就不能盲目重拨）。

## 根因

`ATD` 被接受后，网络还没把这一路通话登记进 `AT+CLCC`。旧规则里，
`call.status` 在拨号期间收到“空 CLCC 列表”或最终行不是 `OK`，立即置
`call_identity_uncertain`，于是整个呼叫被判不确定并锁线。10:49 那一通之所以
成功，是因为网络登记得快；这是一个竞态，不是概率幸运。

## 现在的行为

`atbroker.py`：

- 写入 `ATD` 时记录 `dial_at`
- `DIAL_PENDING_GRACE = 15.0` 秒：在这个界限内，`line==OK` 且 CLCC 为空
  只表示“还没登记”，回复带 `dial_pending: true`，**不**置不确定
- 超过界限仍为空 → 不确定，原因 `dial_status_empty`；最终行不是 OK →
  原因 `dial_status_final`
- 其它不确定来源也有原因码：`clcc_identity_rule`、`remote_end_while_owned`

`cell_broker.go`：

- `call.status` 回复带 `dial_pending` 时，`WaitActive` 在自己的截止时间前继续
  轮询；不带 `dial_pending` 的空列表仍然是确定性失败
- **不允许重拨**：grace 只是等待，不消耗新的拨号授权，也不放宽 lease

`broker_client.go`：

- 错误回复新增 `reason` 字段；客户端只接受
  `^[a-z][a-z0-9_]{0,39}$` 这样的机器可读原因码，broker 的自由文本仍然
  不会被信任（既有测试 `TestBrokerErrorDoesNotLeakUntrustedText` 保持有效）
- `modem.status` 新增 `uncertain_reason`，网关启动时记录一次

## 尚未证明

- 这些改动只在假 PTY/假 broker 测试里验证过；真实 ML307A 还需要一个窗口验证
  拨号后能够稳定进入 active 并且挂断可确认
- 期间树莓派出现欠压（`vcgencmd get_throttled = 0x50005`）并在 12:22 左右
  自行重启，AT 往返/USB 本身可能不稳；grace 不能替代供电问题的处理

## 测试

- `test_atbroker.py::test_fresh_dial_may_stay_invisible_in_clcc_for_a_bounded_grace`
  假 PTY：空 CLCC 在 grace 内返回 `dial_pending` 且不锁线；随后正常列出通话；
  把 `dial_at` 推到界限之外则报 `reason=dial_status_empty` 并锁线
- `cell_broker_test.go::TestBrokerCellWaitsForAFreshDialToAppear`
  第一次 `call.status` 带 `dial_pending` → `WaitActive` 继续等待并最终成功
- `cell_broker_test.go::TestBrokerCellStillFailsOnEmptyCallListWithoutPending`
  没有 `dial_pending` 的空列表仍是明确失败（不是不确定，也不是继续等待）
- `realtime_bridge_test.go`（新增）与增强的
  `TestGatewayBinaryWithPTYBroker`：媒体必须跟上 50 包/秒的真实节奏，
  避免再次出现“只收到 11 包也算通过”的弱断言
