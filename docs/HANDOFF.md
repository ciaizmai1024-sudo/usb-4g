# Agent 交接 — 当前状态与下一步

更新时间：真机语音窗口第一次呼出成功后。仓库 `/home/wubin/github/usb-4g-immortalwrt`，分支 `feature/immortalwrt-pure-go-gateway`（本地，未推送 GitHub）。原始 Ubuntu 仓库 `/home/wubin/github/usb-4g`（分支 `refactor/go-core`，脏工作区保留，勿动）。

## 目标与硬约束

ImmortalWrt（`root@172.22.22.1`，JDCloud RE-CS-02，kernel 6.18.60 AArch64）上纯 Go 网关 `usb4gd`：单一 AT owner（USBFS Interface 2）+ SQLite SMS + HTTPS Web（`cmd/usb4g-https`，`:8443`）+ Diago SIP（LAN UDP `:5060`）。ML307A-DSLN `2ecc:3012`，拓扑 `1-1`。

约束（不变）：不 second AT owner；不自动重试不确定操作；不删/发真实短信、不改短信设置；不写 NV/固件；SMS 内容/号码/凭据不进日志、不进提交；生产 DB 只在 `/mnt/mmcblk0p19/usb4g/gateway.db`（UUID `437e1303-d333-49d9-8411-df809103ea87`，schema 2）；静态 CGO-free ARM64；SIP/RTP 只在 LAN/Tailnet；不 push GitHub。

## 路由器当前状态（已复核）

- `/etc/init.d/usb4gd` 是普通脚本（非符号链接），当前已回滚到 **只注册**：`BIN=/mnt/mmcblk0p19/usb4g/releases/phase4c-290188c/usb4gd`、`CFG=.../phase4c-290188c/config-sip-lan.json`。运行时状态：`modem_ready=true, dial_allowed=false, lease_present=false`，generation `e19c2830bda4ef83f51e53c6`。
- 语音发布目录 `/mnt/mmcblk0p19/usb4g/releases/phase4h-8f566f5/`：`usb4gd`（SHA `886ed162…b9389`，含 CLCC/ATA 修复但**不含**新的 5s 媒体日志）、`config-voice-window.json`（私有，含拨出号码）、`usb4gd.init-before-4h`、`sip-wubin.secret`。本地工作区（含媒体日志）重建产物：`/tmp/usb4g-handoff.*/usb4gd-linux-arm64`，SHA `f2cae73d05ce3e2fc062ac48730a987f50f8164870dd4fe3e6f933631d1fdf6f`——下次开窗应部署这个。开窗口 = 改脚本 BIN/CFG 指向 phase4h（或更新后目录），改 `not_after`，重启；回滚 = 换回 phase4c 脚本内容。
- Interface 2 由 usbfs 持有，Interface 4 unbound；5060/UDP 在听；macOS SIP 客户端（`wubin`，密码文件 `releases/phase4c-290188c/sip-wubin.secret`）当前注册在线（`registrations=1`）。
- **持久媒体锁未清**：`/mnt/mmcblk0p19/usb4g/media-fence/restore-required`（16:48，来电 60 秒上限结束时按保守策略中止媒体所致）。清锁流程 = 重新插拔模组 → 网关复核空闲 → 独立 AT 只读校验通过 → `ClearAfterProof`（代码已实现，也可由运维手工删除该文件后重启网关，但须先确认模组已断电复位）。
- HTTPS、Web UI V2、SQLite（50 物理/31 逻辑，integrity ok）均正常。窗口期间 Web 短信仍只读。

## 真机语音窗口已验证结果

配置：`voice_window`（`config-voice-window.json`）含 `dial_number=18811939349`（私有）、`not_after`、单次呼出/至多两次应答、60–120s 上限、围栏目录 `media-fence`。窗口内 `dial_allowed=true`，窗口外恢复只注册。

1. **呼出成功**（macOS SIP ↔ 手机 18811939349）：双方可懂，无明显回声/延迟；`rtp_rx=1025 rtp_tx=1724 capture_peak=31011 inject_peak=29357`；挂断后 Interface 4 释放、租约释放。挂断以 `cancelled` 结束触发保守锁 → 用户重新插拔 → 清锁。
2. **呼入第一、二次失败已修**：
   - CLCC 重复 index → 改为按 index 保留最新（模组会同时给 URC 和 AT+CLCC）。
   - `ATA` 以 `CONNECT` 结束不被接受 → `URCFinals` 补 `CONNECT/NO CARRIER/BUSY/NO ANSWER`，`OK` 或 `CONNECT` 都算成功。
3. **呼入接通但单向静音**：下行（手机→SIP）正常 `rtp_tx=2992`；上行只有前 ~0.5s 的 `rtp_rx=28` 后 macOS 停发 RTP。网关 `AudioBridge.uplink` 全程在等包没退出 → 疑似 macOS 客户端呼入接听后停止发送（麦克风/静音/VAD/或对称 RTP NAT 行为），待客户端侧排查。60s 上限结束 → 保守锁 → **当前 restore-required 仍在**。

## 未提交改动 → 本次提交

`controller.go`（CLCC 去重取最新）、`incoming.go`（ATA 终态）、`cell_broker.go`（错误保留底层原因）、`gateway.go`（呼入呼出共用 `startMediaProgressLogger` 5s 媒体计数日志）。测试：`go test -count=1 ./...`、`go test -race -count=1 ./...` 全过。呼入修复（CLCC/ATA）此前已在真机部署验证；新增媒体日志尚未上真机，对应新构建见上节。

## 复测来电的正确流程（给下一个 agent）

1. 请用户**重新插拔模组**（清 RAM 与 `restore-required`）。
2. 只读复核：`/status`（ready、无租约）、Interface 2 usbfs / 4 unbound、`media-fence` 无标记或走 ClearAfterProof。
3. 重开窗口：改 `config-voice.json` 的 `not_after`（+10 分钟），重启 `usb4gd`，确认 `dial_allowed=true` 且 `registrations=1`（macOS 客户端必须在线，否则来电被拒成"用户正忙"）。
4. 手机拨本卡 → macOS 接听 → 每 5 秒看 `call media progress` 日志的 `rtp_rx/capture_peak`。上行仍 ~0 包则问题在客户端侧（检查静音/VAD/音频路由），不要再改网关。
5. 双向 OK：让用户挂断，检查租约释放、Interface 4 释放、`call ended`、围栏标记是否由独立校验清除；不通过则按停止标准回滚只注册。
6. 任何停止条件（generation 变化、超时、单向静音、未知结果）：立即回滚 `/etc/init.d/usb4gd` 到 `usb4gd.init-before` + 只注册配置。

## 关键文件

- 语音窗口与验收：`docs/phase4h-voice-window.md`；围栏：`docs/phase4e-voice-preflight.md`、`docs/phase4f-usb-media-scope.md`、`docs/phase4g-scoped-media-wiring.md`、`docs/phase4d-media-guard.md`。
- 代码：`experiments/diago-gateway/{media_guard.go,scoped_media.go,cell_broker.go,audio_bridge.go,modem_audio.go}`；`internal/{mediafence,smspubvoice,usbfsprobe,atbroker,gatewayapp}`。
- 构建：`export PATH=/home/wubin/sdk/go/bin:$PATH GOWORK=off; CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -buildvcs=false -ldflags='-s -w' -o out ./cmd/usb4gd`。
- 检查工具（可复用）：`/tmp/usb4gd-stream-final.GCDFJj/checkv2 <db>`；SIP 探针 `/tmp/usb4g-phase4c.J2jgWN/register.py`（probe 旧账号已换 wubin，探针若失败先改脚本内用户名）。

## 已完成里程碑（简）

Phase 0–3C 网关/SMS/导入（50/31 全量导入完成，勿再 CMGL）；Web UI V2 部署；LAN SIP 5060 注册（wubin）；4C claim-only 三轮双接口共存；4D–4G guard/围栏/scoped duplex/合成集成；4H 窗口呼出双向通过。HEAD 序列含：`8f566f5`（窗口）、`f854ecf`、`cc472b6`、`e1b46ef`、`0d913b6`、`13a0588`、`9f58649`、`2b17dd8`、`03beb6c`、`a81ce87` 及本次提交（呼入修复+媒体日志）。
