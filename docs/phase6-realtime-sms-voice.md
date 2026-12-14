# Phase 6 — Tailscale 对称 RTP、短信实时收发与 SIM 槽位自动释放

本阶段修复了跨 Tailscale 子网路由（SNAT）场景下的 SIP 单向语音问题，并将 ImmortalWrt 网关推进到**常态受控接打电话 + 短信实时接收 + 短信实时发送 + 已校验 SIM 槽位自动释放**统一运行模式。

## 1. Tailscale 子网路由单向语音修复

- **根因**：路由器 `172.22.22.1` 本机未运行 `tailscale`，远端 SIP 客户端经局域网节点 `172.22.22.180`（Tailscale subnet router + masquerade）接入。客户端 SDP 通告不可直达的 Tailscale/远端地址，导致网关下行 RTP 按默认路由发往 `pppoe-wan`（对方能听见 SIP 上行，SIP 听不见对方下行）；同时呼入 SIP `INVITE` 若直连未映射的 `Contact` 主机亦无法送达。
- **修复**：
  - 在 `gateway.go` 呼出 `d.Answer(...)` 与呼入 `r.diagoServer.Invite(...)` 均启用 `RTPNAT: media.RTPNATSymetric`，从首包 RTP 自动锁存真实局域网 NAT 源端口（如 `172.22.22.180:<port>`）回传下行语音。
  - `contactTarget` 在客户端注册 `Contact` 位于非直达网段而 `REGISTER` 实际源 IP（`binding.Received`）属于允许的 `lan_cidrs` 时，回退使用实测可达的 `Received` 地址投递呼入 `INVITE`。
  - **10010 / 10086 窄带客服 IVR 8 kHz 原生直通与宽带正常通话参数恢复**：
    - 3200 字节宽带（VoLTE 16 kHz，`5 × 640B = 320` 采样/声道）完全保持此前验收通过的直通下行与 `1700 Hz` FIR 2:1 抽取参数；
    - 1600 字节半长窄带（客服 IVR 8 kHz，`5 × 320B = 160` 采样/声道，实测 50 帧/秒）在 `internal/smspubvoice/pcm.go` 按 `320` 字节/声道提取，并在 `audio_bridge.go` 原生 8 kHz 直通编码为 G.711 PCMU，避免误按 16 kHz 2:1 抽取造成「10ms 二倍音调 + 10ms 静音」的 50Hz 切碎变调声，同时支持同一通话内 8 kHz IVR 与 16 kHz 人工坐席无损切换。

## 2. 短信实时接收与已校验 SIM 槽位自动释放

- **根因**：现网 SIM 存储此前处于 `+CPMS: "SM",50,50` 满容量状态（50 条物理记录 / 31 条逻辑短信均已导入 `gateway.db`），导致新短信无法落入 SIM 触发 `+CMTI`。
- **修复与安全栅栏**：
  - 补齐 `inbound_sync` epoch/代次栅栏（`InboundEpochMatches` + `h.mu` 下校验活跃 `session`），解决安全审计指出的跨代次并发写竞争，开放 `sms_receive: true` 与 `sms_auto_delete_archived: true`。
  - 新增 `deleteVerifiedStoredSlot`：仅当 `HasHistoryRecord(ctx, profile, "SM", index, raw)` 确认该槽位原始字节已在 SQLite `history_records` 落盘且匹配时，才单槽执行 `AT+CMGD=<index>`（绝不使用批量通配删除）。
  - 代次就绪后自动执行一次受控 `ReconcileStoredInbound`（导入离线短信并逐槽校验释放已归档记录），进入 `monitoring` 状态；此后每条新 `+CMTI` 在原始记录 + 解码结果（含状态报告 `ApplyReport`）落盘校验后自动释放对应 SIM 槽位，保持 `"SM"` 常驻 `0/50`。
  - 将 `ProbeCapabilities` 的队列等待超时（20s）与单条 AT 线缆超时（3s）分离，避免启动期扫盘释放槽位阻塞首次能力探测。

## 3. 短信实时发送与 `:8443` 写短信界面

- 开放 `sms_send: true`，复用幂等持久 `outbox`（`Enqueue` -> `ClaimNext` -> `ATModem.Send` -> `Finish`）：
  - 通话租约或振铃期间 `busyForSMS()` 主动让出，不抢占语音时序；
  - 发送超时或结果不确定时标记为 `unknown`，**绝不自动重发**；
  - 修正 `SMS-SUBMIT` 首字节 3GPP TS 23.040 §9.2.2.2 标志位（`TP-VPF` 相对有效期为 `0x10`、`TP-SRR` 状态报告为 `0x20`、`TP-UDHI` 用户数据头为 `0x40`；此前 `0x20`/`0x40` 反置导致单段短信误置 `TP-UDHI=1` 被拒收）；
  - 硬件发送启用 `AllowCMGSWithoutOK`，兼容 ML307A PDU 模式只回 `+CMGS: <mr>` 不带尾随 `OK`（同时吸收 600ms 内可能迟到的 `OK`，保持 AT 引擎严格同步）。
- `:8443` Web UI V2 新增「写短信」入口（支持联系人自动补全）与会话底部回复栏，每次提交生成 32 位随机十六进制 `Idempotency-Key`，通过 SSE 实时更新消息发送状态（排队中 / 发送中 / 已发送 / 已送达 / 发送失败 / 状态未知）。

## 4. 现网部署与核验记录（2026-12-13）

- **数据库离线备份与 v4 升级**：
  - 升级前离线备份：`/mnt/mmcblk0p19/usb4g/backups/pre-phase6-v4-20261213T145623Z.db`（权限 `0600`）
  - 备份 SHA-256：`c4dc30bfba526219e9bd62d27ef71e28ff736e089eb4500d82b96915e8867548`（`backup_integrity=ok`）
  - 生产库 `/mnt/mmcblk0p19/usb4g/gateway.db` 已通过 `usb4g-db-prepare -confirm-offline-v4` 升至 `schema=4`，`db-check` 为 `ok`。
- **线上发布目录**：`/mnt/mmcblk0p19/usb4g/releases/phase6-realtime-sms-voice/`
  - `usb4gd` SHA-256：`9ad63c330d01e2c634b23162d18f2db5222365547491a15baabdb2ffb6f37528`（与 `/proc/$(pidof usb4gd)/exe` 一致）
  - `usb4g-db-prepare` SHA-256：`522985d217d8f1a8353484fe20e378d3de65adfc02d13f1d79fb5e6b57423c0f`
  - 配置：`config.json`（`0600`，开启 `voice_service.enabled`、`sms_receive`、`sms_auto_delete_archived`、`sms_send`）
- **运行态与真机双向验收实证**：
  - `AT+CPMS?`：`+CPMS: "SM",0,50,"SM",0,50,"SM",0,50`（50 个历史已归档槽位全部安全释放，后续收发 5 条实时短信后仍保持 `0/50`）
  - `AT+CNMI?`：`+CNMI: 2,1,0,0,0`，`AT+CMGF?`：`+CMGF: 0`
  - `/status`：`modem_ready=true`、`dial_allowed=true`、`open_destinations=true`、`voice_service_enabled=true`、`lease_present=false`、`last_error=""`
  - **跨 Tailscale 双向语音 + `10010` 窄带客服 + 短信实时收发**：用户实机测试确认普通电话与 `10010` 客服语音均双向清晰正常、短信实时收发正常（`uptime_s=18006`，`wide_frames=252, capture_peak=32768, inject_peak=28020`），无遗留媒体锁。
  - `:8443`：前端已加载写短信逻辑，未认证访问 `/api/v1/calls` 返回 `401`、无 CSRF 访问 `/api/v1/sms/send` 返回 `403`。
  - **冻结标签**：`phase6-voice-sms-frozen-20261214`（分支 `feature/immortalwrt-pure-go-gateway`）。

## 5. 回滚说明

- 切换前 `/etc/init.d/usb4gd` 备份于 `/mnt/mmcblk0p19/usb4g/releases/phase6-realtime-sms-voice/usb4gd.init-before`。
- **注意**：`gateway.db` 已升级至 `schema v4`，Phase 5（schema v3）旧二进制无法直接打开 v4 数据库；若需只关闭短信收发而保留语音服务，只需将 `config.json` 中 `sms_receive` / `sms_auto_delete_archived` / `sms_send` 设为 `false` 并重启 `usb4gd`。
