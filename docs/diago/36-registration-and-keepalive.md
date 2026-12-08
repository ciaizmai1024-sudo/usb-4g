# 软电话登录（REGISTER）与保活（OPTIONS）

## 观察到的现象

iPhone 上的 Linphone 要求先“登录”才允许拨号。点登录时提示
“用户名密码错误”，而网关日志里完全没有 5060 的 INVITE。

原因不是口令错：`atbroker`/网关的 Digest 只挂在 INVITE 上，REGISTER 交给
Diago 默认处理，结果是 4xx（方法不被支持），Linphone 把注册失败统一显示成
账户凭据错误。因此账户状态一直是失败，拨号被客户端自己拦下。

## 当前行为（本次改动）

`cmd/gateway/main.go` 的服务端中间件在 LAN 判定之后、Digest 之前处理：

- `REGISTER`
  - 只接受 `sip.user`（当前为 `iphone`）这一个账户；其他 From 用户 → `403 Forbidden User`
  - `Expires` 取请求值并夹到 `0..120`（`registerMaxExpires = 120`）；`0` 表示注销
  - 回 `200 OK`，回显 `Contact`，附 `Expires`
  - 计数进入 `/status` 的 `registrations`
- `OPTIONS`
  - 回 `200 OK` + `Allow: INVITE, ACK, CANCEL, BYE, REGISTER, OPTIONS`
  - 不回答保活探测时，软电话会把账户标记为不可用并拒绝拨号

## 安全边界（不要把这里当成认证）

- 注册**不做 Digest**：只有 LAN 网段限制（`sip.lan_cidrs`）加账户名匹配。
  局域网里任何人都可以“注册”成功，但目前没有入呼路由，所以注册只是让
  软电话认为账户可用。
- **拨号（INVITE）仍然必须通过 Digest**：没有正确口令会收到
  `401 Unauthorized` + `WWW-Authenticate`。这一点由测试固定。
- 仍然没有 TLS/SRTP：Digest 只证明知道口令，不加密 SIP/RTP。口令短于 20 字符
  会在启动时告警，当前 LAN 内可接受，公网不可接受。

## 尚未实现

- 没有真正的 registrar 状态：不保存 Contact，不做过期刷新计时，
  入呼（手机被叫）还不会路由到软电话。
- 没有多账户、没有 NAT contact 修正、没有 TCP/TLS。

## 测试证据（不是硬件证据）

`cmd/gateway/main_test.go` 中 `TestRegistrationKeepaliveAndDigestBoundaries`：

- 正确账户的 REGISTER → `200`，`Expires` 由 600 夹到 120，`Contact` 回显，计数 +1
- 其他 From 用户 → `403`
- 源地址不在 `sip.lan_cidrs` → `403`（注册同样受 LAN 边界约束）
- `OPTIONS` → `200` 且带 `Allow`
- `INVITE` 无凭据仍是 `401` + `WWW-Authenticate`（Digest 边界未被削弱）

真机侧仍未验证：需要在维护窗口内让 iPhone 真正发出 REGISTER/INVITE 后再判定。
