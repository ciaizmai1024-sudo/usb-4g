# Phase 4G — 受控媒体生命周期接线（离线合成验证）

`scoped_media.go` 把 `StartScopedDuplex` 包装成 `ManagedMedia`，可由 `MediaGuard.OpenFenced` 在持久标记（`internal/mediafence`）之后启动。`Restore` 先停止收发，再写恢复值并读回校验；`Abort` 只关闭传输，不写 RAM。

合成测试（`NewSimulatedDiagnostic`，仅建模固定 RAM 字，不是固件证据）：

- 正常结束：启动后进入播放状态，Inject 成功，Close 后速率、播放标志回到原值并释放传输；**持久标记仍保留**，需独立证明才能清除。
- 授权丢失：Close 返回 `ErrMediaRecovery`，丢失后无新增写入，传输已释放，Guard 保持锁定不能重开。
- 主动停止时被取消的有界 RAM 写入不视为故障（恢复会重写并读回）；状态开关命令被取消仍视为结果未知。

未接入生产 `usb4gd`；Interface 4 的真实 scoped claim 与本适配器尚未在代码中连接，也未部署、拨号或接听。生产保持只注册。

## 真机窗口前仍需

1. 在 `usbfsprobe` 导出受租约约束的诊断传输工厂，接到 `gatewayapp.openModemAudio` 的真实分支，并核验持久目录挂载 UUID。
2. 固件身份校验（`VerifyUplink`）在授权 AT 所有者上执行，结果作为 Arm 前置条件。
3. 提供独立恢复证明的实现（用于 `ClearAfterProof`）。
4. 书面确认测试窗口：设备、号码（不入报告）、两部终端、时限、停止条件和回滚到只注册的步骤。
