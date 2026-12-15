# Resuming ticket reviews

Keep the driver checkout under the operator's control and use one driver per
ticket. Run the [input approval steps](issue-tracker.md#approve-agent-inputs)
before starting a supervised run. Keep unattended operation paused until the
maintainer completes [#762](https://github.com/zachjustice/osrs-trader/issues/762).

On first publication the driver creates a private `.scratch/review-records/`
directory with a random local key. It authenticates each PR record with
HMAC-SHA-256 over the repository, PR number and node ID, branch, base,
reviewed commit, published findings, dispositions and retry counts. Keep this
directory outside worker access, out of Git and out of logs. Protect any
backup like the original. Anyone who controls this directory can rewrite
review decisions.

Restart from the same driver checkout. GitHub comments and review threads
carry published explanations. The driver uses them as prompt context after
approval. Editing or copying one cannot grant review completion, release a
hold or change a retry budget. Use the PR's `ready-for-human` label to stop
for operator input. Once the decision is made, inspect
`./ticket-afk.sh --requeue ISSUE --dry-run` before requeuing.

A missing record requires review from scratch. A changed head requires a new
review and checks for that head. The driver checks again at merge and asks
GitHub to reject a different head. A fix spends one round before pushing,
including when push or publication later fails.

If a record fails verification, stop and inspect the private files. Restore
the key and records together from a trusted current backup. A `.pending`
file can mean an interrupted update. Confirm there is no running publisher
and reconcile the last round with the operator before moving it aside. When
switching machines or taking over an older PR without records, reconcile
outstanding holds and budgets manually before resuming. Never recreate a
record from a public comment.
