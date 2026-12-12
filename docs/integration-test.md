# Phase 1C 集成验收记录

基线工作区 `/home/wubin/github/usb-4g-immortalwrt`，分支 `feature/immortalwrt-pure-go-gateway`，从 `4b95371` 开始。USBFS 源码和独立 Probe 未修改；保留 `6975b07`、`0bc4c02`、`a2f2949`。没有连接路由器或修改原工作区、生产服务和设备。此前独立 Probe 的拔插是操作方报告，不构成统一网关真机验收。

## 复用与新增

复用 `internal/atcore`、`atbroker.Controller` / LeaseBook、`serialport`、`usbfsprobe.Manager`、Go SMS PDU/ATModem、Diago v0.42.2、Digest 认证、Registrar、呼叫协调和 PCMU 适配器。新增 `cmd/usb4gd`、进程内 BrokerClient 适配、按代次调度/内存 SMS 状态、Fake Modem、Linux 后端接线和本地健康接口。没有移动 Go 模块或移除实验代码；旧 Ubuntu 实验由原有回归覆盖，未重新执行真机拨号。

## 实测矩阵（Linux x86_64 研发机）

| 范围 | 测试与结果 |
| --- | --- |
| AT 帧 A–E、T | `internal/atcore`：分包/粘包、URC 续行、提示符、不让残留终结越界、未消费 URC 队列溢出主动失效；通过。 |
| 短信与电话共存 F–J、S | `internal/atbroker`：`+CMGS` 缺 final 保留引用/unknown，来电贯穿 SMS、通话中 CMTI 读取、优先级、队列饱和拒绝、在队列取消未写 ATD、丢失 ATD 响应不重试、回执逐段匹配；通过。 |
| 传输/代际 K–P | `internal/usbfsprobe/TestUnifiedBrokerUSBFSLostSubmissionAndReenumeration`：真实 USBFS Transport 代码 + fake ioctl，模拟 idle timeout、提交中断、重新枚举、新 fd/AT/CLCC、旧请求拒绝，无自动重放。另有既有 USBFS 并发关闭和 fd 测试；`TestUnifiedHubWithSerialPTY` 验证同一 Hub 经 tty、租约和释放。未在真实 USB 控制器上测在途拔出。 |
| SIP Q/R、媒体 | `internal/gatewayapp/TestUnifiedGatewayDigestInviteRTPAndSMS`：真实本机 UDP，匿名 INVITE 被拒、Digest 呼叫、双向 PCMU、第二 SIP 客户端 486、通话中通过 HTTP 提交模拟 SMS、BYE 后租约释放。原 Diago CANCEL/fake cell、REGISTER、PTTY/IPC、独立 sipgo 回声回归保留；新增统一队列取消测试不等于完整网络 CANCEL/蜂窝状态竞争覆盖。 |
| 退出与资源 U | 关键用例反复关闭并等待 goroutine、fake ioctl Release/FD 关闭、USBFS 既有压力测试；本机统一二进制 SIGTERM 退出码 0。未执行数小时资源 soak 或路由器 RSS 验收。 |

两个 Go 模块分别执行 `GOWORK=off go test -count=1 ./...`、`GOWORK=off go test -race -count=1 ./...` 和 `GOWORK=off go vet ./...`，均通过。关键竞态测试重复 20 次通过：

```sh
cd experiments/diago-gateway
GOWORK=off go test -race -count=20 \
  -run 'TestUnified|TestDelivery|TestEngineURCOverflow|TestEngineCoalesced|TestDiagoCancelDuringFakeCellSetup' \
  ./internal/atcore ./internal/atbroker ./internal/usbfsprobe ./internal/gatewayapp .
```

Python 离线回归 63（根）+ 229（Diago Broker/预检/兼容）+ 8（SIP scheduler），共 300 项通过。单独运行本机编译的 `usb4gd-host`，`/status` 返回 `mock connected`，HTTP 提交中文模拟短信得到 `submitted`，SIGTERM 正常退出。没有运行真实 SIM 读、写、删除、真实拨号或音频脚本。

## ARM64 构建

```sh
cd experiments/diago-gateway
GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
  go build -trimpath -buildvcs=false -ldflags='-s -w' -o usb4gd-linux-arm64 ./cmd/usb4gd
file usb4gd-linux-arm64
readelf -l usb4gd-linux-arm64
readelf -d usb4gd-linux-arm64
sha256sum usb4gd-linux-arm64
```

本轮产物：`/tmp/usb4g-phase1c.THwsxD/usb4gd-linux-arm64`，9,502,880 bytes，SHA-256 `347d4285f52408d50b837ed9907961b5a6d67981ca3cf0ec56d02e459de3dea4`。`file/readelf` 确认 ELF64 AArch64 静态、无 INTERP、无动态段。编译目标是实际 `cmd/usb4gd`，不是重命名 Probe 或旧实验 Gateway；运行架构无 libusb / Python / .NET / Node.js。未上传或运行 ARM64 产物。

## 本地启动 mock

```sh
cd experiments/diago-gateway
install -d -m 700 /tmp/usb4gd-mock
(umask 077; openssl rand -hex 24 > /tmp/usb4gd-mock/password)
install -m 600 cmd/usb4gd/mock.example.json /tmp/usb4gd-mock/config.json
GOWORK=off go run ./cmd/usb4gd -config /tmp/usb4gd-mock/config.json
```

另开一个终端：

```sh
curl --fail http://127.0.0.1:8898/status
curl --fail -H 'Content-Type: application/json' \
  --data '{"number":"10001","text":"模拟短信"}' http://127.0.0.1:8898/mock/sms
curl --fail 'http://127.0.0.1:8898/mock/sms?id=1'
```

SIP mock 只监听 loopback，示例为 UDP 5064，账号 `mockphone`、号码授权 `10001`，密码来自临时文件。不要将此凭证用于实际部署。`/mock/sms` 不存在于硬件模式。`serial` 使用 `device.serial_path` / `device.baud`，`usbfs` 可以设置 `device.usb_topology`，两者均 monitor-only，当前无需在路由器上操作。切换模式要在单独的 0600 配置中完成，不能让同一模组被两套服务同时打开。

## 下一次真机维护窗口（须另行授权）

1. 保证 SSH 不经待测 RNDIS；查明现有 AT owner，不能绕开它。不替换或重启现有业务。核对 ARM64 SHA，先在无设备时启动 monitor-only，观察健康和安全退出。
2. 由操作方安排 USBFS Interface 2 设备连接、状态核对、拔插，记录 `connected`、`disconnected`、`reconnected` 与 generation；核对 AT/CLCC 和 RNDIS 未受其他操作影响。保存脱敏原始时间、旧/新设备节点及 SHA。另在 Linux tty 路径执行等价核对。
3. 配置策略与固件兼容经评审后，再单独授权测试真实短信和呼叫。先验证短信提交/回执与运营商账单及 SIM 持久化规则，再验证真实通话租约、CANCEL/BYE 和并存；媒体后端尚未开放，不用 RTP 回环结果替代蜂窝音频验收。任何不确定发送或拨号结果均先核对而不重放。
