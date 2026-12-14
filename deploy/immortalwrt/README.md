# ImmortalWrt procd 模板

这两个文件记录现网服务的 procd 启动结构，参数有意留空，**不是安装包，也不是现网 init 脚本的逐字副本**。不得直接覆盖运行中的服务。`usb4gd` 的挂载设备、路径及 UUID 必须按实际 ext4 持久分区填写；检查不通过时拒绝启动，避免创建替代数据库。HTTPS 需填写受信 LAN 的监听和客户端网段、loopback 后端及已有证书路径，不要提交证书私钥、配置或口令。

安装前应核对模板、配置、证书和数据库挂载，保存现有 init 脚本及兼容 schema 的可执行文件，并安排业务中断窗口。两个服务分别使用 START 95/96；模板不会安装、启用或启动服务。禁止在 modem 已由其他进程占用时启动第二个 AT owner。数据恢复、重启及回滚须单独验收；旧版本可能不支持现有数据库 schema。

网页 App 主屏幕安装、HTTPS 来源条件及验收参见 [PWA 安装说明](../../docs/web-app-install.md)。

静态 ARM64 编译（在 `experiments/diago-gateway` 下）：

```sh
CGO_ENABLED=0 GOWORK=off GOOS=linux GOARCH=arm64 go build -trimpath -o /tmp/usb4gd-arm64 ./cmd/usb4gd
CGO_ENABLED=0 GOWORK=off GOOS=linux GOARCH=arm64 go build -trimpath -o /tmp/usb4g-https-arm64 ./cmd/usb4g-https
```

在 ARM64 机器上可用 `/tmp/usb4gd-arm64 -help` 做无模组 CLI smoke；这不访问生产配置或数据库，不证明真机呼叫、短信或 procd 启动。正式部署及恢复步骤需按当前现场配置制定。
