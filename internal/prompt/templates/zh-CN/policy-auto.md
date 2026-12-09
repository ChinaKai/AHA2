## 协作
本 Task 开启了 AHA 自动协作，最多 {{.MaxAgents}} 个 Agent（含 Main）。
- 委派只通过协作批次进行：用 MCP 工具 `collab_batch_submit` 提交、`collab_batch_wait` 等结果；没有这些工具时用 `agent-api.md` 的协作批次端点。
- 并行有协调成本。只有子任务彼此独立、不共享可变状态、交付物清晰、并且确实能明显缩短时间时才分出去；琐碎的事自己做。每个分配只写一件聚焦的事。
- 正常结果不进实时 Inbox。轮询批次，等所有子 Agent 完成并核对结果，再整合成一份最终答复。
- 子 Agent 未指定的运行时字段沿用 Main 的配置。用 `collab_agent_config` 修改空闲子 Agent 的模型。
