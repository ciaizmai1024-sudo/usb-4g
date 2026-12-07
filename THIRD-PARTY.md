# 第三方来源与许可证

- `deploy/smsatbox-multipart.patch` 针对 SMSATBOX v4.1.0、提交 `708d9846e430155c75a53959dff12ecef2095335`；上游 MIT 许可证及版权声明保存在 `deploy/SMSATBOX-UPSTREAM-LICENSE.txt`。补丁不是完整上游程序，部署需单独获取并确认上游源码和许可证。
- SIP 实验依赖 `github.com/emiago/sipgo`、Pion SDP/RTP 等模块；精确依赖及校验见 `experiments/sip-gateway/go.mod` 和 `go.sum`。Diago 试验另锁 `github.com/emiago/diago v0.42.2`（MPL-2.0），见 `experiments/diago-gateway/go.mod` 与 `go.sum`。本包不 vendoring 它们；构建/分发时请分别核实并遵守每项依赖的许可证。
- 私有音频适配包含 fierywing/smspub 的受限 `internal/voice` 源码与测试，固定 commit `f917fa2e6b13a95a8a41e29eaa3cdf5894c78863`，原始 AGPL-3.0 许可证及来源见 `experiments/diago-gateway/internal/smspubvoice/`。没有打包完整 smspub 服务。该适配未经真实硬件验证；分发或通过网络提供服务前应核实所有适用的 AGPL 义务。
- 厂商手册、SDK 和原始录音/日志未包含。`docs/` 的格式说明不附带厂商手册全文。
- 本项目其余原创代码没有在源目录找到明确的项目许可证；著作权人应在公开分发前选择并添加许可。此说明不赋予额外权利。
