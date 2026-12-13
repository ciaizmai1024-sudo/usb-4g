# Web UI V2：ImmortalWrt 部署记录

由 `226e177` 加上 UI 微调 `17ae807` 构建。ARM64、CGO 禁用，`readelf` 无动态段。部署目录 `/mnt/mmcblk0p19/usb4g/releases/2026-12-13-ui-v2/`；`usb4gd` SHA-256 `6b8b496a5eed0726fba3b453c289c1dd5858ddec8dcf72078b9cad7b27b31d75`，HTTPS 前端二进制未变，SHA-256 `a43cf98f63d455e1ba6c56508016625efd0118f6fb6d3178ab3481252078c69d`。

- 该目录保存了旧 `usb4gd-before`（含原嵌入 Web 资源）、`usb4g-https-before` 及部署前的私有配置备份；不要分发私钥或认证文件。现有配置、证书和凭据原位保留。
- 独立的 SQLite Online Backup：`/mnt/mmcblk0p19/usb4g/backups/pre-ui-deploy-20261213T140000Z.db`，SHA-256 `78ed567437b563cff59e95d9805b26d3750b33f2d4c537e5eaebf7698503c24d`。没有替换正式库。切换和进程恢复后数据库 schema 仍为 v2，`integrity_check=ok`，50 条物理记录、31 条逻辑消息。
- `/etc/init.d/usb4gd` 和 `/etc/init.d/usb4g-https` 已启用，顺序 `S11fstab` → `S95usb4gd` → `S96usb4g-https`。网关先检查挂载设备、UUID、ext4 可写，再启动。两个服务均配置 procd `respawn 3600 5 5`，已在无工作事务时模拟异常退出，确认两个实例分别重新启动。尚未实机验证整机重启后的挂载与服务启动。
- HTTPS `https://172.22.22.1:8443` 已使用已知证书验证，新 UI 可载入；未认证读取为 401、错误 Host/Origin 为 403、从 LAN 调用历史扫描为 403。当前路由器上记录的 `web-password` 无法通过既有 verifier；HTTPS 与 loopback 同样返回 401，部署未改动这些文件。需用当前有效管理密码完成 iPhone Safari 登录、聊天、联系人和 SSE 验收；密码不可写入报告。

## 回滚

不回滚 SQLite 或认证配置。先核对 `SHA256SUMS` 中旧程序的校验和；将 `usb4gd-before` 和 `usb4g-https-before` 复制为同目录不同名的可执行文件（备份本身保持 0600）。备份当前两个 init 脚本，停止 HTTPS 与网关，再把脚本中的 `BIN` 指向已核验的旧程序，先启动网关、再启动 HTTPS。检查 HTTPS 入口、同一持久盘上的 SQLite v2 和应用状态；任意步骤失败停止，不覆盖 `gateway.db`，不重新扫描 SIM。旧版也使用现有凭据，回滚程序不会修复密码不匹配。
