# Phase 4H — 时限语音窗口（真机验收用）

默认部署不变：统一网关的硬件模式仍是只监控，`call.*` 与 `AT*` 查询被 hub 拒绝。只有配置中显式的 `voice_window`（`enabled`、`not_after` 秒级时间戳）才放开，且必须同时满足（`config.Validate` 强制）：

- `mode=usbfs`、`sip.registration_only` 为 false、`audio.permit_runtime_ram_writes=true`；
- `call.authorized_number` 固定一个号码（每个 USB generation 只允许拨一次）、`max_duration_seconds` 15–120、单次尝试；
- 经 UUID 校验的数据库挂载，`fence_dir` 为同一文件系统上预先创建的私有目录；
- 来电应答次数 `incoming_answers`（默认 1，最多 2）。

## 运行时行为

- `not_after` 之后拒绝新拨号和应答（hub 与网关两层）；挂断、状态、拒接不受限，通话可以结束。
- 每通电话先在授权 AT 所有者上执行固件身份校验，再在持久围栏上 Arm，随后才 claim Interface 4；任一步失败不会碰诊断接口。
- 结束时按 Phase 4G 流程限时恢复并读回。成功后，网关再用 Interface 2 的 AT 只读检查四个固定字（任务字、远端播放、路由、采样率 8000）作为独立空闲证据，通过才清除持久标记；否则标记保留、媒体锁定。
- 每个进程最多自动尝试一次独立证明（用于清除上次遗留的标记）。无法证明空闲则保持锁定，需要人工处理。短信仍是只读。

## 窗口流程（5 分钟，上限 10 分钟）

1. 设定 `not_after` = 现在 + 10 分钟，部署新二进制与 `config-voice-window.json`，重启 `usb4gd`。
2. 先确认 `/status`：`modem_ready`、`voice_window_open`、无租约；macOS 客户端注册成功。
3. 呼出一次（客户端拨固定号码），对端接听后双方各说约定句；记录 `/status.last_call` 的 RTP 计数、`capture_peak`、`inject_peak`、静音帧。
4. 来电一次（对端打给本卡，客户端接听），同样检查。
5. 若采集方向静音，仅在窗口内重启并切换 `audio.capture_channel`（0/1）。
6. 结束：恢复 `config-sip-lan.json`（保留的只注册配置），重启，确认只注册、`dial_allowed=false`、围栏无遗留标记。

## 停止条件

任一方向持续静音、设备重新枚举、`media_fence`/日志出现恢复未确认、单次通话超过上限、窗口超时：立即回滚到只注册；不自动重拨；不触碰 NV 与固件。

## 离线验证与限制

测试覆盖 hub 门控（固定号码、窗口关闭、短信仍拒绝）、配置边界、答复预算、空闲校验、来电 RTP 序号跳变与受控媒体生命周期。

## 真机验收记录（2026-12-13）

- **呼出双向语音通过**：macOS SIP ↔ 授权手机号双方可懂，无明显回声与延迟（`rtp_rx=1025, rtp_tx=1724, capture_peak=31011, inject_peak=29357`），挂断后租约与 Interface 4 释放。
- **呼入双向语音与自动清锁通过**（`devnum=19`，`usb4gd` SHA256 `cee6e4e1166b33c573a49ea360d4968a15aa4f446aecdcf8e81eb36cbaf7b8d3`）：
  - 修复项：`NewModemPCMU` 绕过 Diago 10 包抖动缓冲在来电启动窗口序号跳变后卡死在第 11 包的问题；`BrokerClient` 补齐 `VerifyIdle` 只读地址白名单；`AT+CHUP` 兼容真机 `NO CARRIER` + 尾随 `OK`；`Duplex` 静音槽零字复用 + `command=668` 幂等 3 次重试；`MediaGuard` 恢复超时放宽至 8 秒。
  - 5s 进度与摘要：通话 `17.363s`，两端清晰可懂；`rtp_rx=883 (bridge_in=883, inject_peak=28564)`、`rtp_tx=856 (bridge_out=856, capture_peak=19119)`、`ended_cleanly=true`、`last_error=""`。
  - 挂断后 `RestoreScoped` 与 Interface 2 独立 AT 只读校验 `VerifyIdle`（`ClearAfterProof`）自动通过（`media marker cleared after verified idle proof`），`media-fence/` 无遗留 `restore-required`，`devnum=19` 未重枚举，Interface 4 释放，随后网关已按流程恢复为只注册配置（`dial_allowed=false`）。
