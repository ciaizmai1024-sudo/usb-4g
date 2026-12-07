# Broker IPC 结果结构的 fail-closed 校验

发现 `call.status` 的 `calls` 字段缺失或为 null 时，Go 的 nil slice 先前会被视为零个呼叫，可能错误报告 idle。现要求 `final=OK` 且 `calls` 明确存在为数组；结果不能混入 `modem.status` 字段。拨号与挂断也必须提供明确空数组且不能混入其他类型状态；不符合结构或 CLCC 无法解析时视为不确定。只读 modem status 必须明确给出两个布尔字段，不接受 call 结果字段。

这是仅在假 Unix socket/PTTY 环境的协议防御，不提供设备 generation、事务身份或防止被信任 broker 错误报告。完整 lease、真实异常恢复与生产部署仍未实现。用户短信回归 63 项和旧 scheduler 模拟 8 项亦通过。
