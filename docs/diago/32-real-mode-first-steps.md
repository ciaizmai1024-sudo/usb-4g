# 真实设备模式第一步（尚未拨号）

## 已实现（只影响实验程序）

`atbroker.py` 增加显式 `--real-device` 模式，且必须同时给出 `--acknowledge-real-device` 和唯一一次性号码：

- 路径必须解析为字符设备，`/dev/pts/N` 仅测试隐藏开关可放行；
- 打开时获取 `flock(LOCK_EX|LOCK_NB)`，已有 AT owner 时直接 `device busy` 退出（退出码 3，不再打印 traceback）；
- 记录设备身份：解析后路径、`rdev`，以及 sysfs USB 拓扑（本机当前 AT 口为 `ttyUSB2`，拓扑尾段 `1-1.4:1.2`）。任何请求前、写入 ATD 前及 owner 清理前都会重新比对；不一致即 `device generation changed` 并锁死，不猜测重连后的状态；
- 仍未实现：SMS 初始化与短信应用协议、接听、通用 AT、事件订阅、生产切换与回滚。

`real_preflight.py` 是只读预检：输出脱敏后的设备身份（不打印 by-id 名称中的模组序列号），再报告端口锁是 free 还是 busy；不发送 AT，不启动事件循环。

## 真机只读验证结果

针对当前 AT 口 by-id 路径执行预检，实际输出为：

```json
{"lock": "busy", "path": "/dev/ttyUSB2", "rdev": 48130, "resolved_from_requested": true, "usb": "1-1.4:1.2/ttyUSB2"}
```

退出码 4：现有短信桥的 `flock` 阻止了第二个 owner。短信桥与 SMSATBOX 仍 active，桥进程 PID 未变（启动于本轮之前），`/run/usb4g-preflight.sock` 未残留。本轮**没有向真实模组发送 AT，没有拨号，没有切换生产服务**。

这证明“单 owner”防护在真实设备上有效，也说明要真实拨打 `10010` 必须安排受控的交接窗口，而不是并行接入。

## 下一步（真实呼叫仍被阻塞）

1. 在 broker 内实现与现有短信桥等价的 SMS 初始化及 `AT+CMGS` 应用协议，保证交接后短信仍能收发，并保持 `AT+CMGD` 阻断。
2. 定义可审计的交接/回滚程序：停止 SMSATBOX 与桥、启动 broker、验证短信与网络、失败即恢复原桥。必须单独获得授权。
3. 把 Go 侧 `brokerCell` 接到可运行的 LAN SIP 服务，绑定真实接口与已审查认证，再处理 `OpenVerifiedAudio` 的音频接管与恢复。
4. 真实通话仍受未定 `+CMGS` 同步边界、CLCC→ATD 之间的来电竞争、掉线后挂断不可确认以及供电历史标志（当前 `0x50000`）影响。

测试：隔离 PTY 与真机模拟共 47 项（Broker 42、预检 5）、ARMv7 CGO=0 Go 全套通过。以上均为实验实现，不构成部署许可。
