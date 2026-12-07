# 假音频双向帧和失败清理测试

对 `AudioBridge` 使用容量 4 的内存 channel 模拟双向输入输出，连续双向处理 500 帧，三次重复通过；非法 PCMU 包长和非法诊断 PCM 帧长均触发退出并关闭两个假设备。此测试以 CPU 可处理速度运行，没有 20 ms 实时节拍、无线网络、丢包、RTP 抖动、真实诊断端口或主观音质，不能视为 10 秒真实通话或性能结论。

ARMv7/CGO=0 Go 全套及 19 项 PTY 测试通过。真正的 audio close/restoration 仍依赖底层 Close/Read 按约定及时返回；USB 断连后不可保证 RAM 状态。
