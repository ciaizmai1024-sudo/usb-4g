# SMSATBOX 在树莓派上的部署

**脱敏部署参考，非自动安装脚本。** 原串口唯一标识已替换为占位符；系统路径、用户及网络地址需在目标设备逐项核对。不要覆盖正在运行的服务，也不要在未备份 SIM 且未验证过滤功能时部署。Web 实际绑定策略请以服务配置为准，不应公网暴露。

原实验采用上游 `beibing173/smsatbox` v4.1.0（tag 对应提交
`708d9846e430155c75a53959dff12ecef2095335`）的 Linux 守护进程，
在源代码上应用 `smsatbox-multipart.patch` 后自包含构建为 `linux-arm`。
本机是 64 位内核、32 位 armhf 用户空间，不能直接运行 arm64 包。

## 历史实验的运行方式

- 程序：`/opt/smsatbox/smsatbox`
- 数据库：`/var/lib/smsatbox/smsatbox.db`
- 系统服务：`smsatbox-bridge.service` 和 `smsatbox.service`，已设开机启动。
- Web：`http://<树莓派局域网地址>:8899`。仅在可信网络访问：**HTTP 明文传输口令和短信**。
- 访问口令：`sudo grep '^SMSATBOX_WEB_CODE=' /etc/smsatbox/secret.env`
- 模块 AT 口：`/dev/serial/by-id/usb-CMIOT_ML307A_DEVICE_SERIAL-if02-port0`。
- 初次运行前的 SIM 短信 PDU 备份：`/var/lib/smsatbox/backups/`（仅 root 可读）。

上游启动时会读取全部 SIM 短信、先发 `AT+CMGD` 删除再解码和写库，这可能导致数据丢失。
因此本部署使用 `smsatbox-serial-bridge.py` 独占真实串口并过滤所有 `AT+CMGD`，
以保留 SIM 原件；`smsatbox-pty-compat.c` 为 .NET 的 PTY 串口控制信号提供兼容。
这意味着 **SIM 短信不会自动清理**，满了（本卡 50 条）需要先确认数据库和备份，
再由用户明确决定如何清理。Web 删除数据库记录也不会删除 SIM 原件，重启后可能重新导入。

ML307A 实测在来电时使用 `+CLCC` 上报号码，而上游只处理 `+CLIP`。桥接器会把振铃期间
收到的入呼 `+CLCC` 号码转换为 `+CLIP`，交给上游来电状态机处理；其他呼叫状态不转换。
如果既没有有效的 `+CLCC` 号码也没有 `+CLIP`，桥接器仅在收到振铃和结束上报时将其作为
「未知号码」的未接来电写入数据库，无法恢复真实号码。若桥接器重启或断连发生在振铃期间，
无法保证这通来电被记录。
Web 发送功能、实时新短信接收及此无号码来电兜底尚需另外做真机端到端验证；不要仅凭状态页在线判断已送达。

`SMSATBOX` 会在日志中输出短信内容，请将 systemd 日志视为敏感信息。程序会独占 AT 口：
如需使用[旧 Python 短信工具](../docs/legacy-python-sms.md)，先停止两个服务，完成后再启动：

```sh
sudo systemctl stop smsatbox smsatbox-bridge
python3 -m usb4g -p /dev/ttyUSB2 sms list
sudo systemctl start smsatbox-bridge smsatbox
```

服务状态及日志：

```sh
systemctl status smsatbox smsatbox-bridge
journalctl -u smsatbox -f
```

修改口令：以 root 编辑 `/etc/smsatbox/secret.env` 中的 `SMSATBOX_WEB_CODE`，
随后 `sudo systemctl restart smsatbox`。不要把文件提交到 Git。

## 源码构建

以 v4.1.0 源码应用 `smsatbox-multipart.patch`，在安装 .NET 8 SDK 后执行：

```sh
git apply /root/github/usb4g/deploy/smsatbox-multipart.patch
dotnet publish src/SmsatBox.Daemon/SmsatBox.Daemon.csproj \
  -c Release -r linux-arm --self-contained true -p:PublishSingleFile=true -o publish
```

将 `publish` 中的程序和原生库安装到 `/opt/smsatbox/`。桥接器和 systemd 单元模板在本目录；
`gcc -shared -fPIC -O2 -o /opt/smsatbox/smsatbox-pty-compat.so smsatbox-pty-compat.c -ldl`。
更新上游版本时必须重新核对删除策略和补丁，不能简单覆盖现有程序。
