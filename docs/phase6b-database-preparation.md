# Phase 6B：数据库准备工具（尚未用于生产）

`experiments/diago-gateway/cmd/usb4g-db-prepare` 面向**已停止网关、由操作者确认的离线 v3 数据库**。它拿与网关相同的数据库锁，拒绝不存在、非私有或非 v3 的源，不创建替代库；先执行 SQLite 快照、完整性检查、文件及目标目录同步，报告 SHA-256，之后才显式创建 v4 短信同步状态表并检查完整性。工具不连接模组、不发 AT、不启用短信业务。备份目标不得已存在。

此工具**不验证挂载设备、UUID、剩余空间或备份位于持久文件系统**；执行前必须由操作者核验，不能以本工具通过代替挂载验证。必须先停止所有数据库使用者并确认服务不会自动重启；文件锁不能替代运维停机检查。建议先对合成数据演练，并在独立持久介质保留额外备份。生成的数据库和备份含隐私数据，不得提交 Git。

示意（必须按现场替换路径，不是生产操作授权）：

```sh
CGO_ENABLED=0 GOWORK=off GOOS=linux GOARCH=arm64 go build -trimpath -o /tmp/usb4g-db-prepare ./cmd/usb4g-db-prepare
/tmp/usb4g-db-prepare -database /absolute/private/offline.db -backup /absolute/private/new-backup.db -confirm-offline-v4
```

v4 不能被旧 v3 程序打开。备份校验成功后若升级失败，工具保留备份，不自动覆盖数据库；应先检查并保护两个文件再制定恢复。恢复升级前 v3 快照会丢失快照之后的全部修改，因此不得在业务继续运行后盲目回滚。正式切换、挂载核验、后续数据备份及恢复演练均须单独验收；当前生产库未升级。
