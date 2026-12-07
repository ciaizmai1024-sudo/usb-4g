# CallMachine uncertain 状态锁定

此前 `Transition(token, CallIdle)` 可直接从 `CallUncertain` 返回空闲，只有注释要求调用者先验证；接口本身无法证明验证发生。现禁用该转换，直到实现可信的设备代际绑定恢复。`uint64` 呼叫代计数到上限时拒绝再创建，避免回绕复用旧 token。状态机仍为内存模拟，重启后归零，不是安全 lease，也没有接真实模组。

回归测试覆盖不确定状态不能清除、generation 耗尽及协调器假通话清理。操作可用性下降是有意的；生产恢复不能依靠手动将状态改回 idle。
