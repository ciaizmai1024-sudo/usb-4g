# 第二阶段硬件音频与隔离测试记录

## 供电/设备检查（2026-12-07 19:32）

`throttled=0x50005`：bit 0 当前欠压、bit 2 当前降频；高位 bit 16/18 表示自启动以来曾欠压/降频。57.5°C，空闲内存当时约 300 MiB，可用约 542 MiB。采样是瞬时值，不能代表整个通话窗口。当前 boot kernel 日志显示 19:02 和 19:13 ML307A 从 USB 树反复断开、经 Boot Port 重新枚举到正常接口；USB 端口从以前 `1-1.2` 变为 `1-1.4`，不要硬编码路径/ttyUSB 编号。by-id 可根据设备/接口稳定定位，但设备掉线时链接消失，且不能单独证明设备 generation 未变；需同 USB 父设备、接口号和 devnum 校验。以上观察未证明欠压是断连的原因。当前禁止真实电话、诊断操作和长期压力测试。

## 实际代码与证据

上游 `smspub` commit `f917fa2e6b13a95a8a41e29eaa3cdf5894c78863` 的 `internal/voice/{device_linux,pcm,uplink}.go` 实现 USB interface 04 的私有诊断记录接收及 runtime audio RAM 写入；已原样连同单测复制到 `experiments/diago-gateway/internal/smspubvoice/`，附上 AGPL-3.0 LICENSE 和出处。上游 `OpenDuplex` 以同一 diagnostic owner 同时运行接收/写入 pump，有限 10 帧上行队列；`Resolve` 通过 sysfs 关联 AT 和诊断接口，不触碰 RNDIS。握手及音频 RAM 均为写入，不是标准 USB Audio 或厂商稳定 ABI。它不拥有 AT，而由调用者提供串行化的固定地址 firmware 查询；生产 Broker 尚不存在。

实测：一次电话使用上游 `uplinkcheck` 生成 300 帧 4 kHz 测试音，对端确认听见；另一次使用 `tools/diagpcm.py` 把 diagnostic 接收写 WAV，用户确认语音播放。前者不是实时麦克风验证，后者经文件录音；**同一通话的双向并发从未实机验证**。`+CMGS` 和 AT 独占、USB 断连与 RNDIS 共设备造成的冲突尚需完整回归。采集 16 kHz、16 bit little endian、双通道，每 20 ms 320 samples/channel；诊断 payload 前两段为平面数据，上游 extractor 转为交错 1280 字节。注入 4 kHz、16 bit little endian、单声道，20 ms 为 80 samples/160 字节。左右通道的具体上下行意义未知，不允许自动选择通道。

## 新代码及限制

- `modem_audio.go` 封装上游 `OpenDuplex` / Decoder / Extractor / Enqueue；`Capture` 和 `Inject` 分离，支持 context、读取上限、设备 Close 及恢复错误上报。上游生命周期 context 取消会停止写队列，但调用方仍必须显式 Close 并检查恢复结果。假 stream 测试通过；真实适配器**从未真机运行**。布尔授权标识仅为防误操作，不是安全边界；未来必须通过不可伪造的 Broker call lease 校验后才可调用。现阶段没有可运行的 gateway 调用该函数。
- 上游 Duplex 入队限 10 帧、溢出丢旧帧，但没有溢出计数；原始队列可丢块；完整延迟、丢包、信道映射和实时双工仍待完善。
- `audio_bridge.go` 接受 Diago `DialogMedia` 的 encoded PCMU，显式解码、8→4 kHz 有滤波降采样，上行由上游 20 ms tick 消费；采集 16→8 kHz、PCMU 编码交给 Diago 自有写时钟。假设备全双工和取消测试通过；尚未进行真实 SIP 媒体连线验证、Wireshark 验证节拍或用户音质验收。`WithAudioReaderJitterBuffer` 显式 3/10 帧，上游在缺包时跳过，底层上行空队列填静音；丢包计数和超载统计尚未从上游 API 暴露。
- `atbroker.py` 是可独立运行的 **PTY-only 测试 harness**，拒绝 `/dev/ttyUSB*`，Unix socket 用 `SO_PEERCRED` 和 0600，只实现 fake `call.status` / `modem.status`。它会对删除及组合命令返回 ERROR，不伪造 OK。电话控制、订阅、生产重连和真实设备均禁用；不兼容直接替换当前 bridge。遇 `+CMGS` 即进入不可自动恢复的歧义状态，拒绝新事务；不会以固定延时或后到的终止码猜测同步。隔离 PTY 模拟仅是初步验证。
- `call_state.go` 是 token 防串线及单通话模型，不发 AT，不等于完整蜂窝/SIP 状态机。sample JSON 仅说明目标参数，无执行程序或真实模式可选。

## 实机前缺口及风险

1. 完成受控生产 Broker（短信完整事务、URC、多行、恢复、进程死亡、事件订阅、授权、短信过滤、持久状态、故障回滚），特别是 `+CMGS` 无 OK 的安全同步；不是通过 bypass 锁或独占第二 AT 口解决。
2. 正确处理上游 AGPL 与全部依赖许可证，确认可分发策略。需安全审计固件匹配、所有写地址、会话 token 和 cleanup，且在稳定供电后重新独立授权测试；USB 丢失可能无法停止通话或恢复音频 RAM。
3. 完整 Diago SIP 注册/鉴权、CANCEL/BYE、call lease、拒绝/超时、RTP 计数、丢包/过载、网络绑定、Linphone 配置，以及真实 LAN 端到端并发验收均未完成。未启动 5062、未部署 systemd、未触碰已有配置。
4. 回滚：本次均未修改正在运行的桥；新分支开发可回到本地基线 `65aa56a`。任何未来生产切换必须先备份/校验服务、数据库及 SIM，单独取得授权，并准备回滚现有 `/opt/smsatbox` 服务与 SMSATBOX PTY 链接。
