# 旧 Python 短信工具与兼容测试

当前 ImmortalWrt 网关 `usb4gd` 和 HTTPS 前端是 Go 程序；部署它们不需要 Python。新部署见 [ImmortalWrt 说明](../deploy/immortalwrt/README.md)，命令行见 [Go 数据与短信说明](GO-DATA-SMS.md)。

旧 `usb4g/` 包保留给历史 USB 串口和 SMSATBOX 维护流程。它的文本模式、单条读取和 URC 监听等工具并非 Go 独立 CLI 的逐项替代。需要旧工具时，在仓库根目录的独立 Python 3.10+ 虚拟环境安装；运行依赖只在 `pyproject.toml` 声明。

```sh
python3 -m pip install -e .
python3 -m usb4g --help
python3 -m usb4g sms encode 13888888888 '离线测试'
python3 -m unittest discover -s tests -t .
```

编码示例不连接模组、不发送。不要在 SMSATBOX 或其他 AT owner 运行时直接打开同一个串口。旧 `sms config` 默认不写 `AT+CEMODE`；显式指定、重新附着、删短信或发送任意 AT 命令都可能影响真实设备。旧部署见 [SMSATBOX 部署说明](../deploy/README.md)。

另有与旧 CLI 分开维护的模拟回归，不要跟随 CLI 一起删除：

- `Isolated AT broker harness`：Linux PTY、假模组和 Unix IPC；验证 Go 网关及历史 broker 行为。
- `tests/test_smsatbox_bridge.py`：SMSATBOX 串口桥的离线单测，由 Python SMS library 工作流一起执行。
