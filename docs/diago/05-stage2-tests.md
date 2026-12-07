# 第二阶段离线测试报告（2026-12-07）

## 验证结果

| 项目 | 结果 | 范围 |
|---|---|---|
| Pi 当前供电 | FAIL | 多次采样 `throttled=0x50005`，当前欠压+降频。19:02/19:13 设备断连并重新枚举；禁止实机通话与长时间压力。 |
| 已有 SMSATBOX/SMS | PASS 63 项 | 假串口/脱敏离线测试；未读取、发送或删除真实短信。 |
| 旧 AT scheduler | PASS 8 项 | 原有纯模拟。 |
| 新 AT Broker PTY | PASS 7 项 | 模拟串口独占、CMGD/组合拒绝、串行、CMGS 模糊状态禁入、短信续行隔离及禁用电话方法。仅假 PTY，非生产 broker。 |
| 真实音频适配 | 模拟 PASS | 封装与字节序、20ms 帧、cancel/close/错误测试；smspub 原样复制的单元测试通过。未实际打开 diagnostic/AT。 |
| Diago PCMU 双向桥 | 模拟 PASS | 假编码读写和假 ModemAudio 的并发帧与 cancel/cleanup；尚未测试真实 Diago dialog/RTP、时钟、丢包或真实音频。 |
| 呼叫状态机 | 模拟 PASS | 单线 token、来电/去电状态、过期检测和 uncertain 锁定；未集成真实 AT/SIP，超时必须由调用者执行。 |
| ARMv7 / no CGO | PASS | `GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0 go test -p 1 ./...` 当前模块及 vendor voice 测试；非实机电话。 |
| Go race | UNSUPPORTED | 本机 32-bit `linux/arm` 不支持 `-race`；需在 linux/amd64 或 linux/arm64 + CGO 环境运行。 |
| 旧 sipgo Go 回归 | 本轮超时 | 45 秒构建/测试超时；不能声称失败或通过。第一阶段 26 项通过。当前欠压，未反复加压。 |
| 公网/TLS/SRTP/真实 SIP 呼叫/短信并发 | NOT TESTED | 用户明确本阶段不启用公网；生产配置未改。 |

`go mod verify` 通过，Diago 依赖未升级。上游 voice 七个 Go 源及测试文件逐字节比较与 pin commit 本机原件一致；其开源许可及本轮新增 adapter 的 AGPL 影响见目录 LICENSE/UPSTREAM。私有音频仅有历史单向实验的用户确认，不能转化为实时双工通过。

性能：本轮没有测真实 CPU/RSS、时延、丢包、队列压力或长时间稳定性，也没有做旧新可比性能测试；在当前持续欠压环境不得进行长时间负载测试。第一阶段 codec 微基准仅作单帧编码参考，不代表网关性能。

## 离线复现

```sh
cd experiments/diago-gateway
python3 -m unittest -v test_atbroker
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 GOMAXPROCS=1 go test -p 1 ./...
```

先确认运行在可信隔离环境；`OpenVerifiedAudio` 绝不能当成模拟函数调用，它会通过 USB 写管理消息和运行时 RAM。测试 fake stream 不打开该函数。实机验收还需要稳定供电、审核协议、明确授权、受控 AT owner、可证明挂断恢复和 iPhone 双向用户确认；未完成之前不得启用真实模式或替换生产桥。
