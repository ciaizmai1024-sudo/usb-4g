# Diago → PTY 假模组端到端（非真实电话）

2026-12-07，`TestBrokerCellWithActualPTYHarness` 将以下组件实际连接，所有 SIP/RTP 均为 127.0.0.1、调制解调器是临时 PTY 假进程：

```
Diago UAC → Diago UAS → OutboundCoordinator → Go BrokerClient
          → Unix socket → PTY-only Python Broker → 假 AT 模组
          ↔ AudioBridge ↔ 假 ModemAudio
```

模拟目的地为 `10010`；测试完成一次性请求、CLCC 空闲预检、ATD、CLCC 活跃、两个方向各一帧 PCM/PCMU、SIP BYE、CHUP、最终 CLCC idle。没有访问蜂窝网络，也没有使用真实麦克风或设备。Go 测试及 Python PTY 11 项通过；一次 sipgo UDP 引用计数 warning 重现，仍待分析。用户真实呼叫授权不能使模拟测试变成真实呼叫。

Python Broker 增加必须显式配置号码的 fake-PTY-only 一次性 dial/hangup，处理 `NO CARRIER` 之后仍等最终 OK，阻止预检期间观察到的来电。**不能部署到真实设备**：明确拒绝所有非 `/dev/pts/N`，没有不可伪造的 call lease、进程死亡后呼叫清理、短信全协议及身份隔离；CLCC 与 ATD 间网络仍可来电，预检不能保证原子性。掉线/CMGS 歧义不会猜测同步。正式服务需要设备同源校验、安全维护窗口和受保护持久状态，保留既有 SIM/短信桥。

未完成可运行的认证 LAN SIP 服务、真实 Broker、实际 PCM channel 选择、真实软硬件故障恢复。不存在公开端口或自动拨号；本轮服务未重启，仍由既有短信桥独占 AT。
