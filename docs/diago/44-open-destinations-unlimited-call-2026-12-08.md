# 44 · 开放目的与不限时通话策略(可信局域网)

日期:2026-12-08 · 分支:`refactor/go-core` · 影响模块:`internal/config`、`call_coordinator.go`、
`call_state.go`、`cmd/gateway`、`atbroker.py`

## 动机

开发机上的真实呼出被两道默认安全限制卡住:网关进程只允许一个固定号码、单次通话上限 15 秒。
用户要求在当前可信局域网内不限号码、不限通话时长,因此把这两项做成显式策略,而不是删掉边界。

## 策略定义

网关侧(`cmd/gateway` + `internal/config`):

- `call.authorized_number` 为空字符串 = **开放目的策略**:任何可拨号码(沿用
  `^\+?[0-9]{3,15}$`)都可呼叫,同一进程内可重复呼叫。启动时打 WARN,状态端点新增
  `open_destinations`。
- `call.max_duration_seconds` 为 0 = **网关侧不设通话时限**:通话由 SIP 侧或蜂窝侧结束,
  `CallMachine` 不再设置 deadline,网关也不再加 context 超时。
- 固定号码模式仍保留双重确认:`-allow-real-dial` 必须配对的 `-oneshot-number`;
  开放模式下没有可复述的号码,`-allow-real-dial` 本身就是确认,并且必须由 broker 的
  `--allow-any-number` 配合,否则 broker 会直接拒绝拨号。

broker 侧(`atbroker.py`,真正的拨号边界):

- `--allow-any-number`:开放目的策略。号码仍需通过同样的数字校验;`call.dial` 前仍先
  `AT+CLCC` 确认空闲;同一时刻只允许一个在途拨号;线路已有通话时第二次 `call.dial`
  得到 `call not confirmed idle`。默认(不给该参数)仍是一次性固定号码。
- `--call-max-seconds`(1..7200,默认 60):broker 对“卡住的 owner”的硬性看门狗。
  网关不限制通话时长,但 broker 仍会在超时后自行 CHUP,避免线路被永久占住。
  部署值:3600 秒。

## 未改动的边界

- Digest 认证、`sip.lan_cidrs` 源地址限制、单线路锁、拨号前空闲确认、lease 绑定、
  挂断后空闲确认(fail-closed)、自动重拨仍然关闭。
- 不可拨的目的(空、字母、`10010;ATD9` 等)在到达调制解调器之前就被拒绝。
- 入呼仍需要 `-allow-real-incoming`;本次未改动呼入路径。

## 测试证据

- Go 单元:`TestOpenDestinationsAndUnlimitedCallDuration`(config)、
  `TestCoordinatorOpenPolicyAllowsRepeatedDestinations`、
  `TestCoordinatorUnlimitedCallHasNoDeadline`、`TestDialAllowedMatrix`(固定与开放两种)、
  `TestOpenPolicyRejectsNonDialableDestination`。
- Go PTY 集成:`TestBrokerCellOpenDestinationPolicyWithActualPTYHarness` 用真实 Python broker
  (`--allow-any-number --call-max-seconds 3600`)在一进程内先拨 10086 再拨 10010,两次都完成
  ATD→lease→CHUP→空闲确认并回到 idle;不可拨号码被拒绝且不触碰 modem。**仅模拟。**
- Python broker:`OpenDestinationTest`(连续两通不同号码、线路占用时拒绝第二通、号码校验、
  不给 `--allow-any-number` 时真机模式仍要求固定号码、`call_max_seconds` 边界)。
- 全量回归通过:`make verify-go vet-go test-go build-go test-workspace-go race-go`;
  `test_atbroker/test_real_preflight/test_at_compatibility` 共 202+ 项、仓库 `tests/` 63 项。

## 真机观察(同日,与策略改动分开记录)

在 Ubuntu 开发机上部署的 real-modem 网关(局域网 `172.22.22.0/24`,SIP 客户端经 Digest 注册)：

- 一次 10010 呼出:蜂窝侧建立通话,SIP 客户端注册成功,媒体计数非零
  (`last_call` 13.3 s,`rtp_in=248`、`rtp_out=664`;会话级 `rtp_rx=661`、`rtp_tx=664`)。
  操作者反馈**能清楚听到对方**,这是本项目第一次由人确认的可懂语音(确认的是
  modem→SIP 方向)。通话在 15 秒上限处被网关结束(`err=timeout`),随后线路空闲确认通过。
- 之前一次 18811939349 受控呼出:SIP 客户端未得到应答、RTP 计数为 0,事后 `call.status`
  返回空 CLCC。无法确认蜂窝侧是否接通,**不能**当作通话或音频证据。
- 观察项(未调查):SIP 电话在同一 RTP 端口发送 RTCP,网关持续记录
  `RTCP Unmarshal error`;会话级收包 661 与 AudioBridge 实际读取 248 存在差值,
  需要后续区分 RTCP/DTX/静音抑制与真实丢帧。

## 尚未验证

- **不限时通话的真机行为**:开放目的与 0 时限在真机上刚部署,长通话(超过旧 15 秒、
  接近 broker 3600 秒看门狗)尚未实测。
- 蜂窝侧先挂断时网关的收敛行为仍只有模拟证据;长通话中该路径未做真机验证。
- USB 掉线后的恢复、SMS 与通话并发、开机后 `ModemManager` 抢占串口,均未验证。
