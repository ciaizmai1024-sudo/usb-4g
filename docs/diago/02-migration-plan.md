# Diago 网关迁移计划与验收门槛

## 原则与目标拓扑

保持运行中的 `smsatbox-bridge` 为唯一 AT owner；不能让 Go、smspub 服务或设备自动发现器抢占 AT。新开发均在独立分支与新 Go module，保留原 sipgo echo 原样作回归。公网目标为 **Pi 作为 UAC 主动 TLS 注册到云 PBX/SBC，iPhone 亦向同一服务注册，媒体通过云中继，SRTP 双向强制**。不依赖 Tailscale 或 iPhone VPN；若云端解密再加密，信令/媒体为逐跳而非端到端加密，必须信任并保护云端。服务商流量/录音/计费与隐私需评估。

公网 SIP REGISTER 解决不了 SIP 寻址、双向来电授权、RTP 中继或 APNs：在 CGNAT 下必须实测 SBC 信令 flow/保活/重注册及 RTP relay；iPhone 后台到达依赖具体客户端/推送服务和 PBX APNs 策略，不能假设通用 PushKit 可用。配置禁止匿名转接、请求目的号码白名单、单线/单次/最长时长，任何认证失败或 SRTP 降级均关闭。TLS 验证 CA、hostname、有效期，故障不能以跳过验证修复。Wi-Fi/以太网/模块数据接口由现有 OS 路由决定，测试时只观察网络变化，不修改 APN、PDP、AP、路由或防火墙。

## 阶段与逐项验收

0. **恢复可靠性**：对独立供电、USB 线和接头进行检查；持续记录欠压及 USB 枚举，稳定性由实际窗口验证。USB loss 设置可见 `hangup_unconfirmed` / `audio_restore_unconfirmed`，不自动重拨或声称电话结束。
1. **依赖和审计**：锁定 Diago tag 及真实 API；构建 armv7/arm64、依赖许可清单、安全审计；snapshot 回退和原 SIP echo 测试。当前部分完成，详见审计和测试报告。
2. **AT broker**：在桥内部单线程有界排队，利用受保护 Unix socket + OS peer credentials、明确 command schema/白名单、请求过期及 owner 死亡处理。处理 SMS 提示→载荷→最终响应、URC 多行和 `+CMGS` 无 OK；从协议证据确认同步边界，否则禁止电话控制。PTY 模拟/fuzz、SMSATBOX 全套、进程崩溃与 USB 热插拔后，再由用户授权维护窗口逐项验证；保持完整原部署回滚与 SIM 备份。
3. **Diago SIP 层**：先 loopback 内模拟 SIP UA + Registrar/PBX，验证真实 DialogMedia API、注册 challenge/续期、重复请求、late 2xx/ACK/BYE、CANCEL、不可达和源认证。分离 diago 对话生命周期与假蜂窝控制器；不能开放真实号码。
4. **模拟音频**：将 ModemAudio 的双工假设备接入 returned `DialogMedia` 编码 payload + PCMU codec，明确 20ms 时间源、重采样、bounded queue、丢包/抖动、channel 方向、取消/USB 关闭。测试所有清理错误并可观测；研究 RTCP、RFC4733 DTMF 的 codec 协商及去重。只凭能量或循环回声不判语音可用。
5. **受限真实 LAN**：复核固件和诊断权限、AGPL 集成边界、运行时 RAM 写入/恢复、唯一诊断 owner，默认禁止电话，明确授权单次号码和方向、最长时长、对端手动挂断；先模拟每个失败路径，再实测同一通话内双向语音，用户分别确认方向与可懂度，不保留音频。完成后恢复并验证短信服务。
6. **云端公网**：先分别验证 TLS、证书拒绝、SRTP、SBC 注册/续期/连接保持、NAT relay、匿名呼叫拒绝、地址变化/重新注册，最后授权真实呼入/出；验证 iPhone 锁屏/后台推送、网络切换、资费和掉线行为。不得采用裸 UDP 明文公网 SIP 作替代。
7. **性能**：ARMv7 和 ARM64（原生分别测试）、CPU/RSS/最大内存、音频延迟、RTP 丢包/抖动、含断网/重启的长稳，监控供电。复用缓冲、限队列、避免忙循环和敏感日志；Pi 3B 独立基准不可与生产流量混淆。

## 失败处理与回滚

- 不写 Flash、NV、IMEI、射频校准；私有音频只在明确授权下、确认固件和受限 RAM 地址后实验。不得发 `AT+LOG=11,0` 等持久设置。
- SIP、媒体、AT 的 deadline/取消和清理必须独立：一个失败仍尝试停止音频、hangup、关闭 SIP；分别报告失败，不自动假定成功。断 USB 时让对端人工挂断并留待审计。
- 当前新模块不部署服务；回滚只需停止未来的实验进程（当前没有）并 checkout 本地 `main` 基线。生产 `/opt/smsatbox/` 和 systemd 未被本分支改动；如果将来授权更新，先备份二进制、bridge、unit 和数据库，保存哈希，演练按顺序恢复两个 unit 并验证 SIM 保留。
- LAN 和公网验收均须获得具体通话授权；短信发送另需授权，不可用定时任务无监督拨号。
