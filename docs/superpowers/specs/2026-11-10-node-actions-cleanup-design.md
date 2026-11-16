# Node Actions Cleanup Design

Remove node-row actions that no longer have a user-facing purpose in the single-node console. The row menu will keep operational lifecycle actions, rename “重新对账” to the clearer “同步用户”, and require confirmation before disruptive synchronization or restart commands.

The selected approach removes “选择” and “Observe”; it keeps “同步用户”, “重启核心”, “编辑”, “注册 Agent”, and “删除”. This preserves recovery and provisioning capabilities while eliminating obsolete node selection and redundant manual observation.
