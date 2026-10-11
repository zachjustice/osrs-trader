# Triage Labels

The skills speak in terms of five canonical triage roles. This file maps those roles to the actual label strings used in this repo's issue tracker.

| Label in mattpocock/skills | Label in our tracker | Meaning                                  |
| --------------------------- | --------------------- | ----------------------------------------- |
| `needs-triage`              | `needs-triage`        | Maintainer needs to evaluate this issue   |
| `needs-info`                | `needs-info`          | Waiting on reporter for more information  |
| `ready-for-agent`           | `ready-for-agent`     | Fully specified, ready for an AFK agent   |
| `ready-for-human`           | `ready-for-human`     | Requires human implementation             |
| `wontfix`                   | `wontfix`              | Will not be actioned                      |
| _(none)_                    | `needs-fix`            | A PR finding is agent-fixable; the PR automation's fixer owns it next |

When a skill mentions a role (e.g. "apply the AFK-ready triage label"), use the corresponding label string from this table.

On pull requests, `ready-for-human`'s meaning broadens from "requires human
implementation" to "a human needs to look at this" — the PR automation
(`.github/scripts/pr-automation.mjs`) also applies it to a PR holding a
human-judgment review finding, a failed check, a fork, or an attempt-cap stop,
none of which mean the PR needs to be implemented from scratch.

Edit the right-hand column to match whatever vocabulary you actually use.
