# Phase 4F — USBFS 诊断媒体授权边界（离线）

普通 `WithDiagnosticClaim` 仍只 claim/release；现在底层子句柄也默认拒绝诊断 IN/OUT，即使包内代码错误持有句柄也不会提交 bulk ioctl。已有 Phase 4C 真机结果不受此变更影响，本轮未操作路由器。

包内实验接口 `claimDiagnosticScoped` 沿用 Interface 2 已验证的 USB 枚举和打开文件描述，不建立第二个 USB owner。它接受绑定到单个租约的授权判定；有授权才允许 claim，每次 bulk 提交前后检查，已缓冲输入也不进入失去授权的会话。此检查不能撤回已提交给内核的传输。OUT 短写、错误或期间失去授权均不得重放；子端点停用，释放后该父句柄不再允许诊断 claim。Interface 2 不因诊断故障关闭。

合成集成测试在 `MediaGuard.OpenFenced` 持久标记下接入假 ioctl（仅虚构字节、无私有协议命令），验证 OUT 期间租约丢失，或短写与取消同时发生时，都不继续发送、不执行 restore 写入；必须释放并保留故障标记。另验证缓存输入不能跨租约、claim-only 无诊断 I/O。两模块 `test/race/vet` 通过，相关专项 race ×20。

ARM64 静态构建 `/tmp/usb4g-phase4f.OXTVLn/usb4gd-linux-arm64`；SHA-256 `b6555cee2d92310a792e33ca377627dcd33a35280a04e1f9e19765a10926175d`，未部署。

**边界**：`claimDiagnosticScoped` 尚无生产 I/O 调用方；此测试没有运行 ML307A 私有媒体协议，也没有证明真实双向音频。下一步把已有 `smspubvoice` 协议的初始化、合成双向 PCM 和独立恢复读回接进同一离线路径，补齐实际 Broker 租约和固件审查后，再提交真机维护窗口方案。生产保持只注册。
