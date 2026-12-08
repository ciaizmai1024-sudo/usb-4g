# 全 Go 架构迁移计划

状态：执行中；本文件记录 2026-12-08 接续基线。目标是将仓库中运行时 Python 组件及其部署入口逐步迁移为 Go；迁移期间不删除已验证实现，不切换真实设备 owner，不把模拟测试当作硬件验收。

## 固定基线与边界

- 分支：`feature/diago-gateway`；基线：`b18b4df`（已与 origin 同步）。
- Go：本机安装 Go 1.27.4（`~/sdk/go`），Python：仓库 `.venv`，pyserial 3.5。
- 保留现有短信 PDU/短信真机研究、Diago/SIP/RTP 与私有音频研究；迁移不得删除证据或改变已知安全边界。
- 不对真实模组执行 AT 配置写入、固件更新、拨号、短信删除或发送。真实 AT owner 继续由既有短信桥管理。
- 每个独立增量需有 Go 测试、Python 参考结果/兼容性对照（迁移完成后退役），测试通过后单独提交；旧实现直到覆盖率和行为等价确认后才可移除。

## 阶段与完成门槛

1. **基线稳定（当前）**：修复 CI 中跨 Go 版本可重复性问题；所有现有 Python、Go、race、vet、交叉编译通过。持续集成要覆盖 Go 1.24 与 1.27。
2. **平台抽象**：定义 Go `Device`/`SerialPort`、调制解调器 generation、探测器、热插拔事件及可取消生命周期；Linux 实现拆分 Linux 专用 syscall，非 Linux/不支持架构明确 fail closed。不得固定 `/dev/ttyUSB*` 或 Raspberry Pi 系统路径。
3. **AT 核心和假设备**：实现有界 AT 事务、URC/续行分类、超时与迟到终结行隔离、单 owner；以 PTY、可配置 fake modem 验证。保留 `CMGS` 最终响应未知时 fail closed。
4. **Python broker 迁移**：逐项对照 `atbroker.py` 的 IPC schema、peer credentials、锁/设备身份、generation、lease、cleanup 和所有 178 个当前 broker/preflight/兼容用例。Go broker 先仅 PTY，真实字符设备适配器默认禁用；等效证据完成前不替换短信桥。
5. **短信库迁移**：逐项移植 Python `usb4g` AT、GSM 7-bit/UCS-2、PDU、UDH 分段/拼接、状态报告、CLI；使用合成固定向量及属性/模糊测试，与当前 63 项 Python 测试交叉比对。保留短信发送/删除显式操作保护。
6. **统一应用与部署**：组合 SIP/Diago、broker、短信 API、设备发现及服务管理为可配置纯 Go 二进制；移除 Python 运行时依赖。只在目标系统兼容测试及回滚方案齐备后更新部署方式。
7. **跨平台和硬件阶段**：交叉构建 linux/amd64、arm64、armv7、armv6、mipsle、riscv64；验证 Raspberry Pi OS、Ubuntu、Debian、OpenWrt、ImmortalWrt 的设备发现/热插拔/权限差异。Pi 3B 是单独真实硬件验收阶段，必须由用户明确授权，不由本地模拟结果替代。

## 每阶段验收

- Python 参考回归在迁移期全部通过；Go 单测、集成、竞态、静态分析和上述交叉构建通过。
- PTY/SIP/RTP 回环仅标记为模拟；设备插拔恢复、真实串口与真实蜂窝通话分别记录真实硬件证据。
- 严禁自动切换真实 AT owner；新旧实现并行时必须通过锁明确保证唯一 owner。
- 每个功能独立提交，失败可回滚；不为追求迁移速度降低测试标准。

## 当前检查结果

- GitHub CI run `48016116811`：Python、race、armv6/7/arm64 交叉构建通过；Go 1.24 测试因测试名使用完整 JSON、在部分用例触发 Unix socket 路径过长失败，Go 1.27 job 随矩阵取消。
- 将该测试子用例名改为稳定短索引，Go 1.24、1.27 全套现均通过；这是测试命名兼容修复，不改变断言或测试标准。
- 本机 Python：短信 63 项、broker/preflight/兼容 178 项、旧 SIP scheduler 8 项全通过。
- Go 1.27：diago-gateway 全模块测试、sip-gateway 测试、`go vet`、race detector 通过。
- `diago-gateway` CGO=0 Linux 交叉构建通过：amd64、arm64、armv7、armv6、mipsle、riscv64。
- 未连接或操作真实模组；以上不构成 Raspberry Pi 3B 硬件验收。
