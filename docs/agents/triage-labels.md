# Triage labels

Skills' canonical triage roles use the same label strings here:

- `needs-triage`: the maintainer needs to evaluate it.
- `needs-info`: waiting on the reporter.
- `ready-for-agent`: fully specified for an AFK agent. See the [ticket kinds and acceptance criteria](issue-tracker.md#ticket-kinds-and-acceptance-criteria).
- `ready-for-human`: needs a human. On PRs the automation
  (`.github/scripts/pr-automation.mjs`) also applies it for a human-judgment
  finding, a failed check, a fork, or an attempt-cap stop.
- `wontfix`: will not be actioned.
- `needs-fix` (repo-only): an agent-fixable PR finding; the PR automation's fixer owns it next.
- `research` (repo-only): routes an eligible child to the supervised findings workflow.
