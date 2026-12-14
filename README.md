# usb-4g：ImmortalWrt 4G 语音与短信网关（ML307A）

本项目面向 **ImmortalWrt / OpenWrt (ARM64)** 与 **ML307A-DSLN** 4G 模组，提供纯 Go 单进程网关 `usb4gd` 与 HTTPS 前端 `usb4g-https`，通过原生 USBFS 直接接管模组 AT 口与私有诊断音频口，实现：

- **双向语音通话（SIP / VoLTE + 8 kHz 窄带 IVR 兼容）**：内置 Digest 认证 LAN SIP 服务端（`:5060/UDP`），支持局域网与 **Tailscale 子网路由（对称 RTP + NAT Contact 回退）** 呼入/呼出接打电话，具备通话租约、30 分钟时长上限、持久媒体围栏与挂断空闲自动清锁。
- **实时短信收发与 SIM 容量保护**：基于 `+CMTI` 实时接收短信并通过 SSE 推送至网页；落盘 SQLite (`schema v4`) 并校验后自动逐槽释放 SIM 记录（`AT+CMGD=<index>`），避免 SIM 满载漏收；通过幂等持久 `outbox` 支持网页端实时发短信（通话中自动让出 AT 通道，不确定结果标记 `unknown` 且绝不自动重发）。
- **HTTPS 网页控制台（`:8443`）**：提供短信会话、新建/回复短信、联系人管理、通话记录（「电话」Tab）及线路状态恢复；生产配置、数据库、TLS 证书与备份均留在目标设备本地，不纳入 Git。

> 冻结版本与现网验收记录见 [`docs/phase6-realtime-sms-voice.md`](docs/phase6-realtime-sms-voice.md) 与 [`docs/phase5-voice-service.md`](docs/phase5-voice-service.md)；早期背景见 [`PROJECT-SUMMARY.md`](PROJECT-SUMMARY.md)。

## 当前 ImmortalWrt 入口与编译

- **核心服务**：[`experiments/diago-gateway/cmd/usb4gd`](experiments/diago-gateway/cmd/usb4gd) — 统一 AT owner（USBFS Interface 2）、SQLite 存储、Web API 与 Diago SIP 网关（`172.22.22.1:5060`）。
- **HTTPS 代理**：[`experiments/diago-gateway/cmd/usb4g-https`](experiments/diago-gateway/cmd/usb4g-https) — 面向局域网的受限 TLS 反向代理（`:8443` -> `127.0.0.1:18898`）。
- **数据库升级工具**：[`experiments/diago-gateway/cmd/usb4g-db-prepare`](experiments/diago-gateway/cmd/usb4g-db-prepare) — 离线在线备份并升级 SQLite 至 `schema v4`。

交叉编译静态 ARM64 二进制：

```sh
cd experiments/diago-gateway
GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -buildvcs=false -ldflags='-s -w' -o usb4gd ./cmd/usb4gd
GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -buildvcs=false -ldflags='-s -w' -o usb4g-https ./cmd/usb4g-https
```

[procd 模板与 ARM64 编译说明](deploy/immortalwrt/README.md) 参数留空，不能直接覆盖现网；已部署网页与 SIP 仅限可信局域网/Tailnet，不能用于紧急呼叫。历史 Git 中曾暴露测试凭据和号码，部署者应轮换凭据。

## 历史功能与状态

以下保留早期 Ubuntu/Pi 实验记录；其中“未验证”等描述反映当时的证据，不覆盖上面的 ImmortalWrt 当前状态。

- `usb4g/`：Python AT 引擎、短信 PDU/文本收发、GSM 7-bit/UCS-2、长短信分段与拼接、状态报告解析、CLI。
- `deploy/`：SMSATBOX 串口桥、systemd 模板及上游多段短信补丁；桥独占 AT 口并阻止 `AT+CMGD`，以保护 SIM 原件。**这是需要按目标系统检查和配置的模板，不要直接覆盖现有部署。**
- `experiments/sip-gateway/`：旧 sipgo 实验（LAN SIP/PCMU 回声、协调器、AT 排队、重采样），保留作回归/回滚基线，不是当前主入口。
- 能力证据矩阵（源码 / 离线测试 / 真机 / 真实通话）见 [docs/STATUS-MATRIX.md](docs/STATUS-MATRIX.md)；Diago 迁移审计与阶段记录见 [docs/diago/](docs/diago/)。
- `experiments/diago-gateway/`：固定 Diago v0.42.2 的 LAN 网关实验，提供 echo / mock-modem / real-modem 模式与实验性 broker lease。已有 Digest 保护的内存型 SIP Registrar（多账号/多 Contact/短期 expiry）与 broker-owned `call.answer`/`call.reject`；Go 网关现可轮询事件、INVITE 配置的 Registrar 账号 Contact、SIP 接听后 ATA 并桥接媒体，PTY/loopback 集成通过。**真实硬件呼入仍未验证**：目前只路由首个允许的 UDP/LAN Contact，NAT/并行振铃未实现；real-modem 答接动作须显式 `-allow-real-incoming`。见 [docs/diago/39-lan-sip-registrar-2026-12-08.md](docs/diago/39-lan-sip-registrar-2026-12-08.md)、[40](docs/diago/40-broker-incoming-event-snapshot-2026-12-08.md) 和 [41](docs/diago/41-broker-incoming-answer-lease-2026-12-08.md)、[42](docs/diago/42-broker-incoming-reject-2026-12-08.md)、[43](docs/diago/43-sip-incoming-loopback-2026-12-08.md)。
2026-12-08 Ubuntu 受控窗口中，一次真实 SIP→蜂窝呼叫被接听；同一通话的双向 RTP/AudioBridge 计数非零，超时后 broker 用 CLCC 确认空闲。媒体约 7.8 秒后触发 15 秒总预算超时，未录音、未确认可懂度，**不构成实时语音 E2E 验收**。同日稍后的局域网部署中，一次 10010 呼出持续 13.3 秒（`rtp_in=248`/`rtp_out=664`），操作者确认**能清楚听到对方**，这是首次人工可懂确认（仅 modem→SIP 方向）。呼出策略现为显式两模式：固定号码+时长上限，或可信 LAN 的**开放目的+网关不限时**（broker 保留 3600 秒看门狗）；后者真机长通话尚未实测，见 [44](docs/diago/44-open-destinations-unlimited-call-2026-12-08.md)。ModemManager 按当次用户要求保持 inactive/enabled；自动重拨仍禁用。详见 [docs/diago/38-ubuntu-real-call-2026-12-08.md](docs/diago/38-ubuntu-real-call-2026-12-08.md)。
- `tests/`：假串口和离线协议测试。原始真实短信测试数据已替换成合成数据；部分原始实机回归覆盖因此不再包含在包中。

## 安全须知

1. 必须保证每次只有一个进程使用 AT 口。SMSATBOX 桥运行时，不要让本工具直接打开同一口。
2. `sms config` 会设置短信模式和上报参数；本快照默认**不修改 `AT+CEMODE`**。显式 `--ce-mode` 可能改变持久配置；`--reattach` 可能断网。不要在未授权时修改网络配置。
3. `sms delete` / `delete_all` 及任意 AT 命令具有破坏性。桥的删除过滤不适用于直接打开真实串口的其他进程。
4. 短信发送有资费；`+CMGS` 仅表示模组接受，不保证送达。部署前备份 SIM 数据并核实存储容量。
5. SIP 回声只能在可信局域网使用；SIP Digest 和 RTP 明文，不适合公网或紧急呼叫。私有诊断音频路径不是标准 USB Audio。
6. 系统曾反复欠压和 USB 断连，可能导致电话无法确认挂断或恢复音频。此快照不包含自动硬件修复方案。

## 安装与使用

需要 Python 3.10+ 与 `pyserial`：

```sh
python3 -m pip install -e .
python3 -m usb4g --help
python3 -m usb4g ports
python3 -m usb4g sms encode 13888888888 '离线测试'
```

`ports` 不发送短信，但自动探测 AT 端口和其他操作可能写串口。不要在 SMSATBOX 已占用时运行需要模组访问的命令；先了解 `deploy/README.md` 的单一所有者原则。所有示例号码仅作格式演示，禁止未经授权发送。

## 测试

```sh
python3 -m unittest discover -s tests -t .
cd experiments/diago-gateway && python3 -m unittest -q test_atbroker test_real_preflight test_at_compatibility
cd experiments/sip-gateway && python3 -m unittest -v test_at_scheduler
make verify-go vet-go test-go build-go
make test-workspace-go  # 额外验证 workspace 的联合依赖图；可能选择更新的共享依赖
```

Go 模块迁移入口见仓库根 `go.work` 和 `Makefile`。CI 对各模块使用 `GOWORK=off`，分别验证各自声明的依赖图；当前 workspace 联合图会选 sipgo v1.7.5，不能把它与已标记的硬件拨号构建依赖等同。

Go 模块及依赖版本见 `experiments/sip-gateway/go.mod`；示例程序和限制见其 README。测试结果只代表对应离线/模拟范围，不证明真实短信送达或电话可用。

## 部署和法律

- [短信 AT 文档](docs/AT-SMS.md)、[PDU 格式](docs/PDU.md)、[SMSATBOX 部署说明](deploy/README.md)。
- 此快照不包含短信数据库、录音、口令、原始日志、设备唯一串号或厂商文档压缩包；不保证穷尽所有潜在敏感数据，公开发布前请再审核。
- 上游 SMSATBOX 补丁来源及许可证见 `deploy/SMSATBOX-UPSTREAM-LICENSE.txt`。SIP 实验依赖和私有音频研究的许可注意事项见 [THIRD-PARTY.md](THIRD-PARTY.md)。本项目自身尚未指定开源许可证，不应假设可以任意再分发或公开。
