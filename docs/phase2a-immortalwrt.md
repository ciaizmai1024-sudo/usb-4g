# Phase 2A：ImmortalWrt 只读统一网关实测

目标 `172.22.22.1`，Linux `6.18.60`、`aarch64`。通过已有 SSH 主机密钥及批处理登录。没有改动网络、服务、防火墙或启动项。测试前扫描 `/proc/*/fd` 未发现目标 USB 节点或 ttyUSB/ttyACM/cdc-wdm 持有者，sysfs 未发现相关已绑定接口驱动；这是启动前快照，不代表可以停用或抢占后来启动的业务。预检未发现 `15064/18898` 冲突。

| 核对项 | 实测 |
| --- | --- |
| 二进制 | `9502880` 字节，上传前后 SHA-256 均为 `347d4285f52408d50b837ed9907961b5a6d67981ca3cf0ec56d02e459de3dea4`（Phase 1C `cmd/usb4gd`） |
| 设备 | ML307A `2ecc:3012`，拓扑 `1-1`，`/dev/bus/usb/001/005`，初次采样和测试结束后均为设备号 5 |
| 内存/存储 | `free -k` 可用 RAM 417296 KiB；`/tmp` tmpfs 可用 441068 KiB；`/overlay` F2FS 可用 1802772 KiB；`/mnt/mmcblk0p19` ext4 当时已挂载，可用 19695680 KiB。没有通过重启验证挂载持久性 |
| AT/CLCC | `usb4gd -config config.json`，`mode=usbfs`，两监听均为 loopback；首次 `/status` `modem_ready=true`、`broker.state=connected`、`generation=715c768804e35d7d5db710d0`。这是统一 Hub 完成 AT final 与空闲 CLCC 后发布的状态；不是运行独立 Probe |
| 空闲保持 | `timeout -s TERM 2400` 从路由器 UTC 17:46:13 至 18:26:13，网关 summary `uptime=40m0s`，正常进入 shutdown；没有持续记录全程每秒指标 |

## 资源与方法

`/proc/<pid>/status`：约第 41 秒 RSS 12020 KiB、VSZ 1268036 KiB、9 线程；第 144/155 秒 RSS 14096/14184 KiB、VSZ 1268364 KiB、10 线程。近邻 `/status` 的 `runtime.NumGoroutine` 为 16，`/proc/<pid>/fd` 计数两次均 8。40 分钟退出时日志进程用量 `rss_kb=14632`；VSZ 是虚拟地址空间，不能当 RSS。

10 秒样本用 `/proc/<pid>/stat` 用户+系统 tick 增量 17，`/proc/stat` 四核聚合 tick 增量 3971，单核口径 CPU 约 `17×4/3971×100=1.71%`，含两次状态采集。退出累计 CPU 40390 ms / 2400 s，平均约单核 **1.68%**，低于多数日用负载，但**未达建议的 1%**；未分析具体消耗原因。拨号、SMS、RTP 均未运行。

## 待实机补测

本次未收到操作方拔插动作确认：A2 无设备启动/动态接入和 A4 拔插/新代次/恢复耗时均未验收。A5 的重复拔插后 fd/goroutine 和 24 小时 soak 未测。测试 PID 已退出；临时目录 `/tmp/usb4gd-phase2a.lokeKc` 留作只读证据，未安装 procd。下一维护窗口可用该目录内配置重启临时实例，先从无设备启动，隔离管理链路，再由操作方插入/拔出；每秒记录 UTC、sysfs busnum/devnum、`/status` 状态/代次和 `/proc` 指标。24 小时建议每 60 秒采样资源及采样失败次数，并在用户指定的空闲时刻重复热插拔；不得用路由器重启替代。

没有真实短信正文访问、发送、删除、拨号或诊断操作。以上 40 分钟序列仅对应 Phase 1C 二进制。

## 带 SQLite/Web 的 ARM64 构建：补充短测

在 `/tmp/usb4gd-phase2-db.icLgoP` 重查设备所有者及端口，临时 DB 为 0600（没有生产数据），测试后 TERM 并确认 `db-check` 为 `ok`。仅启用 monitor-only，未启用 Web 登录监听之外的远程访问；测试配置实际只挂 `/status`。

- 中间构建 SHA `7ae63909de7212e1bab44fbefa7ca9e7f0319f1653a2620f6cc490236c292adc`：用不存在的匹配拓扑运行约 5 秒，得到 disconnected、无可用代际，13 goroutines、9 FD、9 线程、最后瞬时 RSS 14372 KiB；这是**无匹配设备**实测，不是真正拔出。在实际 `1-1` 上另启动约 5 秒，同一构建得到 connected、17 goroutines、10 FD、9 线程、RSS 13856 KiB。
- 最终构建 SHA `005d20060993426d7519810f1122dd3314ea6e84fa913e287efb3cbe057f2b59`：在 `1-1` 的 `/dev/bus/usb/001/005` 上确认 `modem_ready=true`、generation `179fffd73465ee10d7d0c04c`，2 秒点 `/proc` RSS 13816 KiB、VSZ 1272448 KiB、10 线程、10 FD，`/status` 17 goroutines。正常 TERM 后 DB 完整性通过。没有为最终二进制运行 40 分钟；没有用这几秒的 CPU 数据宣称稳定空闲负载。

以上补测没有代替操作方物理无设备启动、同进程重枚举及 24 小时稳定性测试。所有测试进程都已退出。
