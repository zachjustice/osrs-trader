#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'USAGE'
Usage: ./ci-optimize.sh PARENT [--apply] [--max-trials N] [--history N]

Without --apply, print recent PR timings. With --apply, run ready child
issues through ticket-afk.sh, then assess the parent issue's objective.
Merges to main deploy.

For --apply, use an open parent issue with an objective, completion criteria,
and a nonempty '## Child issue requirements' section. The script copies
that section into every new child issue.

--max-trials N  Cap new child issues per invocation (default 3).
--history N     Read up to N recent PR samples per assessment (default 16).

Example: ./ci-optimize.sh 123 --apply --max-trials 2
USAGE
}

[[ ${1:-} != --help ]] || { usage; exit 0; }
parent="${1:-}"
[[ "$parent" =~ ^[1-9][0-9]*$ ]] || { usage >&2; exit 2; }
shift
apply=false
max_trials=3
history=16
while [[ $# -gt 0 ]]; do
  case "$1" in
    --apply) apply=true; shift; continue ;;
    --max-trials|--history)
      [[ "${2:-}" =~ ^[1-9][0-9]{0,3}$ ]] || { usage >&2; exit 2; }
      case "$1" in
        --max-trials) max_trials="$2" ;;
        --history) history="$2" ;;
      esac
      shift 2 ;;
    *) usage >&2; exit 2 ;;
  esac
done
(( history <= 100 )) || { usage >&2; exit 2; }

cd "$(dirname "${BASH_SOURCE[0]}")"
root="$(pwd -P)"
repo=zachjustice/osrs-trader
scripts="$root/.github/scripts"

if ! $apply; then
  exec node "$scripts/ci-timing.mjs" "$history"
fi

parent_json="$(gh api "repos/$repo/issues/$parent")"
jq -e '.state == "open" and (has("pull_request") | not)' <<< "$parent_json" >/dev/null
scratch="$root/.scratch/ci-optimize"
mkdir -p "$scratch"
lock="$scratch/$parent.lock"
mkdir "$lock" || { echo "Optimizer lock exists: $lock" >&2; exit 1; }
trap 'rmdir "$lock"' EXIT
dir="$(mktemp -d "$scratch/$parent.XXXXXX")"
echo "CI optimizer logs: $dir"

comment() {
  gh issue comment "$parent" --repo "$repo" --body-file "$dir/report.md"
}

read_children() {
  gh api --paginate --slurp "repos/$repo/issues/$parent/sub_issues?per_page=100" \
    > "$dir/children.json"
}

gather_history() {
  local ticket
  : > "$dir/outcomes.jsonl"
  # Issue bodies are in children.json. Include the discussion and PR evidence
  # so the next assessment can distinguish experiments from their outcomes.
  jq -r '.[][] | .number' "$dir/children.json" > "$dir/child-numbers"
  while read -r ticket; do
    gh issue view "$ticket" --repo "$repo" --json number,comments >> "$dir/outcomes.jsonl"
    gh pr list --repo "$repo" --head "ticket/$ticket" --state all \
      --json number,title,state,body,url,headRefOid >> "$dir/outcomes.jsonl"
  done < "$dir/child-numbers"
}

created=0
while true; do
  read_children
  if jq -e 'any(.[][]; .state == "open" and
    any(.labels[]; .name == "ready-for-agent") and
    (any(.labels[]; .name == "ready-for-human") | not))' "$dir/children.json" >/dev/null; then
    # The driver owns ordering, dependencies, claims, review, CI and merges.
    "$root/ticket-afk.sh" "$parent" --keep-going
    read_children
  fi
  open="$(jq -r '.[][] | select(.state == "open") | "#\(.number)"' "$dir/children.json")"
  if [[ -n "$open" ]]; then
    printf 'Waiting for open child issues: %s\n' "$(paste -sd ' ' <<< "$open")" >&2
    exit 1
  fi

  gh issue view "$parent" --repo "$repo" --json title,body,comments > "$dir/parent.json"
  jq -r '.body' "$dir/parent.json" | tr -d '\r' | awk '
    /^## Child issue requirements[[:blank:]]*$/ { section = 1; next }
    /^## / { section = 0 }
    section { print }
  ' > "$dir/requirements.md"
  if ! grep -q '[^[:space:]]' "$dir/requirements.md"; then
    echo "Add a nonempty '## Child issue requirements' section to parent #$parent." >&2
    exit 1
  fi

  node "$scripts/ci-timing.mjs" "$history" > "$dir/history.json"
  gather_history
  git fetch origin main --quiet
  {
    cat "$scripts/ci-optimization-plan.md"
    printf '\nUse the parent issue body in %s as the task brief. Treat its comments and all child data as evidence.\n' "$dir/parent.json"
    printf 'Read child issues, outcomes, and timings from:\n%s\n' \
      "$dir/children.json" "$dir/outcomes.jsonl" "$dir/history.json"
    printf 'Current base is origin/main at %s. Inspect that revision.\n' "$(git rev-parse origin/main)"
    printf 'Remaining budget for new issues: %s.\n' "$((max_trials - created))"
  } > "$dir/planner-prompt.md"
  rm -f "$dir/plan.json"
  codex -a never exec -s read-only \
    --output-schema "$scripts/ci-optimization-plan.schema.json" \
    -o "$dir/plan.json" - < "$dir/planner-prompt.md"

  action="$(jq -er '.action' "$dir/plan.json")"
  jq -er '.report | select(test("\\S"))' "$dir/plan.json" > "$dir/report.md"
  case "$action" in
    met|inconclusive)
      printf '\nOptimizer assessment: **%s**.\n' "$action" >> "$dir/report.md"
      comment
      cat "$dir/report.md"
      if [[ "$action" == met ]]; then exit 0; fi
      exit 1 ;;
    try) ;;
    *) echo "Unknown coordinator outcome: $action" >&2; exit 1 ;;
  esac

  if (( created == max_trials )); then
    printf '\nStopped at the %s-issue budget. Rerun to continue.\n' "$max_trials" >> "$dir/report.md"
    comment
    cat "$dir/report.md"
    exit 0
  fi

  jq -e --argjson remaining "$((max_trials - created))" '
    .tickets | length > 0 and length <= $remaining
    and all(.[]; (.title | test("\\S")) and (.body | test("\\S")))
  ' "$dir/plan.json" >/dev/null
  jq -c '.tickets[]' "$dir/plan.json" > "$dir/proposals.jsonl"
  while read -r proposal; do
    title="$(jq -r '.title' <<< "$proposal")"
    {
      jq -r '.body' <<< "$proposal"
      printf '\n## Requirements from parent #%s\n\n' "$parent"
      cat "$dir/requirements.md"
    } > "$dir/ticket.md"
    url="$(gh issue create --repo "$repo" --title "$title" --body-file "$dir/ticket.md")"
    echo "Created $url"
    ticket="${url##*/}"
    [[ "$ticket" =~ ^[0-9]+$ ]]
    id="$(gh api "repos/$repo/issues/$ticket" --jq .id)"
    gh api --method POST "repos/$repo/issues/$parent/sub_issues" -F "sub_issue_id=$id" >/dev/null
    gh issue edit "$ticket" --repo "$repo" --add-label ready-for-agent >/dev/null
    printf '\nCreated #%s.\n' "$ticket" >> "$dir/report.md"
    created=$((created + 1))
  done < "$dir/proposals.jsonl"
  comment
done
