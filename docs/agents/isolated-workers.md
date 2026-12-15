# Supervised ticket workers

Keep unattended runs paused until the maintainer records a pass for
[#762](https://github.com/zachjustice/osrs-trader/issues/762). Use a trusted
driver checkout. Only the driver holds GitHub credentials and manages host
worktrees. Review [input approvals](issue-tracker.md#approve-agent-inputs)
before starting.

## Prepare an offline worker

The driver needs Git, gh, Node, jq, tar and a local Linux Docker engine.
Choose an audited image by its full local image ID. It must contain Bash,
Git, Python 3, tar and coreutils, allow UID 10001, and contain no credentials.
The driver never pulls an image. Every provider attempt gets a fresh read-only
root filesystem, a writable temporary filesystem and no external network or
host mounts. Only the ticket head and base history, approved prompt, schema,
worker code and the selected task inputs enter the container. Logs and
previews in the driver's ignored `.scratch` directory are private.

Use the supervised exchange for an existing provider that needs network
access. A local Go toolchain image also works for the disposable rehearsal.

```sh
export AGENT_IMAGE="$(docker image inspect --format '{{.Id}}' golang:1.26.7-bookworm)"
export AGENT_EXCHANGE=1
AGENT_TEST_IMAGE="$AGENT_IMAGE" node --test .github/scripts/agent-publisher.test.mjs
```

For ordinary development, prepare the reviewed toolchain image with offline
dependencies. For example, include Go modules in an image-local file proxy
configured in Go's defaults, and provide an offline npm cache and matching
Playwright binaries. Set their paths inside the proposal. The driver clears
the image environment. A fresh toolchain alone cannot run all repository
tests. Never mount personal caches or a Docker socket to make a check pass.
Treat a missing tool as a blocker. Docker attempts have a one-hour timeout,
4 GiB memory limit, two CPUs and a 3 GiB temporary filesystem. The combined
input archive must fit in 128 MiB.

For research, put **only** the task's pseudonymized extracts or market
snapshots into `.scratch/agent-data/ticket-N/` as regular files. The worker
reads copies at `/tmp/task/data/`. Each file's name and digest are part of the
task identity. Do not stage a personal journal. No other phase receives them.

## Exchange a proposed change

1. Run the driver under supervision with `--max-tickets 1 --no-merge`. These
   options still permit real writes to GitHub after approval. Use the local
   rehearsal below to avoid GitHub writes.
2. After input approval the driver pauses with a directory under
   `.scratch/agent-output-previews/ticket-N/exchange/`. Read `job.json` and
   the schema. To work with a provider, use the approved prompt and only the
   necessary source in a separate disposable environment without credentials,
   tools on this host or repository write access. The bundle includes all
   reachable history of the ticket and its base. Keep private inputs local.
3. Save the proposed Bash commands as `proposal.sh` beside `job.json`.
   Never run them on the host. Rerun the driver to execute them in Docker.
   The worker starts in `/tmp/work` on `ticket/N`, with an `origin/main`
   tracking ref for a main-based ticket and no remote. A conflict task
   starts with the base merge in progress. Commit changes inside the worker
   and leave a clean checkout. Write a PR body to `.scratch/pr-body.md`,
   a research report to `.scratch/research-comment.md`, or a review to
   `/tmp/review.json` according to the phase. Use the task's requested
   outcome format on stdout. An example for a disposable review follows.

   ```sh
   git diff --check origin/main...HEAD
   printf '%s\n' '{"ciAssessment":"Disposable review","findings":[]}' > /tmp/review.json
   ```

An image with self-contained, offline `codex` and `claude` compatible
executables can instead run with `AGENT_EXCHANGE` unset. Ordinary online
clients cannot sign in inside the worker. A quota or aborted review retries
in a fresh container with the other provider. A missing worker stops the run.
There is no host fallback. The `--safe` flag requests additional provider
checks without changing the isolation or publication rules.

## Approve publication

The driver pauses for each result and prints a preview path or a private log
path. Review the repository, ticket, PR, head, base, phase, provider, complete
patch, report and response. Verify the pending changes independently. For a
resumed push, inspect the exact commit and its diff in the ticket worktree.
For an open PR, also review the rendered title and body. Include only
sanitized evidence in anything intended for GitHub.

Append the approved digest on its own line to
`.scratch/approved-agent-outputs` in the driver checkout, then rerun.
The driver checks the digest against the current task and exact result,
imports approved changes as a single local commit, and pins pushes to that
commit. A changed input or output needs a new approval. To reject a candidate,
move its pending JSON and proposal out of the preview directory. Keep failed
worker diagnostics private. A failed publication leaves the ticket available
for inspection. Confirm remote state before retrying a partial publication.

A per-ticket directory lock in the common Git directory prevents overlapping
runs, including requeues and `--parallel`. After an abrupt kill, check that no
driver or child remains before removing a stale empty lock directory. Finish
or abandon a legacy local merge manually before resuming.

## Disposable rehearsal

Run `bash .github/scripts/run-agent.test.sh`, `bash ticket-afk.test.sh` and
the Docker test above. The driver rehearsal uses a local bare origin, fake
GitHub and simulated providers. The Docker rehearsal runs both attempts,
denies access to disposable host data, verifies that edits need renewed
approval and exercises the isolated phases. It makes no remote publication.
Keep the tested revision and sanitized outcome for the maintainer's decision.
