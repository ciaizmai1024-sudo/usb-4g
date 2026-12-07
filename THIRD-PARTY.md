# 第三方来源与许可证

- `deploy/smsatbox-multipart.patch` 针对 SMSATBOX v4.1.0、提交 `708d9846e430155c75a53959dff12ecef2095335`；上游 MIT 许可证及版权声明保存在 `deploy/SMSATBOX-UPSTREAM-LICENSE.txt`。补丁不是完整上游程序，部署需单独获取并确认上游源码和许可证。
- SIP 实验依赖 `github.com/emiago/sipgo`、Pion SDP/RTP 等模块；精确依赖及校验见 `experiments/sip-gateway/go.mod` 和 `go.sum`。Diago 试验另锁 `github.com/emiago/diago v0.42.2`（MPL-2.0），见 `experiments/diago-gateway/go.mod` 与 `go.sum`。本包不 vendoring 它们；构建/分发时请分别核实并遵守每项依赖的许可证。
- 私有音频研究参考 fierywing/smspub（AGPL-3.0），本快照没有打包其源码、工具或完整服务，也没有真实音频后端。如果未来复制或链接其代码，请核实适用的 AGPL-3.0 义务并保留出处。
- 厂商手册、SDK 和原始录音/日志未包含。`docs/` 的格式说明不附带厂商手册全文。
- 本项目其余原创代码没有在源目录找到明确的项目许可证；著作权人应在公开分发前选择并添加许可。此说明不赋予额外权利。
