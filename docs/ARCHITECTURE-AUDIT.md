# 架构审计与 Go 重构执行记录

审计基线：2026-12-08。范围为当前 feature 分支源码、README/PROJECT-SUMMARY/STATUS-MATRIX、`docs/diago/`、CI、上一轮本机离线测试和 Ubuntu 一次真实呼出日志。不是第三方依赖、固件、短信数据库或完整安全审计。

## 1. Git 与可恢复性

- 开发分支：`refactor/go-core`（从 `feature/diago-gateway` 的 `2bf0e60` 建立）。
- 原分支 `feature/diago-gateway` 保持原样；此前有两个本地提交未推送：`bc94702`、`2bf0e60`。未强推、未重置。
- 本地标签 `hw/ubuntu-dial-2026-12-08` 指向真实呼出测试使用的代码提交 `2bf0e60`。标签未推送。
- 工作区中发现未跟踪 `ML307A.rar`。它是用户提供的资料，不读取进版本控制、不移动、不删除、不加入提交。
- 真实呼出受限日志保存在 `/tmp/usb4g-call-window-20261208/session.log`，0600，不入 Git。已在 `docs/diago/38-ubuntu-real-call-2026-12-08.md` 保存不含拨号号码的摘要。

## 2. 当前代码组件和责任边界

| 组件 | 已有功能/证据 | 不应误称/主要缺口 |
|---|---|---|
| `experiments/diago-gateway` | 主 Go SIP 实验；固定 Diago v0.42.2；echo/mock/real 命令、Digest、呼出协调、Broker client、PCMU 音频桥、PTY/SIP/RTP 回环。2026-12-08 有 LAN-only 内存 Registrar 与 broker-owned incoming `ATA`/`CHUP` 与 CLCC lease；真实呼出证据代码版本仍为 `2bf0e60`。 | 不是生产网关；Registrar 没有持久化/NAT 路由；incoming event 已接入首个 LAN Contact INVITE 与媒体桥（仅 PTY/loopback）；real-mode 私有音频恢复/持续双工未验收；real broker 服务端仍为 Python。详见 `docs/diago/39`、`docs/diago/41` 和 `docs/diago/43`。 |
| `experiments/sip-gateway` | 独立旧 sipgo v1.7.5 模块；老 echo/PCMU、鉴权与状态/桥模拟测试；8 个 Python scheduler 测试和 Go 套件保留回归。 | README 明确为模拟回声，不连接真实 modem；不能与 Diago 主线同时作为正式 SIP 服务。Go 版本要求 1.27.4；现 CI 未测试此目录（本轮补入 CI）。 |
| `experiments/diago-gateway/atbroker.py` | PTY 测试和显式 `--real-device` 硬件模式；设备字符检查、flock、generation、呼叫 lease；Go client 可读取快照并请求 event-bound `call.answer`/`call.reject`，broker 核验 CLCC 与结果。 | 不是统一的生产 SMS Broker；answer/reject 已有 PTY 路由；硬件操作需显式 opt-in 且尚未验证；SMS/CMGS 多行同步边界仍 fail-closed；并发 SMS、USB 重连及跨进程恢复不完整。不能替代 SMSATBOX。 |
| `usb4g/` Python 包 | AT、短信文本/PDU、GSM 7-bit/UCS-2、UDH 长短信、状态报告与 CLI；63 个离线测试。 | 当前实际短信 API 仍是 Python；在 Go 黄金向量和等价测试通过前不能替换或删掉。 |
| `deploy/smsatbox-serial-bridge.py` | SMSATBOX 单 owner 桥、阻止 `AT+CMGD` 的保护，原部署/参考实现。 | 不等同于 Go broker，不能让多个进程绕过唯一串口 owner。 |
| `internal/smspubvoice`（Diago 模块内） | 固定上游、附 AGPL-3.0 和来源，私有 ML307A 诊断接口适配，fake tests 通过；此次真实通话打开硬件路径。 | 诊断握手及采样配置会写运行时 RAM，不是稳定 USB Audio ABI；真实双工、声道语义、断连恢复和各发行版未完成验证。 |
| `internal/modemdevice` / `cmd/modemscan` | 本轮已提交的 Linux 只读 sysfs USB/tty 枚举；其他平台明确返回 unsupported；测试覆盖 mock sysfs。 | 不发送 uevent、不做热插拔恢复、不识别哪个 tty 一定是 AT、不管理 ModemManager、不自动打开设备。 |

## 3. 两套 SIP 的选择

**首选 `diago-gateway` 作为主 SIP runtime**：它已有 Diago DialogMedia 适配、真实呼出接线、固件核对、受控音频打开、call lease 和此次真实呼出证据。旧 `sip-gateway` 作为行为/协议回归参考，逐项提取有价值的测试与约束，不整目录复制。此决定不表示 Diago 对全部 RFC 完整实现，也不立即升级 sipgo/Diago 依赖。

重要依赖差异：Diago module 当前 `go 1.24.0`、Diago v0.42.2、sipgo v1.7.2；旧 SIP module `go 1.27.4`、sipgo v1.7.5。合并模块会强制统一版本并可能改变运行行为；在审计 API、模块依赖并建立回归前，不应粗暴删除嵌套 go.mod 或改变依赖版本。

## 4. 真实呼出证据分级

Ubuntu 一次真实窗口完整记录见 `docs/diago/38-ubuntu-real-call-2026-12-08.md`：

- 确认 SSH 路由在独立 `enp7s0`；ModemManager 在窗口中临时停止且仍 enabled；AT owner 清理后由 Python real-device broker 独占。
- Go Gateway 的只读启动检查成功，固件匹配。
- Digest UAC 的 INVITE 被接受，呼叫应答；用本地合成 1 kHz 音调发送、未录音。
- SIP/RTP 和 AudioBridge 两向计数非零；15 秒总预算导致 Gateway timeout、媒体约 7.8 秒。
- Broker 事后 CLCC `final=OK,calls=[]`，确认线路空闲；无重拨、无短信操作、无 USB 断连。

结论：是 `HW` 单次呼叫建立、双向媒体帧及挂断核验；不是语音可懂度/稳定全双工 `E2E`。本次测试后按用户指示 ModemManager 保持 inactive/enabled，当前资料只证明测试前其报告 3GPP home 注册；没有在服务停止后重新读注册态。

## 5. 测试基线与 CI

- Python：root SMS 63 项、Diago broker/preflight/compatibility 178 项、旧 scheduler 8 项，通过。
- Go 1.24.0：Diago 模块 `go mod verify`、`go vet ./...`、全测通过。旧 sip module 明确要求 Go >=1.27.4，不能在 Go 1.24 下运行；不是测试失败，CI 应单独用 1.27.4 测。
- Go 1.27.4：Diago 全测、`go vet`、`go test -race ./...` 通过；旧 SIP module `go mod verify`、`go vet`、Go tests 通过。
- CGO=0 Linux build：amd64、arm64、armv7、armv6、mipsle、riscv64 通过。
- GitHub run `48016116811` 在基线 `b18b4df`：Go 1.24 因过长 JSON subtest 名使 Unix socket 临时路径无效；短索引修复在 `bc94702`，Go 1.24 本地回归通过。原 workflow 漏测旧 `sip-gateway`，本轮 P0 补 job。

## 6. 当前正式化缺口

1. Go 运行时还分散在两个 module；没有仓库根级统一模块/依赖治理。
2. 业务职责依赖 sysfs/serial/syscall 的边界未清楚分层；tty scanner 仅枚举，不监控热插拔。
3. 一个串口存在两个所有权管理方式：SMSATBOX 独占桥与实验 Python real broker；没有 ModemManager D-Bus/占用检测的统一策略。不得强制争用；“ModemManager 常停”不是方案。
4. 仅呼出尝试真实硬件；新 Registrar 为已认证的内存原型，重启丢失且 Contact/NAT 路由未接通；broker 的 incoming answer/lease 仅经 PTY 仿真，尚无 SIP Contact 路由或硬件呼入证据。
5. 通话截止导致媒体 context timeout；尽管线路 CLCC 最终空闲，SIP BYE、呼叫预算和 cleanup 语义需要拆分。无失败恢复和状态持久化。
6. RTP 数量不是音频质量：缺远端听感/电平、capture channel mapping、时延/丢包/jitter 长稳证据。
7. SMS 没有 Go 生产实现；CMGS final 不确定仍不能安全穿插通话。
8. CI 仅 Linux 和指定架构；OpenWrt/ImmortalWrt/Alpine/Fedora、serial drivers、procd/OpenRC 包装均未测。
9. 当前 Ubuntu 测试结束后 ModemManager 按用户明确要求仍 inactive、enabled；不要自行恢复/停止、不要暗示服务已恢复。

## 7. 有序任务拆分与当前执行

### P0（本轮）

1. 建立不可覆盖的本地硬件证据标签；已完成：`hw/ubuntu-dial-2026-12-08`。
2. 保护原工作分支，不在其上做重构；已完成：创建 `refactor/go-core`，原分支不变。
3. 固定真实呼出结果及限制；已完成：更新 README、PROJECT-SUMMARY、STATUS-MATRIX，新增第 38 篇记录。
4. 回归 Go 1.24/1.27、Python、race、vet、目标架构；已完成并记录结果。
5. 把旧 SIP 模块纳入 CI；本轮增加独立 Go 1.27.4 workflow job。Go CI 精确 pin 1.27.4；cross matrix 增补 amd64/mipsle/riscv64，并保留 armv6/v7/arm64。
6. Go 1.27.4、race、六目标交叉构建及 Python 基线已在本机复跑；原 Go 1.24 matrix 通过 `GOWORK=off` 保持独立最低版本测试。

### P1（正在执行，按兼容风险分解）

1. 构建统一入口第一步已完成：根 `go.work` 登记两模块，根 `Makefile` 提供 module-isolated verify/vet/test/build/race 入口及显式 `test-workspace-go`。当前仍是两个 module；联合 workspace MVS 会把 Diago 模块的 sipgo 从 v1.7.2 提升到 v1.7.5。基线 target 与 CI 使用 `GOWORK=off` 保留真实拨号版本；联合图只作为额外兼容测试，不作为硬件部署构建。
2. 配置：P1.2 已把 Diago gateway 的 strict JSON/schema/权限/策略校验移入 `internal/config`，原 CLI 经薄适配保持字段/行为兼容；另修复二个合法 JSON 文档可尾随拼接而被接受的问题并加回归。尚未迁到仓库根模块或复用到 SMS/旧 SIP。
3. 日志/错误：后续统一 slog、脱敏和稳定错误类别；号码、凭据、设备序列号及原始短信不得进入普通日志。
4. 生命周期：统一 context cancel、串口/USB/audio close 顺序、broker owner、shutdown deadline；以 fake/PTy 验证。
5. 每一步提交后运行全 Python 参考回归、两套 Go 测试、vet/race/cross；P1 生命周期/错误边界仍在进行，Registrar 与 incoming PTY/loopback 主线已落地；接下来完善多 Contact/NAT/取消策略并保持硬件证据缺口明确。

P1.1 验证：根目录 `make verify-go vet-go test-go build-go` 与 `make test-workspace-go` 全通过；Go 1.24 在 `GOWORK=off` 下 Diago 全套测试通过。

P1.2 验证：`internal/config` 新增 strict parse/permission/policy/default 回归；gateway 原有配置测试继续通过。所有配置文件仍只读，不覆盖系统配置。单一根 `go.mod`、跨服务共用 config、日志/errors/lifecycle 尚未完成。

### 后续 P2–P8

- P2：补足 Registrar 持久化、NAT/Path/refresh 决策，并继续细化呼出状态机；当前内存 REGISTER 原型不是生产就绪。
- P3：完善 SIP 多 Contact/NAT 路由、INVITE 取消/超时与媒体清理；新增真机 incoming 操作前仍需用户明确授权，先 PTY/loopback 再考虑硬件。
- P4：Go AT broker，单 owner / ModemManager 集成策略 / SMS CMGS 原子边界；Python Broker 与 SMS Python 保留 golden baseline。
- P5：音频接口抽象与 codecs/clock/queue/statistics；随后单独授权的真实全双工验收。
- P6：VID/PID/sysfs、udev/netlink、generation、热插拔恢复、多模组，不能仅靠 tty 编号。
- P7：发行版/架构交叉测试、systemd/OpenRC/procd 部署，不自动改网络或停止其他服务。
- P8：认证管理 API/Web UI/CLI；只在核心协议、安全和存储架构稳定后开展。
