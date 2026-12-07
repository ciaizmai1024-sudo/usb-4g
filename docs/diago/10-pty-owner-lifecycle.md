# PTY 假通话 owner 生命周期

扩展隔离 Broker：记录发起进程 SO_PEERCRED 的 PID 和 `/proc` starttime，以减小 PID 复用误判；限制模拟 hangup 必须来自相同进程。单连接只能有一个未完成请求。fake call 在 owner 进程死亡或 60 秒截止时，等待当前事务边界后进行 fake `CHUP` 和 `CLCC`；只有最终 OK、空 CLCC 且查询期间没有呼叫 URC 才认为模拟线路空闲。测试包括杀死真正的子进程，以及不同进程 hangup 被拒绝。

这是模拟设计验证，不是生产保证。`/proc` 不可用、broker 本身死亡、Pi 断电、USB 拔出、AT 命令超时、CMGS 响应歧义都可能无法执行/确认挂断。为了不破坏 SMS 事务，截止期间的正在进行事务不被中断；一旦状态歧义只能锁定而非盲发命令。客户端身份仍缺乏生产要求的服务端鉴权、长期随机 lease token、设备 generation 和状态持久化。Go 对应 API 不因此成为可部署实现。

2026-12-07 ARMv7、CGO=0 的全部 Go 测试通过，14 个隔离 PTY Python 测试通过；未触及真实 AT/蜂窝呼叫。生产短信桥保持运行。
