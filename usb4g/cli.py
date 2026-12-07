"""命令行入口: python3 -m usb4g ..."""
from __future__ import annotations

import argparse
import json
import sys

from .at import AtClient
from .device import find_at_port, list_serial_ports
from .errors import AtError, AtTimeout, PortNotFound, SmsNotSupported, Usb4gError
from .modem import Modem
from .pdu import build_submit_pdus, split_message
from .sms import CNMI_DEFAULT


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(
        prog="usb4g", description="USB 4G 模块(ML307A) 工具集: 短信收发等")
    p.add_argument("-p", "--port", help="AT 串口(默认自动探测), 例如 /dev/ttyUSB2")
    p.add_argument("-b", "--baud", type=int, default=115200, help="波特率, 默认 115200")
    p.add_argument("-q", "--quiet", action="store_true", help="只输出结果, 不输出探测信息")
    sub = p.add_subparsers(dest="command", required=True)

    sub.add_parser("status", help="模块/SIM/网络/短信能力概览")
    sub.add_parser("ports", help="列出系统串口")

    ap = sub.add_parser("at", help="发送任意 AT 命令")
    ap.add_argument("cmds", nargs="+", help="AT 命令, 可多条")
    ap.add_argument("--timeout", type=float, default=8.0)
    ap.add_argument("--data", help="等待 '>' 提示后要写入的数据(PDU hex 或文本)")
    ap.add_argument("--hex", action="store_true", help="--data 按十六进制处理")
    ap.add_argument("--no-ctrl-z", action="store_true", help="不追加 Ctrl-Z(0x1A)")

    sp = sub.add_parser("sms", help="短信功能")
    ssub = sp.add_subparsers(dest="action", required=True)

    c = ssub.add_parser("config", help="按文档 4.1 配置短信功能")
    c.add_argument("--mode", choices=["pdu", "text"], default="pdu", help="收发模式, 默认 PDU")
    c.add_argument("--storage", choices=["SM", "ME", "MT"], help="短信存储器, 默认不改(模块为 ME)")
    c.add_argument("--cnmi", default=CNMI_DEFAULT, help="AT+CNMI 参数, 默认 %s" % CNMI_DEFAULT)
    c.add_argument("--ce-mode", default="off",
                   help="AT+CEMODE: 默认为 off 不修改；指定数值会写配置，可能影响网络并持久保存")
    c.add_argument("--reattach", action="store_true",
                   help="附着方式变了就立即 AT+CFUN=0/1 重新附着(数据会断十几秒)")

    s = ssub.add_parser("send", help="发送短信")
    s.add_argument("number", nargs="?", help="被叫号码, 如 13888888888 / 10086 / +8613800230500")
    s.add_argument("text", nargs="*", help="短信内容(可含空格, 中文自动用 UCS-2)")
    s.add_argument("--pdu", help="直接发送完整 PDU(hex), 不再组包")
    s.add_argument("--mode", choices=["pdu", "text"], default="pdu")
    s.add_argument("--encoding", choices=["auto", "gsm", "ucs2"], default="auto",
                   help="PDU 模式编码, 默认 auto(纯 ASCII 用 GSM7, 否则 UCS-2)")
    s.add_argument("--smsc", default="@default",
                   help="短信中心: @default=用 AT+CSCA? 查询, none=不带 SCA, 或 +86xxx")
    s.add_argument("--report", action="store_true", help="要求状态报告(发送成功回执)")
    s.add_argument("--ref", type=int, default=1, help="长短信引用号, 默认 1")
    s.add_argument("--dry-run", action="store_true", help="只打印 PDU, 不实际发送")
    s.add_argument("--json", action="store_true")

    l = ssub.add_parser("list", help="列举短信")
    l.add_argument("--status", default="all", help="all/unread/read/0..4, 默认 all")
    l.add_argument("--storage", choices=["SM", "ME", "MT"], help="先切换存储器")
    l.add_argument("--mode", choices=["pdu", "text"], default="pdu")
    l.add_argument("--raw", action="store_true", help="打印原始 PDU")
    l.add_argument("--no-merge", action="store_true", help="不拼接长短信")
    l.add_argument("--limit", type=int, help="最多显示多少条")
    l.add_argument("--fmt", help="单行格式, 如 '{index} {sender} {text}'; 给了就不打印正文")
    l.add_argument("--json", action="store_true")

    dec = ssub.add_parser("decode", help="离线解析 PDU(hex), 不需要接模块")
    dec.add_argument("pdus", nargs="+", help="一个或多个 PDU hex(长短信可用 , 分隔多段)")
    dec.add_argument("--json", action="store_true")

    enc = ssub.add_parser("encode", help="离线生成 PDU(hex), 不需要接模块")
    enc.add_argument("number", help="被叫号码")
    enc.add_argument("text", nargs="*", help="短信内容")
    enc.add_argument("--smsc", help="短信中心, 不给则不带 SCA 字段")
    enc.add_argument("--encoding", choices=["auto", "gsm", "ucs2"], default="auto")
    enc.add_argument("--ref", type=int, default=1, help="长短信引用号")
    enc.add_argument("--report", action="store_true", help="要求状态报告")

    r = ssub.add_parser("read", help="读取指定编号短信")
    r.add_argument("index", type=int)
    r.add_argument("--mode", choices=["pdu", "text"], default="pdu")
    r.add_argument("--raw", action="store_true")
    r.add_argument("--delete", action="store_true", help="读取后删除")

    w = ssub.add_parser("watch", help="监听新短信(按 Ctrl-C 结束)")
    w.add_argument("--seconds", type=float, help="监听时长, 默认一直监听")
    w.add_argument("--storage", choices=["SM", "ME", "MT"])
    w.add_argument("--cnmi", default=CNMI_DEFAULT)
    w.add_argument("--delete", action="store_true", help="读取后删除")
    w.add_argument("--raw", action="store_true", help="打印原始上报")
    w.add_argument("--no-merge", action="store_true")

    d = ssub.add_parser("delete", help="删除短信")
    d.add_argument("index", nargs="?", type=int, help="短信编号; 不给则需 --all")
    d.add_argument("--all", action="store_true", help="删除全部")
    d.add_argument("--read-only", action="store_true", help="只删除已读短信")
    return p


def log(msg: str) -> None:
    print(msg, file=sys.stderr)


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    logger = (lambda m: None) if args.quiet else log
    try:
        return dispatch(args, logger)
    except KeyboardInterrupt:
        log("\n已中断")
        return 130
    except SmsNotSupported as exc:
        log("错误: %s" % exc)
        return 3
    except PortNotFound as exc:
        log("错误: %s" % exc)
        return 4
    except (AtError, AtTimeout) as exc:
        log("AT 错误: %s" % exc)
        return 2
    except Usb4gError as exc:
        log("错误: %s" % exc)
        return 1


def dispatch(args, logger) -> int:
    if args.command == "ports":
        infos = list_serial_ports()
        if not infos:
            logger("未发现串口设备")
            return 1
        for i in infos:
            print(i.describe())
        return 0

    if args.command == "at":
        port = args.port or find_at_port(log=logger)
        with AtClient(port, args.baud) as at:
            for cmd in args.cmds:
                data = None
                if args.data is not None:
                    data = bytes.fromhex(args.data) if args.hex else args.data.encode("utf-8")
                r = at.command(cmd, timeout=args.timeout, prompt_data=data,
                               ctrl_z=not args.no_ctrl_z, raise_error=False)
                for ln in r.lines:
                    print(ln)
                print("[%s]" % r.final)
                if not r.ok:
                    return 2
        return 0

    if args.command == "status":
        modem = Modem.open(args.port, args.baud, log=logger)
        try:
            print(json.dumps(modem.status(), ensure_ascii=False, indent=2))
        finally:
            modem.close()
        return 0

    if args.command == "sms":
        return sms_command(args, logger)
    return 1


def _smsc_arg(value: str | None) -> str | None:
    """--smsc 参数 -> build_submit_pdus 的 smsc 参数(None=让 Sms 自己查)。"""
    if value is None or value == "@default":
        return None
    if value.lower() in ("none", ""):
        return ""                                # 空串表示不带 SCA 字段
    return value


def offline_encode(args) -> list[str]:
    """不接模块生成 PDU。--smsc 未给时不带 SCA 字段。"""
    text = " ".join(args.text or [])
    smsc = getattr(args, "smsc", None)
    if smsc and smsc != "@default" and smsc.lower() != "none":
        smsc = smsc
    else:
        smsc = None
    enc, chunks = split_message(text, None if args.encoding == "auto" else args.encoding)
    pdus = build_submit_pdus(
        args.number, text, smsc=smsc,
        encoding=None if args.encoding == "auto" else args.encoding,
        request_report=getattr(args, "report", False), ref=getattr(args, "ref", 1))
    print("编码: %s   分段: %d (%s)" % (enc, len(pdus), ", ".join(str(len(c)) for c in chunks)))
    for i, p in enumerate(pdus, 1):
        raw = bytes.fromhex(p)
        tpdu_len = len(raw) - (raw[0] + 1)
        print("PDU#%d  AT+CMGS=%d\n     %s" % (i, tpdu_len, p))
    return pdus


def decode_arg(item: str):
    """解析一个 decode 参数: 可以是 PDU hex, 多段用 , 分隔, 并尝试拼接。"""
    from .pdu import parse_pdu
    from .sms import MessageAssembler, SmsMessage, _msg_from_pdu

    parts = [x.strip() for x in item.split(",") if x.strip()]
    msgs = [_msg_from_pdu(parse_pdu(h)) for h in parts]
    if len(msgs) > 1:
        asm = MessageAssembler()
        out = []
        for m in msgs:
            full = asm.add(m)
            if full is not None:
                out.append(full)
        return out or [SmsMessage(text="", parts=[m for mm in msgs for m in mm.parts],
                                  raw_pdus=[mm.raw for mm in msgs])]
    return msgs


def sms_command(args, logger) -> int:
    action = args.action

    if action == "decode":
        msgs = [m for item in args.pdus for m in decode_arg(item)]
        for m in msgs:
            if args.json:
                print(json.dumps(m.to_dict(), ensure_ascii=False, indent=2))
            else:
                print(m.describe() if m.describe().strip("| ") else "(无存储信息)")
                for p in m.parts:
                    print("  类型=%s  编码=%s  中心=%s  发件人=%s  编号=%s  分段=%s"
                          % (p.type, p.encoding, p.smsc or "-", p.sender or p.recipient or "-",
                             p.mr if p.mr is not None else "-", p.part_str() or "-"))
                    if p.udh_raw:
                        print("  UDH:", p.udh_raw.hex().upper())
                    if p.quirks:
                        print("  解析备注:", ", ".join(p.quirks))
                print("  内容:", m.text)
        return 0

    if action == "encode":
        offline_encode(args)
        return 0

    if action == "send" and args.dry_run:
        if not args.number:
            logger("需要被叫号码")
            return 2
        offline_encode(args)
        if getattr(args, "smsc", "@default") == "@default":
            logger("(未带短信中心字段; 要按模块的短信中心组 PDU, 请不要用 --dry-run)")
        return 0

    modem = Modem.open(args.port, args.baud, log=logger)
    sms = modem.sms
    try:
        if action == "config":
            ce_raw = str(args.ce_mode).strip()
            if ce_raw.lower() in ("off", "none", "keep", ""):
                ce = None
            else:
                try:
                    ce = int(ce_raw)
                except ValueError:
                    logger("--ce-mode 需要是 0/1/2/3 或 off")
                    return 2
            res = sms.configure(mode=args.mode, storage=args.storage, cnmi=args.cnmi,
                                ce_mode=ce, reattach=args.reattach)
            for cmd, final in res.items():
                print("%-28s -> %s" % (cmd, final))
            st = sms.storage_info()
            for k, v in st.items():
                print("%s: %s 已用 %d / 共 %d" % (k, v["mem"], v["used"], v["max"]))
            for k, v in sms.attach_info().items():
                print("附着[%s] = %s" % (k, v))
            if sms.reattach_needed:
                logger("附着方式改了，要重新附着才生效：重跑一条加 --reattach，"
                       "或 AT+CFUN=1,1 重启射频（数据会断十几秒）")
            return 0

        if action == "send":
            if args.pdu:
                mr = sms.send_pdu_hex(args.pdu, timeout=30)
                print("发送成功, AT+CMGS 返回编号 %s" % mr)
                return 0
            if not args.number:
                logger("需要被叫号码")
                return 2
            text = " ".join(args.text or [])
            if not text:
                logger("短信内容为空")
                return 2
            res = sms.send(args.number, text, mode=args.mode, encoding=args.encoding,
                           smsc=_smsc_arg(args.smsc), request_report=args.report, ref=args.ref)
            if args.json:
                print(json.dumps(res.__dict__, ensure_ascii=False, indent=2))
            else:
                print("发送成功: %d 段, 编码 %s, 模式 %s, 编号 %s"
                      % (res.parts, res.encoding, res.mode, res.mr_list))
                for i, p in enumerate(res.pdus, 1):
                    logger("PDU#%d: %s" % (i, p))
            return 0

        if action == "list":
            sms.set_mode(args.mode)
            msgs = sms.list(status=args.status, storage=args.storage, merge=not args.no_merge)
            if args.limit:
                msgs = msgs[:args.limit]
            if not msgs:
                logger("(没有短信)")
            if args.json:
                print(json.dumps([m.to_dict() for m in msgs], ensure_ascii=False, indent=2))
                return 0
            for m in msgs:
                if args.fmt:
                    print(m.fmt(args.fmt))
                    continue
                print(m.describe())
                print(m.text)
                if args.raw:
                    for p in m.parts:
                        print("  PDU:", p.raw)
                print("-" * 40)
            return 0

        if action == "read":
            sms.set_mode(args.mode)
            msgs = sms.read(args.index, delete=args.delete)
            if args.json:
                print(json.dumps([m.to_dict() for m in msgs], ensure_ascii=False, indent=2))
                return 0
            for m in msgs:
                print(m.describe())
                print(m.text)
                if args.raw:
                    for p in m.parts:
                        print("  PDU:", p.raw)
            return 0

        if action == "delete":
            if args.all or args.index is None:
                code = sms.delete_all(read_only=args.read_only)
                print("已删除(AT+CMGD=%d)" % code)
            else:
                sms.delete(args.index)
                print("已删除编号 %d" % args.index)
            return 0

        if action == "watch":
            sms.configure(mode="pdu", storage=args.storage, cnmi=args.cnmi,
                          require_sms=True, ce_mode=None)
            logger("监听新短信中(Ctrl-C 退出)...")
            n = 0
            for m in sms.watch(seconds=args.seconds, delete=args.delete,
                               merge=not args.no_merge, cnmi=args.cnmi, print_raw=args.raw):
                n += 1
                print(m.describe())
                print(m.text)
                print("-" * 40)
                logger("已收到 %d 条" % n)
            if args.seconds is None:
                return 0
            logger("监听结束, 共 %d 条" % n)
            return 0
    finally:
        modem.close()
    return 1


if __name__ == "__main__":  # pragma: no cover
    sys.exit(main())
