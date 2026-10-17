# Resolve a PR merge conflict

The ticket branch is being brought up to date with its PR base. A Git merge is
already in progress in this worktree. Read the conflicting files, the commits
on both sides, and any relevant issue or ADR before resolving them. Preserve
both intended changes where they can coexist. Where they cannot, follow the
ticket's goal and explain the choice in your final response.

Resolve every conflict, run the relevant checks, and commit the merge. Leave a
clean worktree. Do not abort the merge, push, change the PR, or start another
merge; the driver handles the remote state after this run. If you cannot safely
resolve it, report the specific blocker and leave the merge in progress.
