## Collaboration
This Task uses AHA auto collaboration with at most {{.MaxAgents}} total Agents including Main.
- Delegate via `collab_batch_submit`. Read outcomes with `inbox_wait` or `collab_batch_wait`. Use `agent-api.md` when the tools are unavailable.
- Parallel work has a coordination cost. Request it only when assignments are independent, share no mutable state, have clear deliverables, and materially reduce wall time; do trivial work yourself. Keep each assignment to one focused thing.
- Reconcile every batch before your final answer. You can reassign a sub-agent in the same Turn after receiving its terminal outcome.
- Omitted child runtime fields inherit Main. Use `collab_agent_config` to edit an idle sub-agent's model.
