# Phase 3A：统一网关物理热插拔

2026-12-13（路由器 UTC）操作方实际拔插 ML307A；单个 `usb4gd` PID 14537 从无模组启动至测试结束，中途未重启。测试是只读 USBFS monitor-only，没有读取、发送或删除短信，也未安装服务。临时配置、随机凭据和数据库仅存路由器 `/tmp/usb4gd-phase3a.doHjMI`；数据库只放测试数据。启动前检查目标 VID/PID 不存在及 loopback 端口未占用。二进制 SHA-256 `005d20060993426d7519810f1122dd3314ea6e84fa913e287efb3cbe057f2b59`。

| 时间 UTC | 操作与逐秒采样状态 | generation |
| --- | --- | --- |
| 03:00:43 | 无模组启动，disconnected，Web HTTP 200 | 无 |
| 03:01:16 | 首次观察到 2ecc:3012 bus 1 dev 7，connected/ready | `021b635327bdc2daee0bbd68` |
| 03:09:18 | 第一次拔出后 absent/disconnected | 最后代次仍显示作历史值 |
| 03:10:34–35 | 再插入 dev 9，首见目标节点至 reconnected/ready | `32699ceef3ff48bc74a8cef0` |
| 03:11:02 | 第二次拔出后 absent/disconnected | 同上 |
| 03:11:27–29 | 插入后先出现 2ecc:3004 dev 10，随后目标 3012 dev 11、ready | `c1ce0b1a703f5a339e2e73b8` |
| 03:11:52 | 第三次拔出后 absent/disconnected | 同上 |
| 03:12:11–13 | 插入后先出现 2ecc:3004 dev 12，随后目标 3012 dev 13、ready | `cc6c826e8416c93d7d62864a` |

第二次与第三次分别从首次观察到的临时枚举 3004 到目标 ready 约 2 秒；第一次重新插入从首次观察到目标 3012 到 ready 约 1 秒。采样约每秒且存在调度偏差，并非从物理接触开始的精确延迟。初次 3012 出现与 ready 在同一个样本中，不得宣称零延迟。`generation_changes=3`。原进程使用 USBFS 打开并 claim Interface 2，只有 AT 同步和 CLCC 检查通过后才发布 ready；实际结果验证该就绪路径，没有单独输出每条 AT 报文。

Web 首页在无设备、每次断开和重连后均返回 200；同一进程持有数据库直到正常关闭，关闭后 `db-check` 返回 `ok`。本测试未在拔插期间写读业务消息，因此不证明真实短信持续性。重连后 FD 10、goroutine 17；拔出后 FD 9、goroutine 13。03:12:22 RSS 18496 KiB、线程 11。采样持续请求状态且短时 Web 请求，资源与纯空闲不可直接比较。11m50s 退出 summary `cpu_ms=11860`，约单核 1.67%，含采样；不是 24 小时稳定性验收。

原始证据：路由器 `/tmp/usb4gd-phase3a.doHjMI/{samples.log,gateway.log}`，本机 `/tmp/usb4g-phase3a-evidence/` 副本；均为临时文件，系统清理后可能消失。samples SHA-256 `fa9747158286d9d64bc12a35e69238c864812733266c8e31175578c94df735bd`，gateway log SHA-256 `b709d4400be8ab69f388c022effcc9956d05f4b555b7f740458e6e34c741376d`。测试进程已 SIGTERM 退出；未修改服务、网络或防火墙。无真实短信、诊断或电话业务测试。
