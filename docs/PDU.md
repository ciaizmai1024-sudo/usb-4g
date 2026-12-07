# PDU 短信结构与本库的处理

参考 3GPP TS 23.040（TPDU 结构）、TS 23.038（字符集/DCS）、TS 24.008 §10.5.4.7（地址）。
本库实现见 `usb4g/pdu.py`（解析与组包）、`usb4g/encoding.py`（GSM 7bit/UCS-2/半字节）。

## 1. 整体框架

```
AT+CMGS=<TPDU 长度>
<SCA><TPDU>          ← 全部用十六进制 ASCII 文本，Ctrl-Z 结束
```

| 字段 | 内容 |
| --- | --- |
| SCA (TP-SCA) | 短信中心。第 1 字节 = 后面字节的个数（含 TON 字节），`00` 表示不带，由网络选中心 |
| TPDU | 真正的协议数据单元，**`AT+CMGS=` 的长度就是这个部分的字节数** |

长度计算：`长度 = 总字节数 - (SCA 长度字节 + 1)`。
例：`0891683108200305F0 | 11000D91688188234896F50000AA09F4F29C1E8193EB37`
→ SCA 字段 `08` + 8 = 9 字节，共 32 字节 → `AT+CMGS=23`。

## 2. 首字节（bit0 是最低位）

| 类型 | bit1-0 MTI | 其他位 |
| --- | --- | --- |
| SMS-DELIVER（MT，网络→模块） | `00` | bit2 TP-UDHI(0x04)，bit3 TP-MMS(0x08)，bit4 TP-OAI(0x10)，bit5 TP-ODB(0x20)，bit6 TP-AOI(0x40)，bit7 TP-FF(0x80) |
| SMS-SUBMIT（MO，模块→网络） | `01` | bit2 TP-RD(0x04)，bit3 TP-VPI(0x08)，bit4 TP-RP(0x10)，bit5 TP-UDHI(0x20)，bit6 TP-RR(0x40)，bit7 TP-MMS(0x80) |
| SMS-STATUS-REPORT | MT 方向也是 `00`（靠结构识别）；MO 方向用 TP-OTI/TP-OMSG 位 | — |

注意 MT 和 MO 的 UDHI 位不是同一个 bit（DELIVER 是 `0x04`，SUBMIT 是 `0x20`）。
本库组包按这张表来（`build_submit_pdus` 生成的首字节实测是 `0x41` = `MTI(01) + TP-RR(0x40)`）。

## 3. 地址字段（TP-OA / TP-DA / TP-RA）

```
[地址长度][TON/NPI][半字节交换后的号码]
```

- **地址长度 = 号码位数（半字节个数）**，ML307A 和文档示例都是这个写法：
  13 位号码写 `0D`，后面占 7 字节。
- TON/NPI：`91`=国际号码（带国家码，前面补 `+`），`81`=国内号码，`A0`=字母数字/未知，`A1`=扩展。
- 号码按半字节交换（每字节低 4 位在前），位数不足补 `F`：
  `+8613800230500` → 去掉 `+` → `8613800230500`（13 位）→ `68 31 08 20 03 05 F0`。

## 4. TP-DCS（数据编码）

| DCS | 含义 | TP-UDL 计数单位 |
| --- | --- | --- |
| `00` | GSM 7bit（默认字母表），含 class 0 | septet 数 |
| `04` | GSM 8bit / 未压缩数据 | 八位组 |
| `08` | UCS-2（中文常见），含 class 0 | 八位组（2 字节/字） |
| `14`/`15` | 状态指示消息 | — |
| `x0..x3` 低 2 位 | 消息 class（0/1/2/3） | — |

ML307A 上报的中文短信 DCS 都是 `0x08`，本库按 UCS-2 解码。

## 5. TP-UDL 与 TP-UD（含 UDH）

TP-UDL 是**用户数据的长度**，单位看 DCS：GSM 7bit 记 septet 数（含 UDH 折算的 septet），
UCS-2/8bit 记字节数。UDH 写在 TP-UD 最前面。

拼接信息 UDH：

```
05 00 03 <ref> <total> <seq>      16 位引用号（IEI=00，最常见）
06 08 04 <ref> <total> <seq>      8 位引用号（IEI=08）
```

同一串短信的各分段 `ref` 相同，`seq` 从 1 开始，`total` 是总段数。
本库 `MessageAssembler` 按 `(发件人, ref)` 归组、按 `seq` 排序拼接；
发送时 `split_message()` 按编码上限拆段并自动加 UDH：

| 编码 | 单段上限 | 多段每段上限 |
| --- | --- | --- |
| GSM 7bit | 160 septet | 153 septet |
| UCS-2 | 70 字 | 67 字 |
| 8bit | 140 | 134 |

## 6. TP-VP（有效期）

只有首字节 TP-VPI(TP-VP 标志) 置位才有这个字段，放在 TP-DCS 之后、TP-UDL 之前。

- 相对格式：`<143` → `4×(N+1)` 分钟；`143≤N≤167` → `15×(N−143)+6` 小时；
  `167<N≤195` → `N−167` 周；`196≤N≤255` → `N−192` 小时（`0xAA=170` ≈ 411 小时）。
- 增强/绝对格式：7 字节半字节交换的 `YY MM DD hh mm ss TZ`。

文档示例的首字节 `0x11` 没置 TP-VPI 位，却带了 `AA` 这个 TP-VP 字节（厂商文档常见的小矛盾）。
本库解析时不单独相信标志位，**按“TP-UDL 与剩余字节数是否自洽”试两种布局**，
所以这类 PDU 也能正确解析（`layout` 会写成 `submit+VP`）。

## 7. SMS-SUBMIT 逐字段拆解（文档 4.2 例子）

```
08 91 683108200305F0   SCA：长度 8 → +8613800230500
11                     首字节：MTI=01(SMS-SUBMIT)，bit4 TP-RP=1
00                     TP-MR（发送参考号，模块自己填）
0D                     TP-DA 地址长度 13 位
91                     TON：国际号码
688188234896F5         → +8618883284695
00                     TP-PID
00                     TP-DCS：GSM 7bit，class 0
AA                     TP-VP：相对有效期
09                     TP-UDL：9 个 septet
F4F29C1E8193EB37       TP-UD：7 字节打包 7bit → "test_pdu7"
```

本库对同一号码、同一文本组包（不带 TP-VP，不带 TP-RP，不要求状态报告）得到：

```
0891683108200305F0 01 00 0D 91 688188234896F5 00 00 09 F4F29C1E8193EB37
                 ↑ 首字节 0x01 = MTI(SMS-SUBMIT)
```

GSM 7bit 打包规则： septet 从低位开始按 7bit 依次塞进字节流（Little-endian 位序），
`test_pdu7` → `F4 F2 9C 1E 81 93 EB 37`（末尾不满 8 位补 0/1，见 `pack_septets`）。

## 8. SMS-DELIVER 和长短信

真实 SMS-DELIVER 样本涉及隐私，发布包不保留。合成示例请见 `tests/test_pdu.py`。
UDL 后的 `05 00 03 30 02 01` 表示一个拼接 UDH（引用号 0x30，共 2 段，第 1 段）；
本库按发送方、引用号等信息重组。非标准 PDU 兼容路径尚需使用独立授权数据验证。

### 本库对 ML307A 上报的容错

标准 SMS-DELIVER 是 `TP-OA | TP-PID | TP-DCS | TP-SC-TS | TP-UDL | TP-UD`，
而 ASR 平台的模块在 TP-OA 之后**多插了一个 `00` 字节**（相当于把 TP-PID 上移到 DCS 前面），
另外还会遇到：首字节 UDHI 置位但没有 UDH、TP-UDL 与实际长度差 1（7bit 尾部填充）。

所以解析函数 `_layouts()` 会按候选布局依次试：

| 布局名 | DCS 前多出的字节 | 有无时间戳 | 时间戳后多出的字节 |
| --- | --- | --- | --- |
| `standard` | 0 | 7 字节 | 0 |
| `pid+deliver` | 1（ML307A/ASR） | 7 字节 | 0 |
| `standard+OVP` / `pid+deliver+OVP` | 0/1 | 7 字节 | 1（TP-OVP） |
| `no-timestamp` | 0 | 无 | 0 |

选择标准是：TP-SC-TS 能解成合法时间 **且** TP-UDL 与剩余用户数据长度自洽。
解析结果里 `layout` 字段会记录用了哪种布局，`quirks` 记录所有异常（`verified=False` 表示只能尽力解析）。

## 9. SMS-STATUS-REPORT

```
[TP-MR][TP-RA(原被叫)][SCTS(送交中心时间)][DTCS(送达时间)][TP-ST][TP-PMC?]
```

TP-ST 常见值：`00` 已送达，`20` 未送达/等待，`21` 已过期，`22` 拥塞，`23` 无法路由，
`24` 被叫注销，`25` 被叫忙，`26` 无响应，`27` 已转移，`2C` 其他故障。

要求回执是在 SMS-SUBMIT 首字节置 TP-RR（`0x40`）；`AT+CNMI` 第 4 参数决定它是走 `+CDS`
还是存到存储区。本库把两种来源都能解析成 `type="status_report"` 的消息，
`text` 直接是中文状态描述（例如 `状态报告: 已送达`）。
`build_status_report_pdu()` 可以自己构造一条（主要用于测试）。
