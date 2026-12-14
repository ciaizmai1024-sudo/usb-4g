# USB-4G CI 自托管 Runner（可选）

没有配置仓库变量时，工作流仍使用原来的 GitHub 托管环境。采用自托管不会省略任何测试，不把交叉编译当作 ARM64 原生 smoke，也不会改变发布流程。

1. 在专用、隔离的 Ubuntu 主机或虚拟机上，进入仓库 **Settings → Actions → Runners → New self-hosted runner**。选择 Linux 和对应架构，按 GitHub 页面上的命令注册。给 Runner 增加 `usb4g-ci` 标签，**保留** GitHub 默认的 `self-hosted`、`linux` 和架构标签。注册令牌只在本地输入，不发到聊天或提交。建议用普通用户和隔离的磁盘、网络，不在生产路由器或有生产凭证的主机上运行。
2. 确认 Runners 页面显示设备在线。在 **Settings → Secrets and variables → Actions → Variables** 设置需要的仓库变量，值为小写 `true`：

   | 仓库变量 | 使用的 Runner | 未配置时 |
   | --- | --- | --- |
   | `USB4G_CI_SELF_HOSTED_X64` | Linux x64、`usb4g-ci`，跑常规测试、交叉编译和 WebRTC 专项 | `ubuntu-latest` |
   | `USB4G_CI_SELF_HOSTED_ARM64` | Linux ARM64、`usb4g-ci`，只接 ARM64 原生 smoke | `ubuntu-24.04-arm` |

3. 生成新的 CI 运行，核对运行详情中的 Runner 标签和全部 Job 结果。来自 fork 的 PR 始终走 GitHub 托管，不能占用自托管机器。不要在 Runner 不在线时启用对应变量；启用后若没有符合标签的在线 Runner，任务会排队，不会偷偷切回付费托管。关闭该变量后启动新的运行即可恢复默认路由。
4. x64 需有 GCC（race）、正常的本机回环 UDP 和 PTY、运行 Actions 的标准系统库，并允许访问 GitHub、Go 代理和 Python 包索引。一个 Runner 同时只执行一个 Job；如需并行，增加隔离 Runner 实例。没有 ARM64 主机就保留托管原生 smoke，不能把 x64 标成 ARM64。仅采用 x64 自托管时，原生 ARM64 仍可能受托管额度限制。

临时云端 Runner 不适合长期 CI；维护中的分支如有独立/旧版工作流，需要另行核对。
