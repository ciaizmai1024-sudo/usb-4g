# Go Broker 客户端连接对端凭据（隔离阶段）

Linux Unix socket 请求在发送任何 JSON 之前，从已建立连接读取 `SO_PEERCRED`，默认匹配客户端有效 UID；可显式指定 UID，或同时指定事先信任的 broker PID。测试覆盖错误 UID/PID 不发送请求，正确 PID 的 Python PTY broker 与 Diago 集成通过。非 Linux 构建 fail closed。没有升级任何依赖；`golang.org/x/sys` 已在原 go.mod 中。

这不是完整信任链：同 UID 进程仍可冒充；指定 PID 可能复用；默认同 UID 也不适合 root 下互不可信的进程；socket 目录所有权、运行身份、设备 generation、请求 lease 和服务重启恢复仍须完成。`cmd/brokercheck` 现复用该客户端、默认校验同 UID 并可指定 PID，且对状态字段缺失 fail closed；仍不可用于生产信任决策。真实设备仍由 SMSATBOX 桥独占，PTY 限制未更改。

ARMv7 CGO=0 全套 Go 测试和 23 个 PTY 测试通过。`docs/diago/08-broker-client.md` 关于完全缺少客户端 SO_PEERCRED 的描述已被本报告更新，其余生产限制仍成立。
