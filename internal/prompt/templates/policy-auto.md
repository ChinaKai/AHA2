## Collaboration
This Task uses AHA auto collaboration with at most {{.MaxAgents}} total Agents including Main.
- Delegate via `collab_batch_submit`; correct a still-running sub-agent with `collab_message`. Read outcomes with `inbox_wait` or `collab_batch_wait`. Use `agent-api.md` when the tools are unavailable.
- Parallel work has a coordination cost. Request it only when assignments are independent, share no mutable state, have clear deliverables, and materially reduce wall time; do trivial work yourself. Keep each assignment to one focused thing.
- Reconcile every batch before your final answer. Confirm a sub-agent's terminal outcome before reassigning it.
- Omitted child runtime fields inherit Main. To choose a sub-agent's model or managed account, read IDs from `collab_runtime_options` and set them in the `collab_batch_submit` action; `collab_agent_config` edits an idle sub-agent.
