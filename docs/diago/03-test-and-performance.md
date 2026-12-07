# 本轮测试、性能和未测项（2026-12-07）

## 测试结果

| 项目 | 结果 | 范围 |
|---|---|---|
| 旧 Python SMS 测试 | PASS，63 项 | 创建该 Git baseline 前在脱敏快照中执行；合成 PDU/假串口，无设备操作。 |
| 旧 sipgo 实验 | PASS，26 项 | baseline 前测试，包括 loopback SIP 回声；不等于 Diago 或真实蜂窝。 |
| 旧 AT Scheduler | PASS，8 项 | 纯模型，无实际桥接。 |
| Diago v0.42.2 | PASS，3 项 | Pi 3B armhf 原生 armv6；PCMU 编解码、格式/通道选择、codec 限制；另有编译期 v0.42.2 DialogMedia 方法签名检查。 |
| Diago ARMv7 | PASS | `CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go test -p 1` 在 Pi 原生运行同一测试，非对话/实际音频验收。 |
| Diago ARM64 | NOT TESTED | 在 32-bit armhf 用户态使用 armv6 Go 交叉编译，多次分别超时（300s、210s、150s），未产出二进制；没有 arm64 原生运行环境，不能说不兼容或已支持。 |
| 依赖 | PASS，校验和 | `go mod verify`；不是漏洞/许可证全量审计。 |
| 真实 SIP/蜂窝双工、公网、TLS/SRTP、APNs、DTMF | NOT TESTED | 无硬件后端、云配置或真实 SIP 控制；没有自动发起任何通话。 |

ARMv7 首次完整交叉构建超出 480 秒而中断，随后在已部分缓存时低优先级续编译耗时 69.7 秒并通过；数字不是干净构建 benchmark。ARMv6 初次编译超出 240 秒，续编译约 82.6 秒通过。大量 WebRTC/Pion 依赖（尽管本阶段不启用 WebRTC）导致 Pi 编译成本，后续应在 CI 上缓存或交叉构建并原生测试。

## 性能（非常有限）

Pi 3B、Go 1.27.4、linux/arm GOARM=7、`CGO_ENABLED=0`、GOMAXPROCS=1，单次 `BenchmarkPCMUEncodeDecode`，一帧 160 采样从 PCM→PCMU→PCM：**6981 ns/op、0 B/op、0 allocs/op**。这是一次 codec 函数微基准，不含 RTP、重采样、诊断 USB、网络、线程调度或功耗，不能据此推断通话 CPU、时延、RSS 或长稳。无现成等价旧实现 benchmark，**性能对比 NOT TESTED**；端到端 CPU/RSS、音频时延、丢包、连续运行均 NOT TESTED。

执行构建期间多次检测欠压，17:51 和 18:18 发生连续 USB 断连；桥和短信服务之后自动恢复为 active。不能推断编译与供电故障的因果，也不能将快照当稳定性证明。风险：拥塞、热/供电约束、自动挂断或音频恢复不确定。后续应避免在生产 Pi 上进行长时间满载交叉编译。

## 复现

```sh
cd experiments/diago-gateway
export GOTOOLCHAIN=local CGO_ENABLED=0 GOMAXPROCS=1
GOOS=linux GOARCH=arm GOARM=7 go test -p 1 ./...
GOOS=linux GOARCH=arm GOARM=7 go test -p 1 -run '^$' -bench BenchmarkPCMUEncodeDecode -benchtime=1s -benchmem
```

请先提供满足 `go.mod` 的 Go 版本；ARMv7 测试二进制需要 ARMv7 主机执行。对 ARM64 应使用可信构建机、`GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go test -c` 后在 ARM64 用户态原生执行，另执行依赖许可证和安全审计。
