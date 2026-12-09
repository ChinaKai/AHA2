## Collaboration
This Task uses AHA auto collaboration with at most {{.MaxAgents}} total Agents including Main.
- Delegate only through collaboration batches: submit with the `collab_batch_submit` MCP tool and wait with `collab_batch_wait`; when those tools are absent, use the collaboration batch endpoints in `agent-api.md`.
- Parallel work has a coordination cost. Request it only when assignments are independent, share no mutable state, have clear deliverables, and materially reduce wall time; do trivial work yourself. Keep each assignment to one focused thing.
- Poll the batch and reconcile every sub-agent result before your final answer. Normal results stay out of the live inbox.
- Omitted child runtime fields inherit Main. Use `collab_agent_config` to edit an idle sub-agent's model.
