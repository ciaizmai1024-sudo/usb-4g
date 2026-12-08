# 45 · 真机 CONNECT 应答导致线路秒断与 broker 锁死

日期:2026-12-09 · 分支:`refactor/go-core` · 影响:`atbroker.py`、`cell_broker.go`、`cmd/gateway`

## 现象

Ubuntu 局域网部署的 real-modem 网关(开放目的策略)上,用户连续两次报告:
- 23:57 一次:拨号后几乎立即挂断,之后所有呼叫都“秒挂断”。
- 00:05 一次:“呼叫 1s 不到挂了”。

网关日志:
```
call ended with error err="cellular state uncertain" detail="active state unconfirmed: broker operation outcome uncertain\nbroker rejected or failed request\ncell hangup not confirmed: ..."
broker line state connected=false failure_reason="unclassified modem response" lease_present=true
```
之后的呼叫得到 `line unavailable`(CallMachine 进入 uncertain 后没有恢复迁移),表现为秒挂。

## 根因(日志直接证据)

broker 的掩码行日志给出顺序:
```
BROKER DIAL SEND: ATDN;              # ATD<digits>; 分号确实到达模组
BROKER UNMODELLED LINE: CONNECT      # 模组用裸 CONNECT 应答该语音拨号
BROKER FAIL: unclassified modem response
BROKER ORPHAN FINAL: OK              # CONNECT 之后还来了一个重复 OK
BROKER FAIL: orphan modem final
```
即该次语音域 `ATD<number>;` 被模组以 **`CONNECT` + 重复 `OK`** 应答。旧实现把 `CONNECT`
当成未建模输出直接 fail-closed 停掉整个串口状态,broker 之后所有请求都返回
`serial state unavailable`,挂断也无法确认,线路永久锁死,必须重启服务。

厂商 AT 手册(`AT_Commands_Reference_Guide_4G_Series_V1.4.1` §4.3)说明:
- `ATD<number>;` 带分号才是语音呼叫(不带分号是 PPP)。
- 结果码配置相关章节列出 `CONNECT` / `CONNECT<text>` 作为拨号结果码,并且拨号音/忙音检测可被禁用。

所以 `CONNECT` 是合法结果码,不能被当作数据噪声。

## 本轮改动(已带测试)

broker(`atbroker.py`):
- `CONNECT`(裸)纳入结果码集合;在 `call.dial` 的 dial 阶段接受 `CONNECT` 作为“ATD 已接受”的最终码并发放 lease。
  **是否真有通话仍由后续 `AT+CLCC` 判定**,CONNECT 本身不作为通话存在或激活的证据。
- 容忍 CONNECT 之后**一个**、时间窗内的重复 `OK`(打日志 `POST-CONNECT OK`);再多一个裸 `OK` 仍是
  `orphan modem final` 致命。
- 若在 `call.status` 查询过程中出现 `CONNECT`:只作废该次查询,返回
  `call state changed during query` 且带机器可读 reason `call_progress_during_query`;
  不再把查询污染升级为身份不确定或停机。
- 掩码行日志:`DIAL SEND`、`DIAL ANSWERED WITH CONNECT`、`CONNECT DURING STATUS`、
  `POST-CONNECT OK`、`ORPHAN FINAL`、`UNMODELLED LINE`、`BAD CLCC`
  (数字全部替换为 `N`,不落号码/IMEI)。

Go 侧:
- `brokerCell.Dial` 接受 `final` 为 `OK` 或 `CONNECT`。
- `WaitActive` 对带 reason `call_progress_during_query` / `query_state_changed` 的查询作废做**有界重试**
  (最多 3 次),不会重拨、不把“查询被打断”解释成通话消失。
- 网关读到 broker 的 `failure_reason`(上一轮新增)后请求退出,交给 systemd 重启一套新的
  broker+网关并在启动时重做空闲确认;避免线路长期处于 `serial state unavailable`。

## 测试

- Python broker:`test_voice_dial_answered_with_connect_is_accepted`、
  `test_a_second_orphan_final_after_connect_is_still_fatal`、
  `test_connect_during_a_status_query_invalidates_only_that_query`。
- Go:`TestBrokerCellAcceptsConnectDialFinal`、`TestBrokerCellRetriesQueryDisturbedByCallProgress`、
  `TestBrokerCellBoundsQueryInvalidationRetries`、`TestStoppedBrokerSerialStateRequestsShutdown`。
- 全量:Go 单元/集成、`make verify-go vet-go test-go build-go test-workspace-go race-go`、
  Python 226 项、`tests/` 63 项、六种 Linux 架构交叉编译。

## 后续复现与服务可用性

用户后续报告“打电话没有反应,10010 客服也没接通”。当时 journal 证明网关并未进入 serving 状态:

- systemd 因 `Restart=always` 每 3 秒拉起新 broker/gateway,重启计数到 70。
- 每次都在 SIP bind 之前以 `gateway: cellular line is not idle: cell not idle` 退出,所以那段时间客户端没有可用的 SIP listener,也没有证据显示新 INVITE 到达或新的 ATD 发出。
- 已停止重启风暴并把 unit 改为 `Restart=no`;只读诊断 broker 的 `AT+CLCC` 返回 `final=OK,calls=[]`。未发送 ATD/ATA/CHUP;ModemManager 未更改。
- 确认 CLCC 空闲后手动启动服务:现为 `active`,UDP `172.22.22.131:5060` 正在监听,`broker_failure` 为空。若服务再次失败,systemd 不会自动循环重试,需要先查看原因再人工启动。

## 仍未证实

- 这两次失败通话里蜂窝侧**是否真的建立了语音通话**:broker 在 CLCC 查询前就停机,没有
  CLCC 证据,只有 `CONNECT`。修复后需要再拨一次才能确认(CLCC 是否列出通话、媒体是否可懂)。
- 为什么同一模组此前对 10010 的拨号只回 `OK`,而这两次回 `CONNECT`:号码/网络侧差异未查明,
  日志里号码已掩码,只知道长度与形状。
- 服务重启期间若蜂窝通话仍在进行,不会被自动挂断(broker 退出后无法再发 CHUP),这是既有
  “进程/USB 丢失”限制,仍未真机验证。
