# Phase 1：USBFS Transport 与 ImmortalWrt 拔插验收

## 为什么修改

基线 `6975b07`/`0bc4c02` 的 `Handle.transfer` 从进入开始持有同一个 mutex，直到读成功或 context 结束才释放。每个 IN ioctl 虽有 100 ms 超时，循环却在锁内重试；常驻 Reader 在没有数据、没有 deadline 时，会锁住 Writer 和同样要取锁的 `Close`。旧实现因此不是 fd-close 竞态，而是通过长时间互斥避免了竞态、代价是可能无法继续通信或关闭。不能把 `Close` 改为直接关 fd：活动 ioctl 或正准备使用 fd 的线程可能还在执行，fd 数值也可能被 OS 复用。

## 新会话模型

- `internal/usbfsprobe/transport_linux.go` 提供 `USBFSTransport`，实现现有 `atcore.Transport` 的 `ReadContext`、`WriteContext`、`Close`；不改 tty、不接入 Broker/SMS/SIP。read gate 与 write gate 独立；每方向只准一个操作，整次 Write 的多段 OUT 不交错。各自 gate 允许 context 取消；没有每次 ioctl 启动的后台 goroutine。
- 短生命周期锁只保护 stop 状态和活动引用登记。`Close` 用 `sync.Once` 先置终止状态、唤醒 gate/重试等待者，再 `Wait`；后续 `begin` 即使竞争中抢到 gate，也无法越过同一把锁执行 `Add`。所有在途 ioctl 返回后才 Release 并关 fd；并发 `Close` 都等同一清理结果。物理设备已经消失时 Release 的 `ENODEV` 等视为 claim 已被内核清除。
- Bulk IN/OUT 各次 ioctl 最多申请 100 ms（更短的 context deadline 优先）。IN 空闲 timeout/ZLP 做可取消的 5 ms 等待后继续；OUT 不重试 timeout、短写或其他错误。同步 ioctl 的取消延迟受单次内核超时、驱动退出和调度影响；不是任何内核卡死下的硬实时保证，不会提前强关 fd 逃避等待。
- Linux `USBDEVFS_BULK` 超时时不返回部分读计数。IN 按描述符的一个 USB max packet 请求，完整 packet 不必等下一包，未交给调用者的后缀留在有界缓冲。读出的字节不是 AT 行或 URC 边界。`Probe` 仍跨包读完整 final，最多累积 4096 字节。
- `errors.Is` 可区分 `ErrTimeout`（包括 context deadline）、`context.Canceled`、`ErrDisconnected`、`ErrClaim`、`ErrEndpointStall`、`ErrTransfer` 和 `ErrClosed`，另有忙/权限/协议等分类。已尝试 OUT 后发生错误、短写或仅完成部分 chunk 时标 `ErrUnknownOutcome`，即使返回零字节也不重发。OUT 成功而读到 final 前掉线/超时时，独立 Probe 同样报告未知；通用 Transport 不判断 AT 命令结果，未来 Broker 需按事务阶段继承这条规则。
- `usbfs_linux.go` 通过 sysfs VID/PID、拓扑、当前 bus/dev 查找节点；校验 USB 配置边界、活跃配置、alt 0 和预期 Bulk 端点，复核枚举身份、节点及 sysfs 设备号。只使用 CLAIM/RELEASE/BULK；不操作 RNDIS 0/1、Diag 4，不切配置、不 reset、不解绑。生产 Manager 只 Claim 2；显式 `-at=3` 仅保留旧 Probe CLI，不在本验收范围内。复核会缩小扫描/open 竞态，但不保证抵抗其他管理员并发改变模组配置或极端设备号/节点复用；必须独占测试环境。
- `manager_linux.go` 独立监督会话。连接期间 Bulk 遇到 `ENODEV/ESHUTDOWN` 等即标旧 Transport 无效；会话回调结束后关闭旧 fd，轮询确认原枚举移除或改变，再按同一拓扑创建新实例。不把已失效的 fd 或 AT 帧迁移到新会话。`-watch` 每次只发一次 AT 后即关闭会话，随后由 sysfs 观察拔插；因此这个真机流程验证**释放后拔插、发现及再 Claim**，在途 Read/Write 的拔插竞态由模拟测试覆盖。

## 本轮验证

- 两个 Go 模块均执行 `GOWORK=off go test ./...`、`go test -race ./...`、`go vet ./...` 并通过。Diago 模块另以 `-count=1` 重跑普通和 race 全量；USBFS 专项 `go test -race -count=20 ./internal/usbfsprobe` 通过。每轮压力用 30 组 × 96 个并发读/写/关闭任务，检查每个 worker 返回、release 不与 ioctl 重叠、fd 已关；另验证 fake Claim/Release、分片、短写、取消、全包缓存、设备重编号和新会话。没有模拟 Linux 控制器或真实调制解调器。
- 脚本 `sh -n` 通过，宿主机 `usb-probe -help` 已验证独立入口和参数。`CGO_ENABLED=0 GOOS=linux GOARCH=arm64` 交叉构建通过。`file`: AArch64 static ELF；`ldd`: `not a dynamic executable`；`readelf`: 无 INTERP/动态段。本轮文件 `/tmp/usb4g-phase1.Unh5BX/usb4g-usb-probe-arm64`，SHA-256 `026042f40109d84ccb8669d3b95818b053ae46c9acae50694d9d5d31597562ef`（同一编译器和构建参数的本轮产物，不是通用 SHA）。旧 `/tmp/usb4g-usb-probe-arm64` 没有覆盖。
- 实现提交前未 SSH 到路由器、未 Claim 真机 USB。新版 Probe 的后续真机结果见文末操作方回报。

## 真机流程（仅在用户安排的窗口）

先确认管理连接不经待拔的 ML307A/RNDIS，业务允许中断且没有 tty、USBFS 或其他 AT owner；锁冲突或 `ErrClaim` 时停止，**不**杀进程、解绑或重试其他接口。不要拔其他设备。仅发送 `AT\r`，不拨号、不发送短信、不执行诊断或配置写入。

### 1. 本机构建、上传和仅查看描述符

```sh
cd /home/wubin/github/usb-4g-immortalwrt/experiments/diago-gateway
mkdir -p /tmp/usb4g-phase1-upload
p=/tmp/usb4g-phase1-upload/usb4g-usb-probe-arm64
GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
  go build -trimpath -buildvcs=false -ldflags='-s -w' -o "$p" ./cmd/usb-probe
file "$p"
ldd "$p"  # 静态二进制通常打印 not a dynamic executable 并返回非零
sha256sum "$p"
scp -O "$p" cmd/usb-probe/immortalwrt-check.sh root@172.22.22.1:/tmp/
ssh root@172.22.22.1 'chmod 700 /tmp/usb4g-usb-probe-arm64; sh /tmp/immortalwrt-check.sh inventory'
```

若路由器没有 legacy `scp`，可在维护窗口用 SSH 标准输入上传，无须安装组件：

```sh
ssh root@172.22.22.1 'umask 077; cat > /tmp/usb4g-usb-probe-arm64' < "$p"
ssh root@172.22.22.1 'umask 077; cat > /tmp/immortalwrt-check.sh' < cmd/usb-probe/immortalwrt-check.sh
ssh root@172.22.22.1 'chmod 700 /tmp/usb4g-usb-probe-arm64; sh /tmp/immortalwrt-check.sh inventory'
```

核对上传前后的 SHA、设备 `2ecc:3012`、拓扑 `1-1`、Interface 2 的 IN `81`、OUT `0a`。设备节点只观察，不写死。若只做单次探测而不拔插，可单独运行 `ssh root@172.22.22.1 'sh /tmp/immortalwrt-check.sh once'`。该旧模式的 raw/hex 可能包含非预期 URC，不要未经清理分享或提交输出。

### 2. 单实例拔插验收与日志

用本地 Bash 采集 watch 日志（只打印设备路径、阶段以及错误，不打印 raw PDU/URC）：

```bash
umask 077
set -o pipefail
ssh -t root@172.22.22.1 'sh /tmp/immortalwrt-check.sh watch' 2>&1 | tee "usbfs-watch-$(date -u +%Y%m%dT%H%M%SZ).log"
```

1. 等首次 `claimed interface=2 topology=1-1 path=/dev/bus/usb/...`、`AT OK`、`interface=2 session closed`。只有此后三行齐全才让操作者拔出；不要启动第二个 Probe。
2. 等 `disconnected topology=1-1 previous_path=...; waiting for re-enumeration` 后再插回原端口（轮询间隔 500 ms）。记录时间、旧节点、新节点；以重新发现为准，不要求具体设备号。若未出现断开事件，不将此次计为通过。
3. 等新的 `claimed interface=2 ...`、`AT OK`、`interface=2 session closed`；Ctrl+C 退出。保留上述序列、版本、SHA、时间和退出码作为验收记录。若出现 permission/busy/stall/timeout 或未知结果，保留 stderr、停止；不重试可能仍在执行的操作。必要时另取同一时间窗内的 `logread` USB 相关行，分享前剔除号码、序列号及无关服务敏感信息。

## 真机结果：操作方回报

操作方回报 ImmortalWrt 物理拔插验收通过：重新插入后第二次出现 `AT OK` 和 `session closed`。这确认了重插后再次 AT 通信及会话关闭，证据来源是操作方真机回报，不是本地模拟。

原始 watch 日志未随回报提供，未独立核对 `disconnected` 行、拔插前后节点、实际运行二进制 SHA 或时间；这些字段留作验收归档补充，不填入推测值。本结果不覆盖在途拔插、SMS、SIP 或音频。
