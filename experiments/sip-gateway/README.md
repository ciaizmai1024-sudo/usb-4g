# 实验性 LAN SIP/RTP 回声原型（不是电话网关）

**当前仅支持模拟回声，没有 ML307A、SMSATBOX 或真实电话后端。**不会拨打、接听、挂断蜂窝电话；电话号 INVITE 返回 403。不要当作已完成的 SIP-to-cellular 网关。本目录是实现该目标前的第一阶段：验证本地 SIP 客户端注册、认证、SDP、双向 RTP 和生命周期。无服务自动安装、无防火墙或网络修改。

## 能力与限制

- 单账号、单 SIP 对话，UDP、RFC 3261 Digest MD5（`qop=auth`）、同一来源 IP 绑定及防重放，注册后拨打 `echo` 或 `600`，说话会原样返回。
- 仅 G.711 **PCMU 8 kHz，20 ms**；只接受 SIP 同 IP 的 SDP 地址和指定 RTP 源端口。无 STUN/ICE、NAT 穿透、SRTP、TLS、IPv6、RTCP、DTMF 或呼叫转移；客户端必须在同一可信 LAN。
- 仅监听显式单一 IPv4，默认 `127.0.0.1`；非回环的允许网段必须 `/24` 或更窄，不能 `0.0.0.0`。来源检查和 SIP 认证是纵深防护，不能代替隔离网络。
- SIP 密码使用保护文件，长度至少 16；不记录密码、拨号号码或音频。**SIP Digest 和 RTP 不加密，LAN 内语音可被监听，未经安全审计，不要公网暴露、不要做端口转发。**
- 不是 RFC 完整实现，客户端兼容、拒绝服务、时钟和丢包处理仍需进一步验证；不适用于紧急呼叫或生产环境。

## 本地构建和测试

需要 Go 1.27+（本机实验工具链 `/root/ml307a-volte-lab/tools/go/bin/go`）。

```sh
cd /root/github/usb4g/experiments/sip-gateway
export PATH=/root/ml307a-volte-lab/tools/go/bin:$PATH
export GOPATH=/root/ml307a-volte-lab/tools/gopath
export GOCACHE=/root/ml307a-volte-lab/tools/go-cache
GOMAXPROCS=2 go test -p 1 ./...
GOMAXPROCS=2 go build -p 1 -o ./sip-gateway .
```

测试包含真实 loopback UDP 的 SIP 401 鉴权、注册、INVITE、ACK、PCMU RTP 回声、BYE，以及错误源、错误 SDP、重放和单线约束。它们不是手机或蜂窝通话验收。

## 可选：指定可信 LAN 运行

**需要明确选择实际 SIP 客户端所在网络**：当前树莓派例如 `wlan0=172.20.10.2/28`、`wlan1=10.77.0.1/24`；这些不是通用地址，启动前应 `ip -4 addr` 核对。不要把模组 `eth1` 网络当作可信 SIP LAN，勿绑定 0.0.0.0。先确保该 SIP 端口未被使用。

```sh
umask 077
mkdir -p /root/.config/usb4g
# 使用密码管理器生成随机值；不要将密码写入仓库或命令行
openssl rand -base64 24 > /root/.config/usb4g/sip-echo-secret
chmod 600 /root/.config/usb4g/sip-echo-secret
./sip-gateway -bind 10.77.0.1 -allow 10.77.0.0/24 \
  -port 5060 -user usb4g -password-file /root/.config/usb4g/sip-echo-secret
```

SIP 客户端设置：服务器 `10.77.0.1:5060`、UDP、账户 `usb4g`、上述密码、启用 PCMU/G.711 μ-law、禁用 SRTP/ICE；注册后拨 `600`（或 `echo`）。媒体端口随机，仅绑定所选 IP；不自动配置防火墙。Ctrl-C 停止。此示例没有用于真实号码。

示例地址仅供说明；实际启动前核实本机接口和可信网段。进程并非自动启动，禁止公网端口映射。

## 后续实现门槛

1. 为 SMSATBOX 增加受控 AT 请求队列/IPC，确保模组只有一个 AT owner，保持 SIM 删除保护和短信不受影响；不能让网关直接抢占真实串口，也不能用 SMSATBOX 未验证的任意 AT API。目前仅增加硬件无关的一次性呼叫策略和 [AT 调度模型](AT-SCHEDULER.md)，未接实际 AT；尤其 CMGS 无最终 OK 时安全边界尚未解决。
2. 设计单通话状态机：SIP 与蜂窝呼叫建立、取消、对端挂断、USB 掉线、超时和恢复，必须测试所有竞态。已加入来电接听顺序和协调清理的纯模拟模型，但没有 SIP 注册联系人呼叫、真实 ATA 或硬件接入。模拟接口要求底层严格遵守上下文超时；实际 SIP adapter 必须独立处理迟到的 2xx、ACK/BYE、CANCEL、来源绑定，不能将模型测试当作协议验证。默认禁止真实拨号，并仅对用户明确授权的号码开放；限制并发、时长、费用和 LAN 来源。
3. 将已验证的 smspub 诊断 `Duplex` 与 RTP 分别接到同一会话。该实现涉及 `AGPL-3.0` 授权及其义务，引用上游代码应保留许可证和出处；不要复制成其他许可证。该接口会写模组运行时 RAM，必须识别固件并明确失败清理风险。
4. 已增加离线测试的有滤波降采样器和双向音频适配器（仅假设备），但尚未接入真实诊断接口或 SIP；仍需实现实际时间基准、队列/抖动与丢帧处理。双向实机与远端听音、权限/断连测试全部完成之前，不能称已实现电话网关。
5. 先解决树莓派多次欠压和模组 USB 反复断连。禁用公网、限制目的号码、验证断电时蜂窝电话能否终止。
