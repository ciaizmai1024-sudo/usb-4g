# Phase 4C — USBFS 双接口验收与 SIP 接入

## 4C-1 真机 claim-only 验收

- 起始工作区干净，HEAD `3cf0a3d`，父提交 `ea98519`。Phase 4B ARM64 SHA-256 核对一致。专用 `cmd/usb-diag-check` ARM64 SHA-256 `67cee690f74a738405f6ff5a437a3b4c0d7fd3cb599ec6fe817fd584a1069`，无 DB/SIP，不暴露诊断读写句柄；Broker 只做启动同步及 CLCC 和固定 generation 的 `AT` 检查。
- 业务空闲：网关 READY、无租约/历史任务/排队或发送中短信；验证唯一 USB owner，Interface 4 未绑定。私有快照写入 `/tmp/usb4g-phase4c.ePnMNJ/`。停止原 procd 网关后检查无 owner，再启动验收工具。HTTPS 代理未停止；测试期间其后端短暂不可用。
- 测试拓扑 `1-1`，VID/PID `2ecc:3012`，bus 1/dev 13，测试 generation `128519e2e981485ec6774b3e` 不变。三轮各为 `AT OK → claim 4 → AT OK → release 4 → AT OK`。零失败，无 errno；未向 4 发 OUT 或 IN、未解绑、reset 或物理拔插。验收退出时 2/4 均已释放，bus/dev 不变。
- 短样本：仅 Claim 2 时 FD 6、goroutine 8；同时 Claim 4 时每轮 FD 7、goroutine 9；每轮释放后 FD 6、goroutine 8；退出 FD 5、goroutine 3。RSS 6,880 → 7,172 KiB，CPU 累计 26 ms。三轮无 FD/goroutine 累积，不能替代长期负载验证。原生产 UID/配置未改，原服务恢复 generation `d69f108b4c26255fe6ee981a`。

## 4C-2 LAN SIP，只注册

最终 procd `usb4gd` 指向 `/mnt/mmcblk0p19/usb4g/releases/phase4c-290188c/usb4gd` 和同目录 `config-sip-lan.json`；旧 `/mnt/mmcblk0p19/usb4g/config.json`、旧二进制和 `usb4gd.init-before` 保留。HTTPS 证书、进程与端口不变，Web 权限与 V2 不变。`/status` 仍只在 loopback。USBFS 生产只占 2，4 未绑定。新 generation `38761b9ac1f3260c64bcc8a2`，短样本 RSS 16,524 KiB、FD 13、goroutine 19、线程 10、CPU 累计 1,260 ms/72 s。

| Linphone 手动添加 SIP 账户 | 值 |
| --- | --- |
| Transport | UDP（不是 TCP/TLS） |
| SIP server / proxy | `sip:172.22.22.1:5060;transport=udp` |
| Identity | `sip:wubin@172.22.22.1` |
| Username / Realm | `wubin` / `usb4gd`（realm 通常自动学习） |
| Password | 部署目录下的私有 `sip-wubin.secret`，不写入日志和文档 |
| 注册有效期 | 客户端可设 300 秒，服务器上限 300 秒 |

初次验收使用 UDP 15064，随后改为 UDP 5064，现为标准 SIP UDP 5060；在现端口复验 Digest 注册/注销均返回 `200`。端口修改前的配置存于 `phase4c-290188c/config-sip-before-5060.json`；随后账号更新为 `wubin`，更新前配置存于同目录 `config-sip-before-wubin.json`，新账号在 5060 复验成功。仍为只注册模式，未启用真实通话或诊断音频。

只接受 `172.22.22.0/24`。通过 LAN 测试客户端完成未认证 `401`、Digest `200`、请求 600 秒被限制至 300 秒、只注销测试客户端自己的 Contact `200`。初次测试的一个 Contact 随 300 秒自然过期，未使用全账号清除。未操作手机 Linphone；当前允许注册/注销，禁止拨出和接听。没有开 WAN、端口转发或改防火墙。TLS Web 独立于 SIP；Digest 不加密 SIP/RTP。

配置字段 `sip.registration_only: true` 可作为明确的只注册边界；USBFS 真实通话另有独立硬禁用。账号由现有 `sip.user/password_file` 或 `sip.accounts` 管理，存私有密码文件；不用 Web 密码。`register_max_expires` 可选，默认 120 秒；`rtp_port_min`/`rtp_port_max` 为 Diago 进程级范围（部署配置 20000–20031，包含 RTCP，当前只注册不分配媒体 socket，未开放媒体端口）。需要换范围时重启，不运行时重配。`tailscale_only` 要求绑定 `tailscale0` 上的实际 IPv4，可信来源 CIDR 也必须属于 `100.64.0.0/10`；按需使用客户端 `/32` 和 Tailnet ACL，不将 WAN 的 CGNAT 当作 Tailnet。本机未发现 `tailscale0`，不启用、不声称真机验证。

## 测试、数据与回滚

- 两个 Go 模块 `go test -count=1 ./...`、`go test -race -count=1 ./...`、`go vet ./...` 通过。现有模拟媒体双向 PCMU、CANCEL、BYE、多账号 Digest、模拟 SMS 与通话共存专项通过。未在路由器发 INVITE 或启动媒体。
- 正式库与新的 Online Backup `backups/pre-phase4c-sip-20261213T063108Z.db` 都为 v2、`integrity_check=ok`、50 物理记录/31 逻辑消息。备份 SHA-256 `55a8ab59283d124ca21f49c0bc95f2139f9ae852056d52be169fc6c538381080`。HTTPS 使用既有证书验证成功，首页是 V2，未经认证的短信 API 返回 401。
- 最新 ARM64 网关：`/tmp/usb4g-phase4c.J2jgWN/usb4gd-linux-arm64`，SHA-256 `68723c0d99e853a43f148c944f48707786bab21461bfb693f80c50b06f3f2b64`。`CGO_ENABLED=0`，AArch64 静态，无 ELF dynamic section 或解释器，路由器运行进程哈希一致。
- 回滚：停止 `/etc/init.d/usb4gd`，将 `phase4c-290188c/usb4gd.init-before` 恢复到 `/etc/init.d/usb4gd`、权限 0755，再启动并核对 USB owner、loopback Web/HTTPS 和 SQLite。不动数据库、证书、密码、HTTPS 服务。开机链接仍沿用既有 procd，本轮未整机重启。

## 4C-3 私有媒体准备及决策门槛

基于已记录的 `MTSH1S00` 版本匹配，但不能仅凭版本字符串确认符号/版图和传输。旧 tty 路径先做固件/运行时符号和 USB 身份校验，打开诊断设备后有管理握手。私有协议中的读操作用于检查播放/录制状态、计数、采样设置与缓冲分配，以及核验控制变更是否完成；**启动并非只读**，会修改运行时 RAM 的采样率、缓冲、路由控制、播放/录制状态与缓冲提交位置。旧实现没有 NV/Flash 写入设计，不代表任意私有命令无副作用。

旧实现停止发送后尝试停任务、清缓冲、还原速率和标志，再关闭端点。仅离线测试证明该恢复流程在有响应时可工作；设备掉线、超时或未知写入结果会使恢复无法确认。下一阶段必须有明确的故障锁定和状态确认策略，不能把 Release、重启主机或版本匹配当作模组状态已恢复的证据。

历史下行名义 s16le/16 kHz/单或双声道、20 ms 320 样本/声道；历史上行 s16le/4 kHz 单声道、20 ms 80 样本；SIP 为 PCMU/8 kHz 单声道。分别核实上下行信号的源、方向、实时性、声道、帧长度与时钟；记录静音、丢包、补帧、延迟、回声和超时，不记录真实通话内容。历史下行静音/窄记录与诊断超时仍未解决。真正验收需双方独立确认可辨识音频，验证受控呼出、独立呼入、接听/挂断与空闲/租约释放。先提交测试目标、时限、影响、回滚和授权请求，未授权不启动诊断媒体、不拨号，不因超时重试。
