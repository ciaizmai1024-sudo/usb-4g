# sipgo UDP warning：临时插桩结果

在 `/tmp` 复制 sipgo v1.7.2，并通过临时 `-modfile` replace 指向该副本；只加 Go stack 打印，没有修改项目依赖或生产 module cache。回环测试复现时，同一个 UDPConnection 指针先从 `UserAgent.Close → TransportUDP.Close → ConnectionPool.Clear → UDPConnection.Close` 执行硬关闭，随后读取 goroutine 的 `readListenerConnection` defer 调 `ConnectionPool.CloseAndDelete → UDPConnection.TryClose`，计数从已重置的 0 减到 -1，输出 warning。至少此复现实例属于关闭顺序/引用计数异常；不能由此断言所有 warning 原因相同，也不能断言没有其它并发 bug 或资源泄露。

未将试验性改动合并到依赖，未升级 sipgo/Diago。测试环境非 race detector；应在支持 race 的机器确认并向上游提供最小复现，再评估补丁。首次和再次重编临时副本均发生过外层 timeout，重试使用同一缓存后通过；不能把超时简单归因于 sipgo，构建资源/设备状态仍需观察。临时栈包含 loopback 本地端口，不包含电话或短信。
