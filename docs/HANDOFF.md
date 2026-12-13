# Agent 交接 — 当前状态与下一步

**当前已进入 Phase 6（常态受控语音 + Tailscale 对称 RTP + 短信实时收发 + SIM 已归档槽位自动释放），数据库已升到 schema v4；最新上线状态见 [`docs/phase6-realtime-sms-voice.md`](phase6-realtime-sms-voice.md) 与 [`docs/phase5-voice-service.md`](phase5-voice-service.md)，下文保留 Phase 4H 历史验收记录。**

更新时间：2026-12-13 真机语音窗口**呼出 + 呼入双向语音及挂断自动清锁全部验收通过**后。仓库 `/home/wubin/github/usb-4g-immortalwrt`，分支 `feature/immortalwrt-pure-go-gateway`（本地，未推送 GitHub）。原始 Ubuntu 仓库 `/home/wubin/github/usb-4g`（分支 `refactor/go-core`，脏工作区保留，勿动）。

## 目标与硬约束

ImmortalWrt（`root@172.22.22.1`，JDCloud RE-CS-02，kernel 6.18.60 AArch64）上纯 Go 网关 `usb4gd`：单一 AT owner（USBFS Interface 2）+ SQLite SMS + HTTPS Web（`cmd/usb4g-https`，`:8443`）+ Diago SIP（LAN UDP `:5060`）。ML307A-DSLN `2ecc:3012`，拓扑 `1-1`。

约束（不变）：不 second AT owner；不自动重试不确定操作；不删/发真实短信、不改短信设置；不写 NV/固件；SMS 内容/号码/凭据不进日志、不进提交；生产 DB 只在 `/mnt/mmcblk0p19/usb4g/gateway.db`（UUID `437e1303-d333-49d9-8411-df809103ea87`，schema 2）；静态 CGO-free ARM64；SIP/RTP 只在 LAN/Tailnet；不 push GitHub。

## 路由器当前状态（已复核）

- `/etc/init.d/usb4gd` 已在验收完成后按规程恢复到**只注册模式**：`BIN=/mnt/mmcblk0p19/usb4g/releases/phase4c-290188c/usb4gd`、`CFG=/mnt/mmcblk0p19/usb4g/releases/phase4c-290188c/config-sip-lan.json`。运行时状态：`modem_ready=true, dial_allowed=false, lease_present=false`。
- 语音发布目录 `/mnt/mmcblk0p19/usb4g/releases/phase4h-8f566f5/`：已部署验收通过的最新 `usb4gd`（SHA256 `cee6e4e1166b33c573a49ea360d4968a15aa4f446aecdcf8e81eb36cbaf7b8d3`）、`config-voice-window.json`（私有，0600）、`usb4gd.init-before-4h`、`sip-wubin.secret`。
- USB `1-1`（`devnum=19`）：Interface 2 由 `usbfs` 持有，Interface 4 未绑定；5060/UDP 在听。
- **持久媒体围栏已自动清锁**：`/mnt/mmcblk0p19/usb4g/media-fence/` 仅含 `owner.lock`，无 `restore-required` 遗留标记。
- HTTPS Web UI V2（`:8443`）与生产 SQLite（50 物理/31 逻辑）正常运行。

## Phase 4H 真机语音窗口验收结论（已完成）

1. **呼出双向通过**（macOS SIP ↔ 授权手机）：双方清晰可懂，无明显回声/延迟；`rtp_rx=1025, rtp_tx=1724, capture_peak=31011, inject_peak=29357`；挂断后租约与 Interface 4 正常释放。
2. **呼入单向静音与挂断留锁根因及修复（均已真机验证）**：
   - **来电上行卡死在第 11 包**：`handleIncoming` 原用 `NewNegotiatedPCMU`（固定 10 包 `RTPJitterBuffer`），`Invite` 应答至 `ATA` + `openModemAudio` 完成约 500ms 内的包堆积与序号跳变导致抖动缓冲永久阻塞；切换为 `NewModemPCMU`（绕过固定抖动缓冲，由模组 `Duplex` 自身 20ms 队列节拍）后双向语音立即畅通。
   - **挂断自动恢复与 `ClearAfterProof` 自动清锁**：
     - `broker_client.go` 补齐 `VerifyIdle` 的 4 个只读地址（`7E40645C/7E4064A8/7E4064AC/7E4064F8`）；
     - `atcore/client.go` + `atbroker/{controller,incoming,watchdog}.go` 使 `AT+CHUP` 兼容真机 `NO CARRIER` 后跟尾随 `OK`，消除 `orphan AT final` 引擎锁死；
     - `smspubvoice/uplink.go` 合入静音双缓冲零字复用（静默期 USB 写命令降低 97.5%）、`command=668` 幂等 3 次重试、以及通话时限截止前优雅收尾；
     - `media_guard.go` 将 `Restore` 超时由 2s 放宽至 8s（覆盖 174 次串行 USB bulk 恢复与读回），且不再用内部 `s.fail()` 的 `context.Canceled` 掩盖底层媒体错误。
3. **呼入双向复测实证**（`devnum=19`，通话 `17.363s`）：
   - 两端确认双向语音清晰；
   - 5s 进度：`rtp_rx=269->519->769`、`rtp_tx=250->500->745`；
   - 结束摘要：`rtp_rx=883 (bridge_in=883, inject_peak=28564)`、`rtp_tx=856 (bridge_out=856, capture_peak=19119)`、`ended_cleanly=true`、`last_error=""`；
   - 自动清锁：日志确认 `media marker cleared after verified idle proof`，`media-fence/` 无 `restore-required` 残留，无需插拔模组，Interface 4 释放，同代 `generation` 保持 `modem_ready=true`。

## 后续方向（供用户决定）

- Phase 4H 最小硬件语音窗口（呼出 + 呼入 + 受控恢复 + 独立空闲证明自动清锁 + 回滚只注册）已全部闭环。
- 若后续计划进入**常态化受控语音模式**（非临时 10 分钟窗口，例如保留固定/白名单号码或开放 LAN/Tailnet 常驻接打电话），需先确定常态化策略（呼叫范围、单通时长上限、异常围栏告警与运维解锁入口，以及是否吸收 `10086` 半长 1600B 窄帧兼容与下行独立缓冲播放）。

## 关键文件

- 语音窗口与验收：`docs/phase4h-voice-window.md`；围栏：`docs/phase4e-voice-preflight.md`、`docs/phase4f-usb-media-scope.md`、`docs/phase4g-scoped-media-wiring.md`、`docs/phase4d-media-guard.md`。
- 代码：`experiments/diago-gateway/{diago_media.go,broker_client.go,media_guard.go,scoped_media.go,cell_broker.go,audio_bridge.go,modem_audio.go}`；`internal/{atcore,atbroker,mediafence,smspubvoice,usbfsprobe,gatewayapp}`。
- 构建：`export PATH=/home/wubin/sdk/go/bin:$PATH GOWORK=off; CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -buildvcs=false -ldflags='-s -w' -o out ./cmd/usb4gd`。
