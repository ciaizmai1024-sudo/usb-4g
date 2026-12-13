# Phase 4B — USBFS Mobile Diag（离线实现）

基线 `38398d8`，`feature/immortalwrt-pure-go-gateway`。未改 Ubuntu 工作区。Phase 4B 没有部署、没有访问真实 Interface 4、没有发送诊断或 AT 命令。

## 传输接线

- Interface 2 继续由现有 `OpenAT` / Manager / Hub 使用；Interface 3 仍仅可独立探测。`OpenAT` 拒绝 4，`Probe` 也拒绝在 4 上写 AT。
- `usbfsprobe.openDiagnostic` 是包内、**未接生产入口**的从属 claim 脚手架。仅接受已经验证的 Interface 2 owner；使用 `F_DUPFD_CLOEXEC` 共享同一 usbfs open file description 和现有设备 flock，而非另开设备抢锁。重新核对设备节点、bConfigurationValue、枚举及 alt 0；Interface 4 仅接受 Bulk IN `0x82`、OUT `0x0B`、512 字节包。不切换配置、不解绑驱动、不 reset。
- 两个 transport 各自有读/写 gate、超时、缓冲和停止状态；不把诊断数据送入 AT 引擎。复用现有有限 ioctl 和无重试的短写/失败 OUT 规则。父实例停止会取消子实例，父 Close 先释放 4 再释放 2。子负载不占用 AT 调度器，但实际 USB 总线竞争和 ioctl 并发仍须真机核验。
- 子实例绑定 **该 AT transport 的 USB 枚举生命周期**，而非独立热插拔 manager；新枚举使用新 owner，旧 child 不迁移。本离线版本每枚举最多建立一个成功的诊断 claim；后续要支持多会话，需明确何时允许干净释放后重开，以及 Broker generation 的授权校验。本阶段没有生产接线、诊断命令入口或真实语音开关。

## 自动化验证

`TestDiagnosticSharesEnumerationAndDecodesFragmentedMedia`：假 ioctl 两条记录跨多个 USB 包，且小读缓冲反复分割；现有 Decoder/Extractor 恢复两条记录。双向假传输检查端点分离、拒绝 AT Probe、重复 claim、子先父后 release。`TestDiagnosticTimeoutDisconnectAndReplacement`：验证拒绝不符包长，IN 截止、OUT 结果未知、不把老枚举重新 claim、物理断开映射为 ENODEV 后终止子会话、新枚举可独立建立。专项 race 重复 20 次通过。

两 Go 模块 `go test ./...`、`go test -race ./...`、`go vet ./...` 通过。`usb4gd-linux-arm64` 位于 `/tmp/usb4g-phase4b.Shhsl0/usb4gd-linux-arm64`，CGO 禁用，`file`、`readelf`、`ldd` 证实静态，无动态段或解释器。SHA-256 `9e234e6dcd091477df873f7cb6153503b603decd62d915c8386f074499f6c3e9`。此产物仍为真实设备监控模式，不包含可调用的 USBFS 媒体入口。

## 下一步最小真机方案（待授权，未执行）

1. 先在不领占接口、不写设备的情况下核查接头、描述符、内核占用及当前同代次固件缓存。准备可回到只 Claim 2 的已核验旧二进制，保持正式数据库和服务配置不动。
2. 若单独授权，仅在维修窗口用有界 fixture 验证同枚举 2/4 能否同时 claim/release。**第一轮不发 OUT、不调用旧 tty 的诊断握手、不拨号、不启动语音。** 只记录 claim/release 结果、时延、是否影响现有 Broker、FD 和代次；空读不能证明不支持音频。争用、超时、代次变化或 AT 退化即终止，不重试，不解绑驱动。
3. 只有在厂商/可复核证据明确了命令副作用，并有单独授权的情况下，才计划后续媒体验证。验证必须分别证明真实蜂窝双向可懂度、音频方向、语音与 IVR 帧格式、挂断收尾或安全锁定、无自动重拨，以及资源表现。此处不授权 RAM/NV/固件改写，也不授权测试真实电话。
