# 全 Go 架构迁移计划

状态：执行中；基线更新于 2026-12-09。目标是逐步迁移仓库中的 Python 运行时组件，不删除已验证实现，不把模拟测试当作硬件验收。

## 固定基线与边界

- 分支：`refactor/go-core`；本次续接基线：`c7219b8`。
- Go 模块按模块隔离验证，标准测试使用 `GOWORK=off`；workspace 检查作为额外证据。
- Python SMS 实现仍是回归基线，直到 Go 覆盖 PDU/UDH、报告、CLI 和行为等价。
- 生产呼叫路径由 Go Diago gateway + Python AT broker 组成；不得未经验证切换真实 AT owner 或与 SMS owner 抢占串口。
- 真实出呼仅在用户明确授权的测试中进行；不发送/删除短信，不执行模组配置写入或固件更新，除非另获明确授权。蜂窝呼入接听/拒绝仍需显式授权。
- SIP 仅限可信 LAN。Digest/RTP 不提供加密，不实现公网/NAT 安全保证。

## 阶段与完成门槛

1. **基线稳定**：Python、Go、race、vet、构建及交叉构建可重复通过；持续集成覆盖所支持的 Go 版本。
2. **平台抽象**：定义 Go `Device`/`SerialPort`、modem generation、探测器、热插拔事件及可取消生命周期；Linux 专用 syscall 分离，其他平台明确 fail closed。不得固定 `/dev/ttyUSB*` 或 Raspberry Pi 系统路径。
3. **AT 核心和假设备**：实现有界 AT 事务、URC/续行分类、超时与迟到终结行隔离、单 owner；用 PTY/fake modem 验证。`CMGS` 最终响应未知时仍 fail closed。
4. **Python broker 迁移**：Go `Controller` prototype 已把只读 AT、出呼/CLCC/挂断与 `LeaseBook` 接入 IPC handler，并在成功写出 idle 确认后才释放 lease；状态轮询执行配置的 call deadline。当前 controller 测试使用内存 fake transport，尚未通过 OS PTY 做端到端 broker 验证。仍缺 incoming answer/reject、独立 owner-death 清理/watchdog、完整异常/重连语义及 Python 用例等价对照；等价证据完成前不替换生产 broker 或 Python SMS owner。
5. **短信库迁移**：逐项移植 GSM 7-bit/UCS-2、地址、PDU、UDH 分段/拼接、状态报告和 CLI，以 Python 固定向量及属性/模糊测试比对；保留发送/删除显式操作保护。当前 Go `internal/sms` 仅有隔离的 GSM 7-bit 字符集/septet pack-unpack 与半字节数字编码，不能用于生产短信。
6. **统一应用与部署**：组合 SIP/Diago、broker、短信 API、设备发现及服务管理为可配置纯 Go 二进制；目标系统兼容测试和回滚方案齐备后再调整部署方式。
7. **跨平台和硬件阶段**：交叉构建 linux/amd64、arm64、armv7、armv6、mipsle、riscv64；验证 Raspberry Pi OS、Ubuntu、Debian、OpenWrt、ImmortalWrt 的设备发现/热插拔/权限差异。Pi 3B 真实硬件验收单独记录，模拟结果不得代替。

## 当前检查与硬件状态

- 当前分支 `refactor/go-core`；SMS Python 仍保留为回归基线。
- **阶段 2 实现已加入**：平台无关 `serialport.Port`/identity；Linux 显式路径 open、flock+TIOCEXCL、raw 8N1、可取消 Poll I/O、termios 恢复；PTY 默认拒绝、仅测试显式允许。`modemdevice.Watch` 提供只读 inventory 的 added/changed/removed/error 事件。均未接入生产服务、未打开真实 modem；非 Linux 显式返回 unsupported。
- **阶段 3 PTY/fake 核心已加入**：`internal/atcore` 单 owner 有界事务、行/响应限制、URC 与多行 payload 分类、prompt+显式 payload、CONNECT 后重复 OK opt-in、取消/迟到 final/溢出 fail-closed。尚未替换 `usb4g.at.AtClient`，也未接入生产 broker。
- **阶段 4 仍在进行**：`internal/atbroker.Controller` 已将只读 AT、出呼/CLCC/挂断、generation/owner-bound lease 接入严格 IPC/server handler；idle lease 仅在响应完整写出后提交释放，状态轮询执行配置的 call deadline。内存 fake transport 测试覆盖出呼、活动状态、远端 `NO CARRIER`、hangup 与释放确认；OS PTY 端到端 controller 验证尚未完成。仍缺 incoming answer/reject、独立 owner-death cleanup/watchdog、完整异常/重连语义及 Python 229 用例等价对照。`atbroker.py` 仍是唯一生产 broker，不切换 owner。
- Go `vet`、模块测试、竞态测试、构建通过；Python diago-gateway 229 项、仓库 Python 63 项通过。近期原有 Linux 交叉构建覆盖 amd64、armv6/armv7、arm64、mipsle、riscv64。
- `internal/sms` 的 GSM 7-bit golden vectors 取自 `usb4g.encoding`，覆盖基本/扩展字符、低位优先打包及随机 septet 往返；这只是首个纯函数切片，尚未实现 PDU、UDH 或 SMS I/O。
- 真实通话遥测只证明某段呼叫两向出现过非静音样本，不能证明可懂；无录音。`NO CARRIER` 出呼释放处理已修复并部署，systemd 服务 active，但修复后真实通话行为和长通话仍待用户授权测试。
- 真实 incoming ATA/CHUP、SMS 与通话并发、USB 热插拔恢复、目标板硬件验收未完成。服务仍使用 `Restart=no`，避免不确定 modem 状态下形成重启风暴。
