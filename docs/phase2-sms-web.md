# Phase 2：持久化短信与 Web 预览

当前交付是 **持久化 mock / 只读硬件候选**，不是已经能在路由器收发真实短信的 V0.1 正式版。`mock` 使用同一 Broker 的 Fake Modem；`usbfs` / `serial` 保持只读 `AT` + `CLCC`，不启用真实 SMS、通话和诊断。未向指定号码发送真实短信。

## 运行与访问

Linux 开发机示例（用 Bash；`/tmp` 只用于合成数据）：

```bash
cd experiments/diago-gateway
GOWORK=off CGO_ENABLED=0 go build -o /tmp/usb4gd ./cmd/usb4gd
install -d -m 700 /tmp/usb4gd-mock
(umask 077; openssl rand -hex 24 > /tmp/usb4gd-mock/password)
(umask 077; read -rs -p '设置 9–256 字节的 Web 密码（推荐更长）: ' webpass; echo >&2
 printf '%s\n' "$webpass" | /tmp/usb4gd web-verifier > /tmp/usb4gd-mock/web-verifier)
install -m 600 cmd/usb4gd/mock-persistent.example.json /tmp/usb4gd-mock/config.json
/tmp/usb4gd -config /tmp/usb4gd-mock/config.json
```

浏览器访问 `http://127.0.0.1:8898/`。界面内嵌中文 HTML/CSS/JS，含会话筛选、收/发件箱、分页、文本搜索、已读、回复和模拟发送；联系人备注 API 和旧库联系人导入可用。仅 JSON API 才读取数据，不把短信正文、PDU 或验证码放进 SSE；SSE 只在数据库 revision 变化时提示刷新，重连先刷新列表。四条并发流，单次写超时两秒，不占用 AT reader。Manifest/SVG 已打包；没有 Service Worker 或离线敏感数据缓存。未在 iOS/Android 浏览器验收主屏幕、HTTPS 或触屏操作。

Web 和状态接口仅绑定 loopback。Web 口令使用独立 0600 验证文件，随机盐 PBKDF2-SHA256（310000 轮）；口令长度限 9–256 字节（下限只防空/极短秘密，不是强度保证）。会话 30 分钟，HttpOnly、SameSite=Strict，写请求必须有 CSRF token，登录/发送全局各限每秒一次。当前仅允许 HTTP loopback，**没有 `Secure` Cookie 的远程 HTTPS 模式**；不得用改 Host 的代理转发到公网/LAN/Tailscale。开发机访问路由器 loopback 可用受控 SSH 转发；当前路由器测试实例均已退出，无在运行的管理站点。`/status` 是 loopback 仅元数据兼容接口；有 DB 的 mock 禁用旧的未认证 `/mock/sms`，用认证 API 替代。生产 LAN/Tailscale 访问需独立做可信 HTTPS、Secure Cookie 与 ACL 验收。

## SQLite 与备份

- 选择 `modernc.org/sqlite v1.46.1`（BSD-3-Clause 绑定，Go 1.24.0 基线；SQLite 核心公有领域），静态构建无 CGO。直接生产依赖另有 Diago v0.42.2、sipgo v1.7.2、icholy/digest、x/sys；SQLite 间接依赖包含 modernc libc、memory、mathutil，完整锁定版本见 `go.mod` / `go.sum`。未引入 Node.js、Python、.NET、libusb 或额外内核驱动。
- `database_path` 必须为绝对路径，父目录 0700，数据库与锁文件 0600，拒绝组/世界权限与最终路径符号链接。单连接/单写进程、SQLite 约束及 `busy_timeout=3000`、FULL synchronous；默认回滚日志，不启用 WAL。`application_id`、`user_version` 和 `schema_migrations` 标识自有库；不会直接改旧 SMSATBOX 文件。不要在生产将库放 `/tmp` 或未确认持久的 `/var`；路由器 ext4 挂载仅做了运行时观察。
- 正常调度只有 `queued` 可被取走；先持久化 `sending`、再写模组。重启把遗留 `sending` 改为 `unknown`；`submitted` / `unknown` 不会自动重发。部分分段确认及缺失最终响应的引用可在返回时保存，进程直接崩溃则保守保留 unknown，未承诺崩溃前逐段引用持久化。送达报告仅处理同代次、同号码、引用唯一且时间范围合理的成功报告，所有分段确认后才进 delivered。报告跨代次、人工重新发送、延时/失败重试未启用。
- 当前自动接收路径仅 mock：CMTI/CMGR 和直接 CMT；首次与重新连接通过 CMGL 扫描。SQLite 中普通 PDU 使用来源档案 + 完整 PDU 哈希去重，不使用索引；拼接按来源、发送者、SMSC、引用与宽度、编码、总段数、精确 SMSC 时间戳匹配。乱序和重启续拼已测；不确定或同序号冲突的分段只存原件、不冒充完整短信。不同时间戳的合法长短信可能保留为分段；未实现过期清理。没有任何 CMGD 代码。尚未验收真实 CPMS 多存储选择或真实短信通知方式。

停止使用该 DB 的**测试网关本身**，再运行：

```sh
usb4gd db-check /verified/private-dir/sms.db
usb4gd db-backup /verified/private-dir/sms.db /separate/private-dir/sms-backup.db
usb4gd db-check /separate/private-dir/sms-backup.db
usb4gd db-import-smsatbox /verified/private-dir/sms.db /private-backup/old-snapshot.db old-installation-lineage01
```

备份用 SQLite `VACUUM INTO` 到新文件，不允许覆盖；需要单独受保护的备份盘。迁移工具接受独立、无 sidecar 的 v3 offline SQLite 快照（从旧应用一致性备份取得，不能裸拷活跃 WAL 文件），只读导入短信和联系人，不运行旧的外发任务。旧 `[sent]`/状态 3 映射为提交，明确状态 5 才映射送达，旧排队/发送中视为历史不确定。通话、MMS、AT 日志留在原备份，不导入。只对构造 fixture 验证，未取得真实历史库。回滚做法是先停新程序，保留新库和原快照，避免用新库覆盖旧系统的原文件。

## 验证、产物和遗留风险

两 Go 模块 `GOWORK=off go test ./...`、`go test -race ./...`、`go vet ./...` 均通过；Python 原回归 300 项通过。覆盖 DB 创建/权限/锁、损坏与外来库拒绝、备份/完整性、重启、部分发送/unknown 不重放、拼接去重、合成旧库、认证/CSRF/限速/订阅上限，以及先前 Diago/RTP/USBFS 回归。已对宿主机候选运行登录→幂等发送→持久 submitted→SIGTERM→完整性检查/备份；最后的 mock 扫描增量另有启动/重连 fixture 回归。未对满盘做真实设备故障注入；存储出错到设备端没有删除路径。未验收完整移动浏览器和 24 小时 soak。

```sh
cd experiments/diago-gateway
GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
  go build -trimpath -buildvcs=false -ldflags='-s -w' -o usb4gd-linux-arm64 ./cmd/usb4gd
file usb4gd-linux-arm64
readelf -l -d usb4gd-linux-arm64
sha256sum usb4gd-linux-arm64
```

最终产物 `/tmp/usb4g-phase2-final.joy5Ab/usb4gd-linux-arm64`，13,238,432 bytes（比 Phase 1C +3,735,552 bytes），SHA-256 `005d20060993426d7519810f1122dd3314ea6e84fa913e287efb3cbe057f2b59`。静态 ARM64、无 INTERP 和动态段，内嵌 Web/SQLite。路由器现已运行此 SHA 的短时**只读** USBFS + 临时 SQLite；指标和旧版 40 分钟数据见 [Phase 2A](phase2a-immortalwrt.md)。

下一步是操作方协调同一进程从物理无设备启动、真实插入和热拔插记录，然后完成真实短信所需的可审查开关、指定号码防误发、SIM 存储选择与长时验收。当前不标记 V0.1 正式发布，也不自动安装服务。
