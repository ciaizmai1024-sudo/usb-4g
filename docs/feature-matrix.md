# 功能映射与证据等级

## 当前状态及 Phase 6 缺口

| 能力 | 当前证据 | 未完成 |
| --- | --- | --- |
| 统一 Broker、HTTPS 与通话记录 | 真机运行，schema v3；受限远程恢复已部署 | 断电、长期运行及实际故障恢复验收 |
| SMS 历史 | 一次授权导入 50 条物理记录、31 条逻辑消息；不自动删除 | SIM 当前容量需重新确认；不是实时接收 |
| SMS 接收与发送 | PDU、队列和拼接有模拟测试 | 真实硬件路径被禁用；Phase 6B epoch/代次原子性审计未通过，进度及崩溃恢复未完整验收，见 [安全审计](phase6b-safety-audit.md)；Phase 6C 待实现 |
| SIP 音频 | LAN 呼入、呼出曾人工确认双向可懂 | 拒接后模组持续报告振铃；Tailnet 双向音频、iPhone、DTMF 待验收 |
| CI 与部署 | ARM64 本机/目标机编译和 CLI smoke；仓库有 procd 参数化模板 | GitHub Actions 运行结果、安装包、升级回滚与 soak 尚待验证 |

下述分阶段记录是**当时的历史证据**，例如 Phase 3C 的未授权描述已被后续单次授权导入取代；不要将其作为当前状态。

## Phase 5 现状（已上线，真机双向语音曾验证）

常态受控语音服务（`voice_service`）已代替时间窗口；呼入与呼出均已在真机双向可懂。通话事件进入 schema v3 的 `call_records`，“电话”Tab 已上线。来电号码已修正为写入 SIP `From`，Linphone 实际显示待确认。详见 [Phase 5 上线记录](phase5-voice-service.md)。

## Phase 3C 增量证据（离线验收未通过）

SQLite schema v2 提供原始记录/位置观察/检查点事务账本；家庭网关版本已接线默认关闭的 Broker 扫描及认证 API，并用 Fake Modem 验证 50 条导入、去重及重扫。不自动清理；真实短信读取尚未授权或执行，详见 [准备记录](phase3c-history-preparation.md)。

## Phase 3B 增量证据（未完成）

DSLN 真机通过统一 Broker 只读查得 SIM ready、PDU 模式、CPMS 与 CNMI 参数；当前 SM 50/50 已满，未读取或删除短信。静态代次快照与认证 Web 基础显示已接线；低频动态补查及型号/固件/运营商已在最终候选上短时真机验证；设备故障模拟、完整状态及浏览器截图尚未验收，详见 [Phase 3B](phase3b-modem-capabilities.md)。

## Phase 3A 增量证据

统一 `usb4gd` 已由操作方配合完成真实无模组启动及同一进程三轮物理拔插，逐轮进入新 generation，Web 保持运行；详见 [Phase 3A 热插拔](phase3a-hotplug.md)。真实 SMS 能力查询、接收发送、手机访问及正式部署仍待完成，不能标记 V0.1 正式版。

## Phase 2 增量证据

| 功能 | 证据 | 待做 |
| --- | --- | --- |
| 统一网关接入 ImmortalWrt | **真机**：Phase 1C 镜像的只读 AT/CLCC、40 分钟空闲；带 SQLite 最终 ARM64 镜像只读 AT/CLCC、短时资源采样和 DB 检查通过 | 物理无设备启动、实际插入与热插拔的新代次/FD、建议 CPU 1% 目标、24 小时 soak |
| SQLite、SMSATBOX | **源码 + 离线**：新库、备份、拒绝损坏/外来库、v3 恢复用合成数据库和只读迁移无重发 | 真实旧库、生产挂载重启确认、满盘/电源断电注入 |
| 自动接收、拼接、发件箱 | **模拟**：CMGL 启动/重连补扫、通知读取、PDU 去重、乱序拼接续传、提交/unknown/报告状态、无自动删除 | 真实接收/发送、真实存储选择、拼接过期、主动人工重发/跨代报告 |
| 手机 Web 与安全 | **源码 + 本机 HTTP**：内嵌中文界面、登录、CSRF、限速、幂等、SSE、候选 UI | 手机实体浏览器、HTTPS/Secure Cookies、LAN/Tailscale 开放及安全验收 |

细节见 [真机只读实测](phase2a-immortalwrt.md) 和 [Phase 2 短信/Web 预览](phase2-sms-web.md)。尚未达到真实短信 V0.1 发布门槛。

## Phase 4C 真机证据

同一 USB 枚举与 Broker generation 下，Interface 4 三次 claim/release，九次 Interface 2 `AT` 均返回 `OK`；未向 4 发数据。生产 LAN SIP 已通过 Digest 注册/注销，只注册，真实语音和 Interface 4 媒体仍未启用。详见 [Phase 4C 验收](phase4c-usbfs-sip.md)。

## Phase 4B 增量证据（当时的离线状态）

| 功能 | 已验证 | 未启用 / 未证明 |
| --- | --- | --- |
| 独立 USBFS Mobile Diag | 复用 Interface 2 已验证枚举及传输框架；假 ioctl 验证 4 的 claim、Bulk、断线、释放、假媒体分包 | 真机从未 claim Interface 4；未接生产媒体，不发送诊断命令 |
| 私有媒体与 tty 解耦 | 上下文读写接口、现有 PCM 解析、合成队列与超时；历史固件版本与当前缓存一致 | 固件二进制/符号等同性、窄帧解释、真机稳定和双向可懂度 |
| SIP/PCMU | 已有多账号 Digest、本地模拟 INVITE/CANCEL/BYE、双向 RTP、通话中 mock SMS 的测试回归 | 真机入呼/呼出继续禁用；Linphone/Tailnet、DTMF 与真实媒体未验收 |

详见 [USBFS 诊断传输](phase4b-diag-transport.md) 和 [媒体协议](phase4b-media-protocol.md)。

## Phase 1C 增量证据

| 功能 | 本阶段结果 | 未证明 |
| --- | --- | --- |
| 统一 AT owner | `usb4gd` 的 USBFS Manager 与 Linux tty 接同一个 Go Hub/Engine；fake ioctl 和 PTY 集成通过 | 新网关目标机实测 |
| 现有 Go SMS | 内存队列、完整 CMGS 事务、部分回执留痕、来电/通知并存、模拟 `SM` 单条读取和回执关联测试通过 | 硬件读写、完整收件箱/重扫/拼接、SQLite 和真实报告 |
| Diago SIP / PCMU | 原 Registrar/Digest/协调复用，统一进程在 loopback 验证 INVITE、双向 RTP、BYE 与释放；第二客户端 486 | 真实蜂窝来去电、VoLTE 媒体；SIP CANCEL 在线回归来自原 fake 呼叫后端，统一队列另测取消 |
| 掉线恢复 | 假 USB 传输中拔出、重枚举、AT+CLCC、代际拒绝、未知结果不重放 | 新网关真机掉线/并发及长时间 soak |

下文以 **Phase 0 对照基线**为主，与本增量表一起阅读。

**源码**表示看到实际实现，不等于可用服务；**模拟**表示 fixture/fake ioctl/PTY/本机 SIP/RTP 回归；**历史真机**表示已有记录或用户提供结果，并非本轮实测；**缺口**尚未完成。表中 Go 路径相对 `experiments/diago-gateway`。C# 路径相对 SMSATBOX v4.1.0 `src/SmsatBox.Core`，上游版本见[架构审计](architecture.md)。

| 功能 | 已核对的 C# 行为 | 已有 Go / 优先动作 | 证据与缺口 |
| --- | --- | --- | --- |
| 串口与命令 | `Atv/SerialPortTransport.cs` 用 .NET 串口、DTR/RTS；`Atv/AtChannel.cs` 有 send gate、接收线程、URC 队列和交互发送 | `internal/serialport` + `internal/atcore`；继续用 Go，C# 仅作行为对照 | 源码、PTY；Go USBFS 常驻尚无 |
| 模组状态、重连 | `Modem/ModemController.cs` 初始化/读取快照；`App/SmsatBoxService.cs` 15 秒 reconnect watchdog | `internal/modemdevice` watch + `internal/atbroker` 代次/状态；补唯一 supervisor | 模拟移除/设备号变化，不是物理拔插 |
| 短信到达/读取 | `ModemController` 接 `+CMTI`，只取索引；`CMGR` 读、`CMGD` 在解码和落库前；`CPMS?` 检查后 `CMGL` 枚举。直接 `+CMT` 走 `CMGR=0`，不等于正确消费 PDU 续行 | Go `internal/sms/modem.go` 已有 `ListStored`/`CMGL`、不删除；补 `(存储区,索引)` 与 `CMGR`、扫描补偿、分帧通知、提交后受控清理 | 源码、模拟；读取可能改变模组已读状态，实机须授权 |
| PDU、中文及 8-bit | `Pdu/SmsPduCodec.cs` / `Gsm7Bit.cs`：GSM7/UCS2、UDH、DELIVER/REPORT；8-bit 分类存在，但非 UCS2 的 DELIVER 走 GSM7 解码分支，不能认定二进制语义等价 | Go `gsm7.go`、`ucs2.go`、`submit.go`、`receive.go`、`address.go` 已有发送/接收基础和 8-bit 路径；用合成测试向量比对，不移植 C# 解码细节 | 源码、离线 fixture |
| 长短信 | `SmsPduCodec` 分段和两种 concat IE 解码；`ModemController.HandleIncoming` 先用 reference 缓存拼接；`Storage/ConcatAssembler.cs` 另有按发送者/引用号/总段数与过期窗口组装 | Go `submit.go`、`udh.go` 已有分段和 UDH；补可重启的分段收件箱，区分代次无关的稳定 SIM/模组作用域，防跨来源碰撞，支持乱序和重复 | 分段/UDH 已有测试，持久化拼接缺失；勿照搬 ModemController 的仅 reference 缓存 |
| 发送、回执 | `SendSms` 短 GSM7 走文本，中文/长短信走多次 CMGS PDU，`SmsatBoxService.SendSms` 成功后才插 `raw='[sent]'`；状态报告解码成文本；控制器未把 `+CDS` 和外发段绑定，`CNMI` 初始化也没启用直接报告 | 复用 Go `ATModem.Send` 的 PDU + prompt/Ctrl+Z、分段回执请求、`receive.go` 结构化报告；补队列、跨重启分段状态和报告关联 | 模拟 Go 发送；不能把 `+CMGS`/final OK 当 delivered；仅见 `+CMGS` 无终结时必须核对，不补发 |
| 收/发件箱、历史与去重 | `Storage/MessageStore.cs` WAL、分页、已读标志和 dedup 唯一索引；应用用 SHA-1(`kind\|规范化号码\|正文\|分钟`) 大写 hex；相同分钟相同内容可能误去重 | Go 无 SQLite 仓储。使用兼容读取/导入、保留旧 dedup 键和全部历史；新记录用稳定来源 + 协议身份/带版本指纹，避免只按索引或分钟。逻辑发件箱需识别旧 `[sent]` 标记，不靠 `send_status` 猜方向 | 已审计 schema，未获得实机 DB；无兼容实测 |
| 联系人 / 通话记录 | `Contacts/ContactBook.cs` 规范化、搜索、匹配；`MessageStore` 联系人 CRUD、通话查询（`messages.kind` 区分）。有独立备份/恢复源码 | 先复用数据格式和规范化测试，后接 Go 辅助仓储。SIP Registrar 的绑定不是电话联系人 | C# 源码；Go 功能缺失 |
| Web / PWA | `Web/WebServer.cs` 自写 HTTP，登录 token、`/api/status`、`/api/messages`、`/api/markread`、`/api/send`；`WebAssets.cs` 内嵌移动页面并把 token 放 localStorage。该 C# 本地 Web 不等于另有 manifest/SW 的 Python `server/` | 复用布局与交互，Go 用 `net/http` + embed、鉴权和 SSE；不继承 raw AT 日志或旧 token 存储；离线缓存仅静态资源 | C# 源码；Go 网关现有状态 HTTP 不是完整管理界面 |
| SIP 注册、认证、通讯 | 不依赖 C# | 现有 `internal/sip/registrar`、`internal/gatewayapp/gateway.go`：认证、内存绑定/过期/注销、INVITE、broker-backed 蜂窝拨入/拨出协调；保留 `cmd/sipdial`、独立 `experiments/sip-gateway` echo | 源码、测试；当前走 Unix socket，PCMU 路径，PCMA/Registrar 持久化和目标机器验收缺失 |
| 媒体 / Tailscale | 不依赖 C# | 复用 `diago_media.go`、`audio_bridge.go`、`ModemAudio` 合约；原 worktree 私网 bind、peer allowlist、音频修复待独立评审并导入 | Ubuntu 历史真实呼出和 RTP 计数；最终 Tailscale 听感/双向呼叫和路由器音频均未由本轮验证 |
| USBFS / 部署 | 不依赖 C# | `cmd/usb-probe` + `internal/usbfsprobe`；Go gateway/usb4g 交叉编译，与正式 procd、持久 DB 独立验收 | 模拟 + 用户提供历史真机 `AT`→`OK`；物理热插拔、Go USBFS SMS/SIP、procd、路由器资源占用未验收 |

## SQLite 兼容基线

`Storage/Migrations.cs` 用 `PRAGMA user_version`（当前 3）；v1: `messages`、`contacts`、`at_log` 和消息去重/时间/类型索引及号码唯一索引；v2: 补 `concat_ref`、`raw`、`slot_id` 并加 slot 索引；v3: 补发送状态、重试/错误、富媒体字段。`messages` 同时保留短信、通话和 MMS 等类型；时间是 .NET `DateTimeOffset.ToString("O")` 文本。旧状态 0=非外发/未标记、1=排队、2=发送中、3=成功、4=失败、5=送达；勿把既有 `3` 升格为 `delivered`，也不要将旧表的 `[sent]`、MMS 状态、历史未读记录覆盖成新语义。`LogAt` 能落原始收发内容，`at_log`/备份必须按敏感数据处理，不对外提供。

先从锁定上游 DDL 建立合成 v0–v3 测试库，生产切换前核对经授权提供的 DB 副本 `user_version`、实际字段/索引及统计，后做 Go 扩展表或迁移；保留原库/原字段并支持回滚。未运行 C# 或访问生产库；不能据源码推断运行中的 schema 或短信数量。
