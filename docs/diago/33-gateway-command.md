# 可运行的 LAN 网关命令(cmd/gateway)

`experiments/diago-gateway/cmd/gateway` 现在是**可执行程序**,不再是只有测试的库。

## 三种模式

| 模式 | SIP/RTP | 蜂窝侧 | 音频 |
| --- | --- | --- | --- |
| `echo` | 真实 Diago 监听、Digest 认证 | 不接入 | 把来电 RTP 原样回送(只验证话机与 Diago) |
| `mock-modem` | 真实 | 隔离 PTY broker + 假调制解调器(按 20ms 节拍的静音) | AudioBridge 真实编码/解码 |
| `real-modem` | 真实 | 真实 AT broker(`--real-device`) | `OpenVerifiedAudio` 私有诊断音频 |

```sh
go build -o gateway ./cmd/gateway
./gateway -config /etc/usb4g/gateway.json -dry-run          # 只做启动检查
./gateway -config /etc/usb4g/gateway.json                    # echo/mock
./gateway -config /etc/usb4g/gateway.json -mode real-modem \
          -allow-real-dial -oneshot-number 10010              # 真实拨号需两个显式确认
```

## 配置与启动检查

配置文件必须 `0600`,未知键直接报错;摘要口令单独放 `0600` 文件(≥20 字符),不写进配置也不写进日志。检查内容:绑定地址必须是内网/回环(拒绝公网)、`lan_cidrs` 必填、端口范围、时长 15–120 秒、一次性号码格式、broker socket 绝对路径、`capture_channel` 必须显式 0/1、real 模式必须给出 `/dev` 路径与期望固件。

启动时依次:连接 broker 并读取 `modem.status`(含 generation)→ `AT+CLCC` 确认线路空闲 → real 模式经 broker 只读 `AT+CGMR` 校验固件(日志只记 `match=true/false`,不记固件串)→ 监听 SIP(UDP,内网)→ 只读状态端点 `127.0.0.1:8898/status`。

## 状态端点

`GET /status` 返回 mode、uptime、accepted/denied、rtp_in/rtp_out、最后一次通话摘要(秒数、帧数、声道)、`last_error` 分类、RSS、进程 CPU 毫秒、dial_allowed、goroutine 数。号码不进日志也不进状态。

## 已验证(回环)

`binary_loopback_test.go` 用真实启动的二进制跑通:配置文件 → 状态端点 → Diago UAC 的 401 挑战 + Digest → coordinator 一次性拨号 → PTY broker 假调制解调器收到 `ATD10010;` → 音频桥(20 帧上行、≥3 帧下行静音) → BYE → `AT+CHUP` → 状态计数 → SIGINT 优雅退出与汇总日志;假调制解调器**恰好**看到一次拨号与一次挂断。ARMv7 原生通过,ARMv6/ARM7/ARM64 交叉编译通过。

## 仍未证明

- 真实调制解调器蜂窝通话:此命令尚未在真实设备上拨过任何号。
- 真实音频:`mock-modem` 用静音假设备;`real-modem` 的 `OpenVerifiedAudio` 仍未在硬件上验证过采集声道方向、双工实时性与恢复。
- 呼入:没有 incoming coordinator,`echo` 之外的模式只处理被叫号码等于一次性号码的 INVITE。
- 短信与通话并发:本窗口的 broker 不承载 SMSATBOX 短信协议,窗口内短信不可用。
- 公网/TLS/SRTP:无。Digest 只做认证不加密,严禁暴露到 WAN。
