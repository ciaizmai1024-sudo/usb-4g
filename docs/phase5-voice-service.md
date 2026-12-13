# Phase 5 — 常态受控语音、通话记录与电话 Tab

本阶段把此前时间盒式的语音验收窗口转为可直接使用的常态受控语音服务，并把通话事件写入 SQLite 供 Web「电话」Tab 展示。

## 冻结后的跟进提交（已部署）

`e250da4 Lower the web password floor to 9 bytes`：PBKDF2 口令下限 16 → 9 字节（上限 256 不变，并补上边界单测）。冻结标签 `phase5-voice-frozen-20261213` 仍指 `3dab8c2`；标签构建二进制为 `99d5ff67…`，当前线上为含该跟进提交的 `e27cb60e361d7df8ecb6761dae590587f3ef74b3a2ed44b01b05d503c1ab4794`（与 `/proc/<pid>/exe` 一致）。旧口令校验文件备份为 `web-verifier-before-pw-floor`，旧二进制备份为 `usb4gd-before-pw-floor`。

## 冻结版本

功能分支 `feature/immortalwrt-pure-go-gateway` 的冻结点即 `phase5` 三个提交（通话记录 schema v3 / 常态语音服务与 30 分钟上限 / 来电号码写入 SIP From）。

- ARM64 静态二进制 SHA-256：`99d5ff67bedb810783407a8e3f15e16e8c01c0a828e622f484185ca7f1efa0a5`（`CGO_ENABLED=0 GOARCH=arm64 -trimpath -ldflags='-s -w'`，无 dynamic section）。
- 该哈希与路由器 `/proc/<pid>/exe` 一致：部署路径 `/mnt/mmcblk0p19/usb4g/releases/phase5-voice-service/usb4gd`，配置 `config-voice-service.json`（0600，含拨出与 SIP 私密参数）。
- 冻结前：`go vet ./...`、两个 Go 模块 `go test -race -count=1 ./...`、`node --check app.js` 全部通过。

## 常态语音服务

新增 `voice_service` 配置（与时间盒 `voice_window` 互斥），加载时强制：usbfs 模式、非只注册、`audio.permit_runtime_ram_writes`、私有且绝对路径的 `fence_dir`、UUID/设备/挂载点三重校验的数据库文件系统、`max_duration_seconds` 15–1800、`max_attempts<=1`。

通话上限此前被两层硬编码限制为 2 分钟，导致 30 分钟配置在呼入转发与呼出初始化阶段直接失败（网页记为未接、SIP 侧立即结束）。现由 `maxControlledCallDuration = 30m` 统一 `CallMachine.Begin` 与 `NewOutboundCoordinator` 的上限，并有跨两层时限一致性测试。

媒体仍走 Phase 4 的持久围栏与 scoped duplex：先固件校验、再 Arm 持久标记、最后才 claim Interface 4；结束后独立只读校验空闲才清标记。硬件 leg 绕过固定 RTP jitter buffer（此前会因起始抖动卡死）。

## 通话记录与电话 Tab

- schema v3 增加 `call_records(direction,status,peer,started_ms,duration_ms)`，迁移在事务中完成，拒绝不相关数据库。
- 网关在呼入（未接/拒接/失败/已接）、呼出（失败/已接）各路径写入记录，号码只在需要处参与，日志仍脱敏。
- `/api/v1/calls` 需登录，倒序分页、联系人姓名匹配，SSE 随 store revision 刷新；未认证返回 401。
- 升级前 v2 在线备份：`/mnt/mmcblk0p19/usb4g/backups/pre-phase5-v3-20261213T100140Z.db`，SHA-256 `5e4c826a76a0cd58ccdefaf5fe272351967bc96e2d21aed4304731a1e734112a`，`integrity_check=ok`。

## 真机结果（本阶段）

- 呼入接听、双向语音：用户确认可正常双向通话，无明显回声/延迟（常态服务下）。
- 来电显示：此前 SIP INVITE 的 `From` 使用网关 UA 名称，Linphone 显示 `Usb4g-Lan-Gateway/0.1`。现改为等待同一事件的 CLIP/CLCC 号码并写入 `From`（含 `P-Asserted-Identity`），无号码时显示 `Anonymous`，不猜测号码。**Linphone 实际显示待用户确认。**
- 部署后复核：`modem_ready=true`、`dial_allowed=true`、`voice_service_enabled=true`、无通话租约；数据库 schema v3、`integrity_check=ok`、50 条历史物理记录/31 条逻辑消息未变，另有若干通话记录。

## 回滚

保留同目录二进制：`usb4gd-before-caller-fix`（`8b646847…`）、`usb4gd-before-duration-fix`（`867cf54c…`）、`usb4gd.init-before-phase5`（只注册时代 `aeb623df…`）。

**注意：数据库已迁移到 v3，早于 Phase 5 的二进制无法打开 v3 库**，简单换回旧二进制不是完整回滚。需要退回时须同时计划保留 `call_records` 与短信数据（导出或用支持 v3 的版本）。
