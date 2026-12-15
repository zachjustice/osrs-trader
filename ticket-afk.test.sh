#!/usr/bin/env bash
# Forced-limit rehearsal for ticket-afk.sh, run against a throwaway repo with
# `gh` and both agent CLIs stubbed.
#
# A usage limit must never reach hand_back. That is
# what burned tickets before the phase loop -- a rate-limited `claude -p` exits
# non-zero, the driver read that as "the agent wants a human", stripped
# ready-for-agent and commented on the issue. Here both engines report a limit on
# the first implement attempt, and the test asserts the driver swapped, waited,
# retried, and left the issue's labels and comments alone.
#
# Native relationship fixtures also exercise filtering, pagination, scheduling,
# blocker validation, and GitHub failures through the actual driver.
#
# The last two scenarios drive a ticket to merge against a stubbed GitHub whose
# PR CI runs follow pr-ci.yml's draft gate, to prove the loop spends one CI run
# per ready head: reviewed and fixed as a draft, marked ready only after a clean
# review, and merged only on a finished run.
#
# Run: bash ticket-afk.test.sh
set -uo pipefail

SRC_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# pwd -P so the harness exercises the same physical paths production does:
# mktemp -d hands back /var/folders/... on macOS, and /var is a symlink.
WORK="$(cd "$(mktemp -d)" && pwd -P)"
trap 'rm -rf "$WORK"' EXIT

ORIGIN="$WORK/origin.git"
REPO_DIR="$WORK/work"
STUBS="$WORK/bin"
export FIXTURE_PROVIDERS="$STUBS"
RECORD="$WORK/gh-calls.log"
STATE="$WORK/stub-state"
mkdir -p "$STUBS" "$STATE"

git init --quiet --bare "$ORIGIN"
git init --quiet -b main "$REPO_DIR"
mkdir -p "$REPO_DIR/.github"
cp -R "$SRC_DIR/.github/scripts" "$REPO_DIR/.github/scripts"
cp -R "$SRC_DIR/.github/prompts" "$REPO_DIR/.github/prompts"
cp "$SRC_DIR/.github/pull_request_template.md" "$REPO_DIR/.github/pull_request_template.md"
# As in the real repo, so the PR body an agent leaves in the worktree is not work.
printf '.scratch/\n' > "$REPO_DIR/.gitignore"
cp "$SRC_DIR/ticket-afk.sh" "$REPO_DIR/ticket-afk.sh"
# Only the disposable driver uses in-process CLI stubs. The real Docker
# boundary and digest checks have a separate rehearsal in agent-publisher.test.mjs.
cp "$SRC_DIR/.github/scripts/fixtures/provider-stub.mjs" "$REPO_DIR/.github/scripts/agent-worker.mjs"
cp "$SRC_DIR/.github/scripts/fixtures/publisher-stub.mjs" "$REPO_DIR/.github/scripts/agent-publisher.mjs"
printf '#!/bin/sh\n[ "$1 $2" = "image inspect" ]\n' > "$STUBS/docker"
chmod +x "$STUBS/docker"
export AGENT_IMAGE="sha256:$(printf '%064d' 1)"
git -C "$REPO_DIR" config user.email test@example.com
git -C "$REPO_DIR" config user.name Test
git -C "$REPO_DIR" add -A
git -C "$REPO_DIR" commit --quiet -m "base"
git -C "$REPO_DIR" remote add origin "$ORIGIN"
git -C "$REPO_DIR" push --quiet -u origin main

# ---------------------------------------------------------------------------
# gh stub: answers the handful of reads one iteration makes, and RECORDS every
# call so the test can assert on what was never done.
#
# With $STATE/flow it also plays GitHub for one PR: draft status, comments,
# labels, and PR CI runs. Runs follow pr-ci.yml's draft gate -- a head pushed
# or opened while the PR is a draft gets a draft run (`changes` skipped), and
# marking a draft ready starts a real run on its head -- so the test can count
# what the loop would really have billed.
# ---------------------------------------------------------------------------
cat > "$STUBS/add-run" <<'STUB'
#!/usr/bin/env bash
id=$(( $(wc -l < "$STATE/runs" 2>/dev/null || echo 0) + 100 ))
kind=real; [[ -f "$STATE/draft" ]] && kind=draft
printf '%s %s %s\n' "$id" "$1" "$kind" >> "$STATE/runs"
STUB
chmod +x "$STUBS/add-run"

# Pushes reach the stubbed GitHub through the bare origin, as they would the
# real one: recorded in order with every gh call, and run as a synchronize event.
cat > "$ORIGIN/hooks/pre-receive" <<'STUB'
#!/usr/bin/env bash
while read -r _old new ref; do
  printf 'push %s %s\n' "$ref" "$new" >> "$RECORD"
  if [[ -f "$STATE/flow" && -f "$STATE/pr-created" && "$ref" == refs/heads/ticket/87 ]]; then
    add-run "$new"
  fi
done
STUB
chmod +x "$ORIGIN/hooks/pre-receive"

cat > "$STUBS/gh" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$RECORD"
joined="$*"
origin_head() { git --git-dir="$ORIGIN" rev-parse refs/heads/ticket/87 2>/dev/null; }
mergeability() {
  if [[ -f "$STATE/conflict" ]] \
      && ! git --git-dir="$ORIGIN" merge-base --is-ancestor refs/heads/main "$(origin_head)"; then
    printf 'CONFLICTING'
    return
  fi
  if [[ -f "$STATE/conflict-stale" ]]; then
    n=$(( $(cat "$STATE/conflict-reads" 2>/dev/null || echo 0) + 1 ))
    printf '%s' "$n" > "$STATE/conflict-reads"
    if [[ $n -eq 1 ]]; then printf 'CONFLICTING'; return; fi
  fi
  printf 'MERGEABLE'
}
# The value after a flag, or after a `key=` prefix.
arg_after() { local prev="" a; for a in "${@:2}"; do [[ "$prev" == "$1" ]] && { printf '%s' "$a"; return; }; prev="$a"; done; }
arg_prefixed() { local a; for a in "${@:2}"; do [[ "$a" == "$1"* ]] && { printf '%s' "${a#"$1"}"; return; }; done; }
case "$joined" in
  *"api repos/"*"/pulls/1/comments"*)
    # An inline review comment: GitHub answers with the whole comment object,
    # and the flow reads findings back out of the stored comments.
    body="$(arg_prefixed body= "$@")"
    if [[ -f "$STATE/flow" ]]; then
      n=$(( $(wc -l < "$STATE/comments.jsonl") + 1 ))
      jq -cn --arg id "IC_$n" --arg body "$body" '{id: $id, body: $body}' >> "$STATE/comments.jsonl"
    fi
    jq -n --arg body "$body" '{node_id: "PRRC_inline", body: $body, diff_hunk: "@@ -1 +1 @@"}' ;;
  *"api graphql"*"FindingThread"*)
    printf '[{"data":{"node":{"reviewThreads":{"nodes":[{"id":"PRRT_inline","comments":{"nodes":[{"id":"PRRC_inline"}]}}]}}}}]' ;;
  *"api repos/"*"/issues/1/comments"*)
    n=$(( $(wc -l < "$STATE/comments.jsonl") + 1 ))
    body="$(arg_prefixed body= "$@")"
    jq -cn --arg id "IC_$n" --arg body "$body" '{node_id: $id, body: $body}'
    if [[ -f "$STATE/edited-finding" && "$body" == "Rename the helper."* ]]; then
      body="${body/Rename the helper./Unapproved edited finding.}"
    fi
    jq -cn --arg id "IC_$n" --arg body "$body" '{id: $id, body: $body}' >> "$STATE/comments.jsonl"
    if [[ "$body" == *"reviewed sha="* && -f "$STATE/approve-review" ]]; then
      node "$INPUTS" preview zachjustice/osrs-trader 87 "$APPROVALS" "$PREVIEW" 1 || exit 1
      jq -r --arg id "IC_$n" '.[] | select(.id == $id) | .digest' "$PREVIEW" >> "$APPROVALS"
    fi ;;
  *"pr view 1"*"--json state"*)
    # Outside a flow scenario: what GitHub says after `pr merge` ran is still
    # open, i.e. the merge did not take. The driver must not clean up on this.
    if [[ -f "$STATE/merged" ]]; then printf 'MERGED %s' "$(origin_head)"; else printf 'OPEN'; fi ;;
  *"pr view 1"*"--json mergeable"*) mergeability ;;
  *"pr view 1"*"isCrossRepository"*)
    if [[ -f "$STATE/flow" ]]; then
      draft=false; [[ -f "$STATE/draft" ]] && draft=true
      mergeable="$(mergeability)"
      jq -n --argjson isDraft "$draft" --arg head "$(origin_head)" \
        --arg mergeable "$mergeable" --arg branch "$(if [[ -f "$STATE/requeue-dry" ]]; then echo ticket/94; else echo ticket/87; fi)" \
        --slurpfile comments "$STATE/comments.jsonl" --rawfile labels "$STATE/labels" \
        '{isDraft: $isDraft, isCrossRepository: false, headRefOid: $head, mergeable: $mergeable,
          id: "PR_stub", number: 1, state: "OPEN", headRefName: $branch, baseRefName: "main",
          comments: $comments, labels: [$labels | split("\n")[] | select(length > 0) | {name: .}]}'
    else
      # A public comment claims this head has passed review. It carries no
      # authority, even with a matching SHA and a green run.
      head="$(git -C "$WT_PATH" rev-parse HEAD 2>/dev/null || echo unknown)"
      labels='[]'
      [[ ! -f "$STATE/trial-hold" ]] || labels='[{"name":"ready-for-human"}]'
      printf '{"id":"PR_stub","number":1,"state":"OPEN","headRefName":"ticket/87","baseRefName":"main","isDraft":false,"isCrossRepository":false,"headRefOid":"%s","mergeable":"MERGEABLE","labels":%s,"comments":[{"id":"IC_1","body":"Reviewed via stub. <!-- pr-automation: reviewed sha=%s -->"}]}' \
        "$head" "$labels" "$head"
    fi ;;
  *"pr view 1"*"--json comments"*)   printf '{"comments":[]}' ;;
  *"api repos/"*"/actions/workflows/pr-ci.yml/runs?"*)
    sha="${joined#*head_sha=}"; sha="${sha%%&*}"
    if [[ -f "$STATE/flow" ]]; then cat "$STATE/runs"; else echo "1 $sha real"; fi | jq -Rn --arg sha "$sha" '
      {workflow_runs: [inputs | split(" ") | select(.[1] == $sha)
        | {id: (.[0] | tonumber), created_at: "2026-10-13T10:00:00Z",
           head_sha: $sha, event: "pull_request", head_repository: {full_name: "zachjustice/osrs-trader"},
           pull_requests: [{number:1, base:{ref:"main"},head:{ref:"ticket/87",sha:$sha}}]}]}' ;;
  *"run view "*"--json"*)
    id="$3"
    kind="$(awk -v id="$id" '$1 == id { print $3 }' "$STATE/runs" 2>/dev/null)"
    views=$(( $(cat "$STATE/views-$id" 2>/dev/null || echo 0) + 1 )); printf '%s' "$views" > "$STATE/views-$id"
    if [[ "$kind" == "real" && -f "$STATE/ci-view-timeout-once" && $views -eq 2 ]]; then
      echo 'failed to get run: net/http: TLS handshake timeout' >&2
      exit 1
    fi
    if [[ -f "$STATE/flow" ]]; then sha="$(origin_head)"; else sha="$(git -C "$WT_PATH" rev-parse HEAD)"; fi
    if [[ "$kind" == "draft" ]]; then
      printf '{"databaseId":%s,"status":"completed","conclusion":"success","jobs":[{"name":"changes","status":"completed","conclusion":"skipped"},{"name":"go","status":"completed","conclusion":"skipped"}]}' "$id"
    elif [[ "$kind" == "real" && $views -eq 1 ]]; then
      # `changes` done, its dependents not created yet: green so far, and not a verdict.
      printf '{"databaseId":%s,"status":"in_progress","conclusion":"","jobs":[{"name":"changes","status":"completed","conclusion":"success"}]}' "$id"
    else
      printf '{"databaseId":%s,"status":"completed","conclusion":"success","jobs":[{"name":"changes","status":"completed","conclusion":"success"},{"name":"go","status":"completed","conclusion":"success"},{"name":"web","status":"completed","conclusion":"skipped"}]}' "$id"
    fi | jq --arg sha "$sha" '. + {event: "pull_request", headSha: $sha}' ;;
  *"api graphql"*"AgentInputSnapshot"*"issue(number:"*)
    if [[ -f "$STATE/fail-ticket" ]]; then exit 23; fi
    title="A stub ticket"
    [[ -f "$STATE/edited-issue" ]] && title="Unapproved issue title"
    jq -n --arg title "$title" --argjson number "$(arg_prefixed number= "$@")" '{
      data: {repository: {id: "R_stub", issue: {
        id: "I_stub", number: $number, title: $title, lastEditedAt: null,
        body: (if $number == 771 then "## Child issue requirements\n\nRun paired trials."
          else "Approved issue body.\n\n## Model and effort\n\n**Sonnet 5.5, high effort.**" end),
        author: {id: "U_owner", login: "owner"},
        comments: {pageInfo: {hasNextPage: false}, nodes: [
          {id: "IC_approved", body: "Approved issue comment.", lastEditedAt: null, author: {id: "U_owner", login: "owner"}},
          {id: "IC_mixed", body: "Unapproved mixed-author issue comment.", lastEditedAt: null, author: {id: "U_guest", login: "guest"}},
          {id: "IC_missing", body: "Unapproved issue comment with missing identity.", lastEditedAt: null}
        ]}
      }}}
    }' ;;
  *"api graphql"*"AgentInputSnapshot"*"pullRequest(number:"*)
    head="$(origin_head)"
    if [[ -f "$STATE/merge-scenario" ]]; then head="$(git -C "$WT_PATH" rev-parse HEAD)"; fi
    jq -n --arg head "$head" --slurpfile posted "$STATE/comments.jsonl" '
      def page($nodes): {pageInfo: {hasNextPage: false}, nodes: $nodes};
      def comment($id; $body; $edit; $author):
        {id: $id, body: $body, lastEditedAt: $edit, author: {login: $author, id: ("U_" + $author)}};
      {data: {repository: {id: "R_stub", pullRequest: {
        id: "PR_stub", number: 1, headRefName: "ticket/87", headRefOid: $head,
        title: "Unapproved PR title", body: "Unapproved PR description", lastEditedAt: null,
        author: {id: "U_owner", login: "owner"},
        comments: page(($posted | map(. + {lastEditedAt: null, author: {id: "U_owner", login: "owner"}})) + [
          comment("IC_pr"; "Approved PR comment."; null; "owner"),
          comment("IC_external"; "Unapproved PR comment."; null; "guest")
        ]),
        reviews: page([comment("PRR_approved"; "Approved review summary."; null; "owner")]),
        reviewThreads: page([{id: "PRRT_inline", comments: page([
          comment("PRRC_inline"; "Rename the helper.\n\n<!-- pr-automation: agent-fixable model=gpt-5.6-terra effort=medium -->"; null; "owner")
        ])},{id: "PRRT_discussion", comments: page([
          comment("PRRC_root"; "Approved thread root."; null; "owner"),
          comment("PRRC_reply"; "Approved reply from guest."; null; "guest"),
          comment("PRRC_external"; "Unapproved review reply."; null; "guest"),
          {id: "PRRC_missing", body: "Unapproved reply with missing edit metadata.", author: {id: "U_owner", login: "owner"}}
        ])}])
      }}}}' ;;
  *"api graphql"*"updateIssueComment"*)
    jq -c --arg id "$(arg_prefixed id= "$@")" --arg body "$(arg_prefixed body= "$@")" \
      'if .id == $id then .body = $body else . end' "$STATE/comments.jsonl" > "$STATE/comments.tmp" \
      && mv "$STATE/comments.tmp" "$STATE/comments.jsonl" ;;
  *"api graphql"*)
    printf '{"data":{"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[]}}}}}' ;;
  *"pr comment 1"*)
    if [[ -f "$STATE/trial" && "$joined" == *"--body-file"* ]]; then
      cat "$(arg_after --body-file "$@")" >> "$STATE/trial-comments"
    fi
    if [[ -f "$STATE/flow" ]]; then
      n=$(( $(wc -l < "$STATE/comments.jsonl") + 1 ))
      body="$(arg_after --body "$@")"
      if [[ -f "$STATE/edited-finding" && "$body" == "Rename the helper."* ]]; then
        body="${body/Rename the helper./Unapproved edited finding.}"
      fi
      jq -cn --arg id "IC_$n" --arg body "$body" '{id: $id, body: $body}' >> "$STATE/comments.jsonl"
      if [[ "$body" == *"reviewed sha="* && -f "$STATE/approve-review" ]]; then
        node "$INPUTS" preview zachjustice/osrs-trader 87 "$APPROVALS" "$PREVIEW" 1 || exit 1
        jq -r --arg id "IC_$n" '.[] | select(.id == $id) | .digest' "$PREVIEW" >> "$APPROVALS"
      fi
    fi ;;
  *"-X DELETE"*"/issues/1/labels/"*)
    label="${joined##*/labels/}"
    grep -vxF -- "$label" "$STATE/labels" > "$STATE/labels.tmp"; mv "$STATE/labels.tmp" "$STATE/labels" ;;
  *"/issues/1/labels"*)              arg_prefixed 'labels[]=' "$@" >> "$STATE/labels"; echo >> "$STATE/labels" ;;
  *"pr ready 1"*"--undo"*)           touch "$STATE/draft" ;;
  *"pr ready 1"*)
    # gh's own behaviour: marking a PR that is already ready changes nothing.
    if [[ -f "$STATE/draft" ]]; then rm -f "$STATE/draft"; add-run "$(origin_head)"; fi ;;
  *"/pulls/1/merge"*)
    [[ -f "$STATE/trial" && "$joined" == *"sha=$(origin_head)"* ]] || exit 1
    touch "$STATE/merged"
    printf '{"merged":true}' ;;
  *"pr merge"*)
    expected="$(arg_after --match-head-commit "$@")"
    [[ -n "$expected" && "$expected" == "$(origin_head)" ]] || exit 1
    [[ -f "$STATE/flow" ]] && touch "$STATE/merged" ;;
  *"pr create"*)
    touch "$STATE/pr-created"
    cp "$(arg_after --body-file "$@")" "$STATE/pr-body.md"
    [[ "$joined" == *"--draft"* ]] && touch "$STATE/draft"
    [[ -f "$STATE/flow" ]] && add-run "$(origin_head)" ;;
  *"pr list"*"--head ticket/87"*)
    if [[ -f "$STATE/flow" ]]; then
      if [[ ! -f "$STATE/pr-created" ]]; then
        printf '[]'
      else
        state=OPEN; [[ -f "$STATE/merged" ]] && state=MERGED
        printf '[{"number":1,"state":"%s","headRefOid":"%s","baseRefName":"main"}]' "$state" "$(origin_head)"
      fi
    elif [[ ! -f "$STATE/committed" ]] \
        || { [[ -f "$STATE/stop-scenario" ]] && [[ ! -f "$STATE/pr-created" ]]; }; then
      printf '[]'
    elif [[ -f "$STATE/merge-scenario" ]]; then
      # Open at the pushed head, so derive-phase walks review -> merge.
      printf '[{"number":1,"state":"OPEN","headRefOid":"%s","baseRefName":"main"}]' \
        "$(git -C "$WT_PATH" rev-parse HEAD 2>/dev/null || echo unknown)"
    else
      # A merged PR, so the first scenario reaches a clean terminal phase
      # instead of trying to open a real PR.
      printf '[{"number":1,"state":"MERGED","headRefOid":"deadbeef"}]'
    fi ;;
  *"pr list"*"--head ticket/94"*) printf '[{"number":1,"state":"OPEN","headRefOid":"%s"}]' "$(origin_head)" ;;
  *"pr list"*"--head ticket/"*) printf '[]' ;;
  # The inflight guard, which reads ticket NUMBERS rather than a count. Empty
  # unless a scenario names some in $STATE/inflight.
  *"pr list"*"--state open"*)        cat "$STATE/inflight" 2>/dev/null ;;
  *"/actions/runs/"*)
    run="${joined#*/actions/runs/}"; run="${run%%[ /]*}"
    baseline="$(git --git-dir="$ORIGIN" rev-parse refs/heads/main)"
    revision="$baseline"; (( run % 2 )) && revision="$(origin_head)"
    if [[ "$joined" == *"/jobs?"* ]]; then
      wait=120
      if (( run % 2 )); then
        wait=100
        [[ "$(cat "$STATE/trial")" != below ]] || wait=115
      fi
      end="$(printf '2026-10-13T10:%02d:%02dZ' "$((wait / 60))" "$((wait % 60))")"
      jq -cn --arg end "$end" '
        {total_count: 2, jobs: [
          {name:"changes",conclusion:"success",started_at:"2026-10-13T10:00:00Z",completed_at:"2026-10-13T10:00:01Z",steps:[]},
          {name:"go",conclusion:"success",started_at:"2026-10-13T10:00:01Z",completed_at:$end,steps:[]}
        ]}'
    else
      jq -cn --argjson id "$run" --arg sha "$revision" '
        {id:$id, html_url:"https://github.com/zachjustice/osrs-trader/actions/runs/\($id)",
         path:".github/workflows/pr-ci.yml", run_attempt:1, head_sha:$sha, event:"pull_request",
         status:"completed", conclusion:"success", created_at:"2026-10-13T10:00:00Z"}'
    fi ;;
  *"api user"*)                      printf 'stub-login' ;;
  *"/sub_issues?per_page=100"*)
    if [[ -f "$STATE/fail-children" ]]; then echo "GitHub unavailable" >&2; exit 23; fi
    if [[ -f "$STATE/children.json" ]]; then
      cat "$STATE/children.json"
    else
      printf '[[{"number":87,"repository_url":"https://api.github.com/repos/zachjustice/osrs-trader","state":"open","labels":[{"name":"ready-for-agent"}],"assignees":[{"login":"stub-login"}],"body":""}]]'
    fi ;;
  *"api -H "*"issues/771")
    printf '{"number":771,"state":"open"}' ;;
  *"api "*"/issues/"*)
    num="${joined#*/issues/}"; num="${num%% *}"
    query="${!#}"
    if [[ -f "$STATE/blocker-$num.json" ]]; then
      jq -r "$query" "$STATE/blocker-$num.json"
    else
      printf '{"issue_dependencies_summary":{"blocked_by":0}}' | jq -r "$query"
    fi
    exit $? ;;
  *"issue view "*"--json body"*) printf 'Body.\n\n## Model and effort\n\n**Sonnet 5.5, high effort.**\n' ;;
  *"issue view "*"--json title"*) printf 'A stub ticket' ;;
  *"issue view 99"*"--json labels"*)  printf 'ready-for-agent' ;;
  # Real gh rejects a ref that is not an issue number.
  *"issue view 366-production"*) echo 'invalid issue format: "366-production"' >&2; exit 1 ;;
  *"issue view 94"*"--json labels"*)
    if [[ -f "$STATE/requeue-dry" ]]; then printf '["ready-for-human"]'; else printf 'ready-for-agent'; fi ;;
  *"issue view "*"--json labels --jq .labels"*)
    if [[ -f "$STATE/research" ]]; then
      printf '[{"name":"ready-for-agent"},{"name":"research"}]'
    else
      printf '[{"name":"ready-for-agent"}]'
    fi ;;
  *"issue view "*"--json labels"*)
    if [[ -f "$STATE/human" ]]; then
      printf 'ready-for-human'
    else
      printf 'ready-for-agent'
    fi ;;
  *"issue edit 87"*"--add-assignee"*) ;;
  *"issue edit 87"*"--add-label ready-for-human"*) touch "$STATE/human" ;;
  *)                                  ;;
esac
exit 0
STUB
chmod +x "$STUBS/gh"
cat > "$STUBS/sleep" <<'STUB'
#!/usr/bin/env bash
[[ "$1" == 5 ]] && exit 0
exec /bin/sleep "$@"
STUB
chmod +x "$STUBS/sleep"

# ---------------------------------------------------------------------------
# Agent stubs: both report a usage limit on their first invocation. On the
# second, claude does the work (a commit, which is what run_implement checks).
#
# AGENT_REPLY_MODE=flow instead plays a whole ticket without limits: claude
# implements, codex's first review raises one agent-fixable finding, its fix
# round answers it, and every later review is clean.
# ---------------------------------------------------------------------------
cat > "$STUBS/agent-flow" <<'STUB'
#!/usr/bin/env bash
engine="$1"; shift
# FLOW_LIMIT_ON="review fix": the first attempt at each named phase finds BOTH
# engines out of quota. Each prints a transcript line first, which is the text
# the driver must keep off the terminal for the phases it runs quietly.
phase=implement
if [[ "$engine" == "codex" && "${!#}" == "-" ]]; then
  cat > "$STATE/codex-prompt.txt"
else
  printf '%s\n' "$*" > "$STATE/claude-prompt.txt"
fi
prev=""
for arg in "$@"; do
  case "$arg" in
    --output-schema|--json-schema) phase=review ;;
  esac
  [[ "$prev" == "--output-format" && "$arg" == "text" ]] && phase=fix
  prev="$arg"
done
[[ "$engine" == "codex" && "$phase" == "implement" && "${!#}" == "-" ]] && phase=fix
if [[ "$engine" == "codex" && "$phase" == "fix" ]]; then
  cp "$STATE/codex-prompt.txt" "$STATE/fix-prompt.txt"
fi
if [[ " ${FLOW_LIMIT_ON:-} " == *" $phase "* && ! -f "$STATE/limit-spent-$phase" ]]; then
  printf '%s transcript line that must stay off the terminal\n' "$engine"
  echo "You've hit your usage limit."
  [[ "$engine" == "claude" ]] && touch "$STATE/limit-spent-$phase"
  exit 1
fi
if [[ -f "$STATE/trial" ]]; then
  trial="$(cat "$STATE/trial")"
  if [[ "$phase" == "implement" ]]; then
    printf 'worker researched trial\n' >> "$RECORD"
    if [[ "$trial" != missing ]]; then
      jq -n --arg head "$(git rev-parse HEAD)" '
        def url($id): "https://github.com/zachjustice/osrs-trader/actions/runs/\($id)";
        {head:$head, methods:"Paired the same workload.", gaps:[],
         cohorts:[{name:"go", pairs:[range(100;106;2) | {before:url(.), after:url(.+1)}]}]}
      ' > .scratch/research-comment.md
    fi
    exit 0
  fi
  if [[ "$phase" == "review" ]] && grep -q 'Timing review after green CI' "$STATE/codex-prompt.txt"; then
    printf 'reviewer inspected timing evidence\n' >> "$RECORD"
    assessment="The runner conditions are inconclusive."
    if [[ "$trial" == verified || "$trial" == held ]]; then
      assessment="Timing evidence verified: Three comparable pairs saved 20 seconds."
    fi
    [[ "$trial" != held ]] || touch "$STATE/trial-hold"
    prev=""
    for arg in "$@"; do
      if [[ "$prev" == "-o" ]]; then
        jq -n --arg assessment "$assessment" '{ciAssessment:$assessment, abortReason:null, findings:[]}' > "$arg"
        exit 0
      fi
      prev="$arg"
    done
    exit 1
  fi
fi
# Whichever engine implements writes the PR body where the prompt says, and
# drops the template's issue link while filling it in, mentioning the ticket
# only without a closing keyword.
body_file="$(printf '%s' "$*" | grep -o 'PR body to `[^`]*`' | sed 's/PR body to `\(.*\)`/\1/')"
if [[ -n "$body_file" ]]; then
  printf '## Summary\n\nRenames the helper #87 asked for.\n\n## Verification\n\n- [x] stub checks\n' > "$body_file"
fi
# FLOW_ABORT_REVIEW=1: every review reports it could not be carried out, the
# way #439's did when codex's tool host timed out on every call. Claude prints
# its payload as structured output; codex writes it to its -o file.
if [[ "$phase" == "review" && -n "${FLOW_ABORT_REVIEW:-}" ]]; then
  printf '%s\n' "$engine" >> "$STATE/aborted-reviews"
  payload='{"ciAssessment":"CI was not checked.","abortReason":"'"$engine"' tool calls timed out before the diff was read.","findings":[]}'
  if [[ "$engine" == "claude" ]]; then
    printf '{"structured_output":%s}' "$payload"
    exit 0
  fi
  prev=""
  for arg in "$@"; do [[ "$prev" == "-o" ]] && printf '%s' "$payload" > "$arg"; prev="$arg"; done
  exit 0
fi
if [[ "$phase" == "implement" ]]; then
  git commit --quiet --allow-empty -m "stub implement" && touch "$STATE/committed"
  printf 'Implemented the ticket.\n\nOUTCOME: complete\n'
  exit 0
fi
out="" review=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --output-schema) review=1; shift 2 ;;
    -o) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
if [[ $review -eq 1 ]]; then
  n=$(( $(cat "$STATE/reviews" 2>/dev/null || echo 0) + 1 )); printf '%s' "$n" > "$STATE/reviews"
  findings='[]'
  anchor='"file":null,"line":null'
  [[ -n "${FLOW_ANCHORED_FINDING:-}" ]] && anchor='"file":"shared.txt","line":1'
  if [[ $n -eq 1 ]]; then
    findings='[{"summary":"Rename the helper.",'"$anchor"',"disposition":"agent-fixable","fixModel":"gpt-5.6-terra","fixEffort":"medium"}]'
  fi
  printf '{"ciAssessment":"No CI runs on a draft.","findings":%s}' "$findings" > "$out"
  exit 0
fi
if git rev-parse -q --verify MERGE_HEAD >/dev/null 2>&1; then
  printf 'resolved from both branches\n' > shared.txt
  git add shared.txt
  git commit --quiet --no-edit
  printf 'Resolved and committed the merge.\n'
  exit 0
fi
# A fix round: answer every finding the prompt on stdin names.
ids="$(grep -o 'thread id: `[^`]*`' "$STATE/codex-prompt.txt" | sed 's/thread id: `\(.*\)`/\1/')"
git commit --quiet --allow-empty -m "stub fix"
printf 'Fixed.\n\nOUTCOMES: ['
sep=""
for id in $ids; do printf '%s{"threadId":"%s","outcome":"fixed","note":"Renamed it."}' "$sep" "$id"; sep=","; done
printf ']\n'
STUB
chmod +x "$STUBS/agent-flow"

for engine in claude codex; do
  cat > "$STUBS/$engine" <<STUB
#!/usr/bin/env bash
[[ "\${AGENT_REPLY_MODE:-}" == "flow" || ( -f "\$STATE/merge-scenario" && "\$*" == *"--output-schema"* ) ]] && exec agent-flow "$engine" "\$@"
count_file="\$STATE/$engine-count"
count=\$(( \$(cat "\$count_file" 2>/dev/null || echo 0) + 1 ))
printf '%s' "\$count" > "\$count_file"
printf '%s\\n' "$engine invocation \$count" >> "\$STATE/order"
if [[ "\${AGENT_REPLY_MODE:-}" == "stop" && "$engine" == "claude" ]]; then
  git commit --quiet --allow-empty -m "stub implement" && touch "\$STATE/committed"
  printf 'Committed cleanly.\\n\\nImplemented the ticket.\\n\\n<promise>STOP</promise>\\n'
  exit 0
fi
if [[ "\${AGENT_REPLY_MODE:-}" == "research" && "$engine" == "claude" ]]; then
  printf '%s\\n' "\$*" > "\$STATE/research-prompt.txt"
  comment_file="\$(printf '%s' "\$*" | grep -o '\`[^\`]*research-comment.md\`' | tr -d '\`')"
  printf 'Findings for the stub ticket.\\n' > "\$comment_file"
  printf 'Wrote the findings.\\n\\nOUTCOME: complete\\n'
  exit 0
fi
if [[ "\${AGENT_REPLY_MODE:-}" == "blocked" && "$engine" == "claude" ]]; then
  git commit --quiet --allow-empty -m "stub partial work" && touch "\$STATE/committed"
  printf 'Partial implementation committed.\\n\\nOUTCOME: blocked\\nBLOCKER: Needs an operator decision.\\n'
  exit 0
fi
if [[ \$count -le 1 ]]; then
  echo "You've hit your usage limit."
  exit 1
fi
if [[ "$engine" == "claude" ]]; then
  git commit --quiet --allow-empty -m "stub implement" && touch "\$STATE/committed" && echo "committed"
fi
exit 0
STUB
  chmod +x "$STUBS/$engine"
done

export PATH="$STUBS:$PATH"
# WT_PATH lets the gh stub read the worktree's real HEAD, so the reviewed marker
# it reports back matches what derive-phase is comparing against.
WT_PATH="$WORK/wt/osrs-ticket-87"
export RECORD STATE WT_PATH ORIGIN

# Approve only the fixture revisions named here. Production never approves a
# digest on its own, including for findings the review phase just posted.
APPROVALS="$REPO_DIR/.scratch/approved-agent-inputs"
PREVIEW="$WORK/approval-preview.json"
INPUTS="$REPO_DIR/.github/scripts/agent-inputs.mjs"
mkdir -p "$(dirname "$APPROVALS")"
node "$INPUTS" preview zachjustice/osrs-trader 87 "$APPROVALS" "$PREVIEW" || exit 1
jq -e 'all(.[]; .id != "IC_missing")' "$PREVIEW" >/dev/null || exit 1
jq -r '.[] | select(.id == "I_stub" or .id == "IC_approved") | .digest' "$PREVIEW" > "$APPROVALS"
jq -n -c --arg body $'Rename the helper.\n\n<!-- pr-automation: agent-fixable model=gpt-5.6-terra effort=medium -->' \
  '{id: "IC_1", body: $body}' > "$STATE/comments.jsonl"
node "$INPUTS" preview zachjustice/osrs-trader 87 "$APPROVALS" "$PREVIEW" 1 || exit 1
jq -e 'all(.[]; .id != "PRRC_missing")' "$PREVIEW" >/dev/null || exit 1
jq -r '.[] | select(.id == "IC_1" or .id == "IC_pr" or .id == "PRR_approved"
  or .id == "PRRC_root" or .id == "PRRC_reply" or .id == "PRRC_inline") | .digest' "$PREVIEW" >> "$APPROVALS"
cp "$APPROVALS" "$WORK/approvals"

# The same ticket cannot have two publishers, even when parallel work on
# different tickets is allowed. A rejected run must leave the owner's lock alone.
LOCK="$REPO_DIR/.git/ticket-afk-87.lock"
mkdir "$LOCK" || exit 1
for args in "6 --parallel" "--requeue 87"; do
  if "$REPO_DIR/ticket-afk.sh" $args --worktree-dir "$WORK/wt" > "$WORK/locked" 2>&1 ||
      ! grep -q 'Cannot lock ticket #87' "$WORK/locked" || [[ ! -d "$LOCK" ]]; then
    cat "$WORK/locked"
    echo "FAIL concurrent ticket publisher was not refused"
    exit 1
  fi
done
rmdir "$LOCK" || exit 1
echo "ok   parallel and requeue respect the ticket publication lock"
: > "$RECORD"

# LIMIT_RETRY_INTERVAL=2 so the wait is observable but the test is not. It is
# used only because the stub names no reset time; a real reset stamp is floored
# at parse-limit-reset.mjs's MIN_WAIT_SECONDS.
OUT="$WORK/driver-out.txt"
LIMIT_RETRY_INTERVAL=2 PHASE_CAP=6 \
  "$REPO_DIR/ticket-afk.sh" 6 --base-branch main \
  --worktree-dir "$WORK/wt" > "$OUT" 2>&1
DRIVER_STATUS=$?

FAILURES=0
check() {
  local what="$1"; shift
  if "$@"; then
    printf 'ok   %s\n' "$what"
  else
    printf 'FAIL %s\n' "$what"
    FAILURES=$((FAILURES + 1))
  fi
}
# -- because every pattern here starts with a dash: without it grep reads
# "--add-label ready-for-human" as an option and fails, which would make each
# not_in_rec assertion pass for the wrong reason.
in_out()      { grep -qF -- "$1" "$OUT"; }
not_in_out()  { ! grep -qF -- "$1" "$OUT"; }
not_in_out_re() { ! grep -qE -- "$1" "$OUT"; }
in_rec()      { grep -qF -- "$1" "$RECORD"; }
not_in_rec()  { ! grep -qF -- "$1" "$RECORD"; }

check "the driver exits 0 rather than failing on the limit" test "$DRIVER_STATUS" -eq 0
check "the implement phase ran" in_out "implement"
check "claude was tried first" grep -q '^claude invocation 1$' "$STATE/order"
check "codex picked the phase up after claude's limit" grep -q '^codex invocation 1$' "$STATE/order"
check "the swap was announced" in_out "retrying the same prompt on codex"
check "unapproved worker output stays off the terminal" not_in_out "You've hit your usage limit."
check "both engines limited was detected" in_out "both engines reported a usage limit"
check "the driver waited in process" in_out "usage limit wait is over"
check "a log that is not a terminal gets no progress line per interval" \
  not_in_out_re "waiting out the usage limit: [0-9]+s"
check "...nor any spinner frames or cursor control" not_in_out $'\033'
check "the phase was retried after the wait" grep -q '^claude invocation 2$' "$STATE/order"
check "the ticket reached a terminal phase" in_out "merged"
# The stub keeps listing #87 open and ready after its merge, as GitHub does when
# the PR merged into a non-default branch or the sub-issue list lags the close.
check "the loop runs until the frontier is empty" in_out "Frontier is empty"
check "a merged ticket still listed as ready is not taken again" \
  test "$(grep -c 'ticket:   #87' "$OUT")" -eq 1

# Positive control: prove the recording works at all, so the three assertions
# below are about what the driver did and not about an empty file.
check "gh calls were recorded" in_rec "--add-assignee @me"

# The point of the whole exercise.
check "ready-for-agent was never stripped" not_in_rec "--remove-label ready-for-agent"
check "ready-for-human was never added"    not_in_rec "--add-label ready-for-human"
check "no comment was posted on the issue" not_in_rec "issue comment"

printf '\n--- scenario 2: a merge that did not take ---\n'
# ---------------------------------------------------------------------------
# Second scenario: the merge phase is reached but GitHub reports the PR did not
# merge. The cleanup that follows a merge deletes the worktree and the local
# branch, so this is the driver's only irreversible step -- it must hand the
# ticket back with the work intact rather than report success.
# ---------------------------------------------------------------------------
rm -rf "$WORK/wt2" "$STATE"; mkdir -p "$STATE"
: > "$RECORD"
touch "$STATE/merge-scenario" "$STATE/comments.jsonl"
echo 1 > "$STATE/reviews"
WT_PATH="$WORK/wt2/osrs-ticket-87"
export WT_PATH
# Best-effort: scenario 1 may not have pushed the branch at all.
git -C "$REPO_DIR" worktree remove --force "$WORK/wt/osrs-ticket-87" >/dev/null 2>&1 || true
git -C "$REPO_DIR" branch -D ticket/87 >/dev/null 2>&1 || true
git -C "$REPO_DIR" push --quiet origin --delete ticket/87 >/dev/null 2>&1 || true

LIMIT_RETRY_INTERVAL=2 PHASE_CAP=8 \
  "$REPO_DIR/ticket-afk.sh" 6 --base-branch main \
  --worktree-dir "$WORK/wt2" > "$WORK/merge-out.txt" 2>&1
MERGE_STATUS=$?

OUT="$WORK/merge-out.txt"
check "the driver reports the ticket was handed back" test "$MERGE_STATUS" -ne 0
check "the merge phase was reached" in_out "merge"
check "an unmerged PR is not reported as merged" in_out "did not merge"
check "the branch and worktree are kept" in_out "worktree kept"
check "the local branch still exists" \
  git -C "$REPO_DIR" show-ref --verify --quiet refs/heads/ticket/87
check "the worktree still exists" test -d "$WORK/wt2/osrs-ticket-87"
# Positive control for this scenario: the merge really was attempted, so the
# assertions above are about the guard and not about never getting there.
check "the merge was attempted" in_rec "pr merge"
# ...and that it got there through real phase derivation (gh-pr-state.mjs read
# the PR's CI run) and a genuine review, despite the matching public marker.
check "ordinary comments cannot establish review" in_out "phase=review"
check "PR state was really gathered" in_rec "run view 1"
check "an already-open ready PR with a finished run is neither re-readied nor waited on" \
  not_in_out_re "phase=(ready|wait-ci)"

printf '\n--- scenario 3: the inflight guard vs. resuming a killed run ---\n'
# ---------------------------------------------------------------------------
# A killed run resumes from git, GitHub and authenticated records. The inflight guard used to refuse to start at all
# whenever ANY ticket/* PR was open -- including the one the killed run had just
# opened -- which made the routine case unresumable. It must now refuse only on
# a PR this loop will not itself pick up.
#
# Scenario 2 left ticket/87's branch, worktree and open PR exactly as a killed
# run would, so this re-enters on that.
# ---------------------------------------------------------------------------
: > "$RECORD"
rm -f "$STATE/human" # simulate a person re-queuing the handed-back ticket
printf '87\n' > "$STATE/inflight"
LIMIT_RETRY_INTERVAL=2 PHASE_CAP=8 \
  "$REPO_DIR/ticket-afk.sh" 6 --base-branch main \
  --worktree-dir "$WORK/wt2" > "$WORK/resume-out.txt" 2>&1 || true

OUT="$WORK/resume-out.txt"
check "an open PR for a resumable ticket does not block the start" \
  not_in_out "Refusing to start"
check "the killed run's own ticket is picked back up" in_out "ticket:   #87"
check "it resumes at a derived phase rather than re-implementing" in_out "merge"
check "a verified review resumes without another reviewer" not_in_out "phase=review"

# The safety net the guard actually exists for: a ticket/* PR that is NOT on
# this loop's frontier -- hand-opened, or for a ticket someone else claimed.
: > "$RECORD"
printf '99\n' > "$STATE/inflight"
LIMIT_RETRY_INTERVAL=2 \
  "$REPO_DIR/ticket-afk.sh" 6 --base-branch main \
  --worktree-dir "$WORK/wt3" > "$WORK/foreign-out.txt" 2>&1
FOREIGN_STATUS=$?

OUT="$WORK/foreign-out.txt"
check "a ticket/* PR the loop will not resume still stops it" in_out "Refusing to start"
check "the refusal names the ticket"                          in_out "#99"
check "refusing to start is not a failure"  test "$FOREIGN_STATUS" -eq 0
check "it stopped before claiming anything" not_in_rec "--add-assignee @me"

# A hand-opened ticket/* branch need not end in an issue number. It is still
# foreign, but there is no issue to read labels from.
: > "$RECORD"
printf '366-production\n' > "$STATE/inflight"
LIMIT_RETRY_INTERVAL=2 \
  "$REPO_DIR/ticket-afk.sh" 6 --base-branch main \
  --worktree-dir "$WORK/wt3" > "$WORK/named-out.txt" 2>&1
NAMED_STATUS=$?

OUT="$WORK/named-out.txt"
check "a non-numeric ticket/* branch stops the start too" in_out "Refusing to start"
check "the refusal names the branch"                     in_out "ticket/366-production"
check "a non-numeric branch is not an error"   test "$NAMED_STATUS" -eq 0
check "it never looks the branch up as an issue" not_in_rec "issue view 366-production"

printf '\n--- scenario 4: an unexplained STOP after a clean commit ---\n'
git -C "$REPO_DIR" worktree remove --force "$WORK/wt2/osrs-ticket-87" >/dev/null 2>&1 || true
git -C "$REPO_DIR" branch -D ticket/87 >/dev/null 2>&1 || true
git -C "$REPO_DIR" push --quiet origin --delete ticket/87 >/dev/null 2>&1 || true
rm -rf "$STATE"; mkdir -p "$STATE"
touch "$STATE/stop-scenario"
: > "$RECORD"
WT_PATH="$WORK/wt4/osrs-ticket-87"
export WT_PATH
AGENT_REPLY_MODE=stop PHASE_CAP=8 \
  "$REPO_DIR/ticket-afk.sh" 6 --base-branch main \
  --worktree-dir "$WORK/wt4" > "$WORK/stop-out.txt" 2>&1
STOP_STATUS=$?

OUT="$WORK/stop-out.txt"
check "the unexplained STOP does not hand the ticket back" test "$STOP_STATUS" -eq 0
check "the contradictory tag is explained in the log" in_out "ignored an unexplained STOP tag"
check "a PR is opened for the committed work" in_rec "pr create"
# The stop-mode agent writes no PR body.
check "with no body from the agent, the PR body is the template" \
  diff -B <(grep -vF "issues/" "$REPO_DIR/.github/pull_request_template.md") \
    <(grep -vF -e "issues/" -e "Generated with" "$STATE/pr-body.md")
check "the fallback to the template is logged" in_out "left no PR body"
check "the template's issue link points at the ticket" grep -qF "/issues/87)" "$STATE/pr-body.md"
check "the filled-in link closes the ticket without a second Closes line" \
  test "$(grep -cF "Closes #87." "$STATE/pr-body.md")" -eq 0
check "the ticket is not labelled for a human" not_in_rec "--add-label ready-for-human"

printf '\n--- scenario 5: a real blocker after a partial commit ---\n'
git -C "$REPO_DIR" worktree remove --force "$WORK/wt4/osrs-ticket-87" >/dev/null 2>&1 || true
git -C "$REPO_DIR" branch -D ticket/87 >/dev/null 2>&1 || true
git -C "$REPO_DIR" push --quiet origin --delete ticket/87 >/dev/null 2>&1 || true
rm -rf "$STATE"; mkdir -p "$STATE"
: > "$RECORD"
WT_PATH="$WORK/wt5/osrs-ticket-87"
export WT_PATH
AGENT_REPLY_MODE=blocked PHASE_CAP=8 \
  "$REPO_DIR/ticket-afk.sh" 6 --base-branch main \
  --worktree-dir "$WORK/wt5" > "$WORK/block-out.txt" 2>&1
BLOCK_STATUS=$?

OUT="$WORK/block-out.txt"
check "the explicit blocker hands the ticket back" test "$BLOCK_STATUS" -ne 0
check "the private hand-back retains the blocker reason" in_out "Needs an operator decision."
check "the public hand-back excludes worker logs and reasons" \
  bash -c 'test -s "$1" && ! grep -qE "Needs an operator decision|Partial implementation" "$1"' \
    _ "$REPO_DIR/.scratch/afk-logs/handback-87.md"
check "no PR is opened for partial work" not_in_rec "pr create"
check "the ticket is labelled for a human" in_rec "--add-label ready-for-human"

printf '\n--- scenario 6: a handed-back PR and stale sub-issue labels ---\n'
printf '87\n' > "$STATE/inflight"
: > "$RECORD"
"$REPO_DIR/ticket-afk.sh" 6 --base-branch main \
  --worktree-dir "$WORK/wt6" > "$WORK/handed-back-out.txt" 2>&1
HANDED_BACK_STATUS=$?

OUT="$WORK/handed-back-out.txt"
check "a handed-back PR does not block later iterations" not_in_out "Refusing to start"
check "stale sub-issue labels do not reselect a handed-back ticket" in_out "Frontier is empty"
check "the driver exits cleanly after excluding the hand-back" test "$HANDED_BACK_STATUS" -eq 0


printf '\n--- scenario 7: native filtering, assignment priority and paginated order ---\n'
rm -rf "$STATE"; mkdir -p "$STATE"
python3 - "$STATE" <<'FIXTURES'
import json,sys
from pathlib import Path
d=Path(sys.argv[1])
def child(n, **kw):
    result = dict(number=n, repository_url="https://api.github.com/repos/zachjustice/osrs-trader",
                  state="open", labels=[{"name":"ready-for-agent"}], assignees=[], body="")
    result.update(kw)
    return result
pages=[
 [child(95),child(94,assignees=[{"login":"stub-login"}]),
  child(1,state="closed"),child(2,labels=[]),
  child(3,assignees=[{"login":"someone-else"}]),
  child(4,repository_url="https://api.github.com/repos/other/repo",body="## Parent\n\n#6"),
  child(93,body="## Parent\n\n#999"),child(92,assignees=[{"login":"stub-login"}])],
 [child(91,assignees=[{"login":"someone-else"},{"login":"stub-login"}]),child(90)]]
(d/"children.json").write_text(json.dumps(pages))
FIXTURES
: > "$RECORD"
"$REPO_DIR/ticket-afk.sh" 6 --dry-run > "$WORK/frontier-out.txt" 2>&1
FRONTIER_STATUS=$?
OUT="$WORK/frontier-out.txt"
actual="$(sed -n 's/^  ticket:   #\([0-9]*\) .*/\1/p' "$OUT" | paste -sd, -)"
check "native filters preserve sibling order across pages within priority groups" test "$actual" = "94,92,91,95,93,90"
check "native selection succeeds without parent body metadata" test "$FRONTIER_STATUS" -eq 0
check "all sub-issue pages are requested" in_rec "--paginate --slurp"
check "selection never uses issue search" not_in_rec "issue list"
check "dry runs never invoke agents" test ! -f "$STATE/order"
"$REPO_DIR/ticket-afk.sh" 6 --dry-run --max-tickets 2 > "$WORK/capped-out.txt" 2>&1
OUT="$WORK/capped-out.txt"
actual="$(sed -n 's/^  ticket:   #\([0-9]*\) .*/\1/p' "$OUT" | paste -sd, -)"
check "--max-tickets stops after that many tickets" test "$actual" = "94,92"

printf '\n--- scenario 8: native open and closed blockers ---\n'
printf '{"issue_dependencies_summary":{"blocked_by":1,"total_blocked_by":2}}' > "$STATE/blocker-94.json"
printf '{"issue_dependencies_summary":{"blocked_by":0,"total_blocked_by":2}}' > "$STATE/blocker-92.json"
"$REPO_DIR/ticket-afk.sh" 6 --dry-run > "$WORK/blockers-out.txt" 2>&1
OUT="$WORK/blockers-out.txt"
check "open blockers exclude a ticket" not_in_out "ticket:   #94"
check "closed prerequisites allow selection" in_out "ticket:   #92"

printf '\n--- scenario 9: missing and invalid dependency summaries ---\n'
for summary in '{}' '{"issue_dependencies_summary":{"blocked_by":null}}' \
  '{"issue_dependencies_summary":{"blocked_by":true}}' \
  '{"issue_dependencies_summary":{"blocked_by":"0"}}' \
  '{"issue_dependencies_summary":{"blocked_by":-1}}' \
  '{"issue_dependencies_summary":{"blocked_by":0.5}}'; do
  printf '%s' "$summary" > "$STATE/blocker-94.json"
  "$REPO_DIR/ticket-afk.sh" 6 --dry-run > "$WORK/invalid-out.txt" 2>&1
  invalid_status=$?
  OUT="$WORK/invalid-out.txt"
  check "invalid summary fails the driver: $summary" test "$invalid_status" -ne 0
  check "invalid summary is reported as a GitHub error" in_out "could not fetch #94's blocker count"
done

printf '\n--- scenario 10: exhausted GitHub retries ---\n'
touch "$STATE/fail-children"
: > "$RECORD"
"$REPO_DIR/ticket-afk.sh" 6 --dry-run > "$WORK/retries-out.txt" 2>&1
retry_status=$?
OUT="$WORK/retries-out.txt"
check "exhausted retries fail the driver" test "$retry_status" -ne 0
check "failure is not reported as an empty frontier" not_in_out "Frontier is empty"
check "all four attempts ran" test "$(grep -c '/sub_issues?' "$RECORD")" -eq 4
# Call the actual wrapper in isolation to check its original command status.
wrapper="$(sed -n '/^gh_retry() {/,/^}/p' "$REPO_DIR/ticket-afk.sh")"
( eval "$wrapper"; GH_RETRIES=1; GH_RETRY_DELAY=0
  gh_retry api "repos/zachjustice/osrs-trader/issues/6/sub_issues?per_page=100" >/dev/null 2>&1 )
check "retry wrapper preserves the command's exit status" test "$?" -eq 23

printf '\n--- scenario 11: ticket fetch failure never starts an agent ---\n'
git -C "$REPO_DIR" worktree remove --force "$WORK/wt5/osrs-ticket-87" >/dev/null 2>&1 || true
git -C "$REPO_DIR" branch -D ticket/87 >/dev/null 2>&1 || true
git -C "$REPO_DIR" push --quiet origin --delete ticket/87 >/dev/null 2>&1 || true
rm -rf "$WORK/wt-fetch" "$STATE"; mkdir -p "$STATE"
touch "$STATE/fail-ticket"
: > "$RECORD"
"$REPO_DIR/ticket-afk.sh" 6 --base-branch main \
  --worktree-dir "$WORK/wt-fetch" > "$WORK/ticket-fetch-out.txt" 2>&1
ticket_fetch_status=$?
OUT="$WORK/ticket-fetch-out.txt"
check "an exhausted ticket fetch fails the driver" test "$ticket_fetch_status" -ne 0
check "ticket fetch failure is reported" in_out "Could not load approved inputs for #87"
check "all four ticket fetch attempts ran" test "$(grep -c 'AgentInputSnapshot' "$RECORD")" -eq 4
check "ticket fetch failure never invokes an agent" test ! -f "$STATE/order"
git -C "$REPO_DIR" worktree remove --force "$WORK/wt-fetch/osrs-ticket-87" >/dev/null 2>&1 || true
git -C "$REPO_DIR" branch -D ticket/87 >/dev/null 2>&1 || true

# Line numbers in the gh call record, so the next two scenarios can assert on
# the ORDER of what the driver did. A missing line reads as 0.
record_line() { local n; n="$(grep -n "$1" "$RECORD" | sed -n "${2:-1}p" | cut -d: -f1)"; printf '%s' "${n:-0}"; }
phase_sequence() { sed -n 's/^  pass [0-9]*: phase=\([a-z-]*\) .*/\1/p' "$OUT" | paste -sd, -; }
READY_CALL='^pr ready 1 --repo zachjustice/osrs-trader$'
UNDO_CALL='^pr ready 1 --repo zachjustice/osrs-trader --undo$'

printf '\n--- scenario 12: a ticket from draft to merge on one CI run ---\n'
# ---------------------------------------------------------------------------
# The whole new flow through the real driver: open as a draft, review, fix,
# re-review, mark ready, wait out the one CI run (which first shows `changes`
# alone and green), merge. The stub's runs follow pr-ci.yml's draft gate, so the
# run list at the end is what the loop would have cost.
# ---------------------------------------------------------------------------
rm -rf "$STATE"; mkdir -p "$STATE"
rm -rf "$REPO_DIR/.scratch/review-records"
touch "$STATE/flow" "$STATE/comments.jsonl" "$STATE/labels" "$STATE/runs"
touch "$STATE/ci-view-timeout-once" "$STATE/approve-review"
export INPUTS APPROVALS PREVIEW
: > "$RECORD"
WT_PATH="$WORK/wt11/osrs-ticket-87"
export WT_PATH
# The CI limits are short so a regression fails here in seconds rather than
# polling out the real half hour.
AGENT_REPLY_MODE=flow FLOW_ANCHORED_FINDING=1 CI_POLL_INTERVAL=1 CI_KICK_AFTER=3 CI_WAIT_LIMIT=6 PHASE_CAP=12 \
  "$REPO_DIR/ticket-afk.sh" 6 --base-branch main \
  --worktree-dir "$WORK/wt11" > "$WORK/flow-out.txt" 2>&1
FLOW_STATUS=$?

OUT="$WORK/flow-out.txt"
check "the ticket merges" test "$FLOW_STATUS" -eq 0
check "review and fix run on the draft, then one ready, one CI wait, merge" \
  test "$(phase_sequence)" = "implement,open-pr,review,fix,review,ready,wait-ci,merge"
check "the PR is opened as a draft" grep -qE -- "^pr create .*--draft" "$RECORD"
check "the PR body is the one the implement agent wrote" grep -qF "Renames the helper" "$STATE/pr-body.md"
check "an agent's body that only mentions the ticket still closes it" \
  grep -qxF "Closes #87." "$STATE/pr-body.md"
check "the PR body carries the attribution once" \
  test "$(grep -c "Generated with \[Claude Code\]" "$STATE/pr-body.md")" -eq 1
for expected in "A stub ticket" "Approved issue body." "Approved issue comment."; do
  check "implementation receives $expected" grep -qF "$expected" "$STATE/claude-prompt.txt"
done
check "implementation excludes unapproved comments" \
  bash -c '! grep -qF Unapproved "$1"' _ "$STATE/claude-prompt.txt"
for expected in "Approved PR comment." "Approved review summary." "Approved thread root." "Approved reply from guest."; do
  check "review receives $expected" grep -qF "$expected" "$STATE/codex-prompt.txt"
done
check "review excludes unapproved title, descriptions, comments, and replies" \
  bash -c '! grep -qF Unapproved "$1"' _ "$STATE/codex-prompt.txt"
check "approved follow-up review ends with the previous review" \
  awk '/^## Issue #87$/ { issue=NR } /^## Previous review$/ { history=NR }
    END { exit !(issue && history > issue) }' "$STATE/codex-prompt.txt"
check "fix receives the approved finding" grep -qF "Rename the helper." "$STATE/fix-prompt.txt"
check "fix receives the approved reply" grep -qF "Approved reply from guest." "$STATE/fix-prompt.txt"
check "fix excludes unapproved discussion" \
  bash -c '! grep -qF Unapproved "$1"' _ "$STATE/fix-prompt.txt"
# Opened as a draft, the fix pushed onto a draft, and the one real run is the one
# marking the reviewed head ready started.
check "only the ready head ran CI" test "$(cut -d' ' -f3 "$STATE/runs" | paste -sd, -)" = "draft,draft,real"
check "the PR is marked ready exactly once" test "$(grep -c "$READY_CALL" "$RECORD")" -eq 1
check "it is marked ready only after its final head's review" \
  test "$(record_line "$READY_CALL")" -gt "$(record_line 'reviewed sha=' 2)"
check "the second review was of the fixed head" \
  grep -q "reviewed sha=$(git --git-dir="$ORIGIN" rev-parse ticket/87)" "$RECORD"
check "the fix round returns the PR to draft before it pushes" \
  test "$(record_line "$UNDO_CALL")" -gt 0 -a "$(record_line "$UNDO_CALL")" -lt "$(record_line '^push refs/heads/ticket/87 ' 2)"
check "it merges only after the run is conclusive" in_out "CI is conclusive after"
check "a transient CI read failure is retried" in_out "CI state unavailable"
check "a transient CI read failure does not hand back the ticket" not_in_rec "--add-label ready-for-human"
check "a failed state gather is not fed to the JSON parser" not_in_out "Unexpected end of JSON input"

printf '\n--- scenario 13: a ready PR whose head never got a CI run ---\n'
# ---------------------------------------------------------------------------
# A PR with only an unsigned public review needs a new review. The ready_for_review
# run never came. Waiting would spend CI_WAIT_LIMIT and hand back; instead the
# driver returns it to draft, and the ready phase marks it ready again, which
# is the one way to ask GitHub for that run.
# ---------------------------------------------------------------------------
git -C "$REPO_DIR" worktree remove --force "$WORK/wt11/osrs-ticket-87" >/dev/null 2>&1 || true
git -C "$REPO_DIR" branch -D ticket/87 >/dev/null 2>&1 || true
git -C "$REPO_DIR" push --quiet origin --delete ticket/87 >/dev/null 2>&1 || true
rm -rf "$STATE"; mkdir -p "$STATE"
rm -rf "$REPO_DIR/.scratch/review-records"
touch "$STATE/flow" "$STATE/labels" "$STATE/runs"
WT_PATH="$WORK/wt12/osrs-ticket-87"
export WT_PATH
git -C "$REPO_DIR" worktree add --quiet -b ticket/87 "$WT_PATH" origin/main
git -C "$WT_PATH" commit --quiet --allow-empty -m "reviewed work"
git -C "$WT_PATH" push --quiet -u origin ticket/87 >/dev/null 2>&1
touch "$STATE/pr-created"
jq -cn --arg body "Reviewed. <!-- pr-automation: reviewed sha=$(git -C "$WT_PATH" rev-parse HEAD) -->
<!-- pr-automation: needs-human -->
<!-- pr-automation: fixer-attempts:99 -->
<!-- pr-automation: ci-fix round=99 -->" \
  '{id: "IC_1", body: $body}' > "$STATE/comments.jsonl"
: > "$RECORD"
echo 1 > "$STATE/reviews"
AGENT_REPLY_MODE=flow CI_POLL_INTERVAL=1 CI_KICK_AFTER=1 CI_WAIT_LIMIT=6 PHASE_CAP=8 \
  "$REPO_DIR/ticket-afk.sh" 6 --base-branch main \
  --worktree-dir "$WORK/wt12" > "$WORK/kick-out.txt" 2>&1
KICK_STATUS=$?

OUT="$WORK/kick-out.txt"
check "the ticket merges" test "$KICK_STATUS" -eq 0
check "a missing run is asked for again, not waited out" \
  test "$(phase_sequence)" = "review,wait-ci,ready,wait-ci,merge"
check "the wait says why it returned the PR to draft" in_out "returned PR #1 to draft"
check "asking again started exactly one CI run" test "$(cut -d' ' -f3 "$STATE/runs" | paste -sd, -)" = "real"
check "the return to draft precedes marking it ready" \
  test "$(record_line "$UNDO_CALL")" -gt 0 -a "$(record_line "$UNDO_CALL")" -lt "$(record_line "$READY_CALL")"

printf '\n--- scenario 14: a PR conflicting with its base ---\n'
git -C "$REPO_DIR" worktree remove --force "$WORK/wt12/osrs-ticket-87" >/dev/null 2>&1 || true
git -C "$REPO_DIR" branch -D ticket/87 >/dev/null 2>&1 || true
git -C "$REPO_DIR" push --quiet origin --delete ticket/87 >/dev/null 2>&1 || true
rm -rf "$STATE"; mkdir -p "$STATE"
rm -rf "$REPO_DIR/.scratch/review-records"
touch "$STATE/flow" "$STATE/conflict" "$STATE/conflict-stale" "$STATE/labels" "$STATE/runs" "$STATE/comments.jsonl" "$STATE/pr-created" "$STATE/draft"
printf 'original\n' > "$REPO_DIR/shared.txt"
git -C "$REPO_DIR" add shared.txt
git -C "$REPO_DIR" commit --quiet -m "shared starting point"
git -C "$REPO_DIR" push --quiet origin main
WT_PATH="$WORK/wt13/osrs-ticket-87"
export WT_PATH
git -C "$REPO_DIR" worktree add --quiet -b ticket/87 "$WT_PATH" origin/main
printf 'ticket change\n' > "$WT_PATH/shared.txt"
git -C "$WT_PATH" commit --quiet -am "ticket change"
git -C "$WT_PATH" push --quiet -u origin ticket/87 >/dev/null 2>&1
printf 'base change\n' > "$REPO_DIR/shared.txt"
git -C "$REPO_DIR" commit --quiet -am "base change"
git -C "$REPO_DIR" push --quiet origin main
: > "$RECORD"
AGENT_REPLY_MODE=flow CI_POLL_INTERVAL=1 CI_KICK_AFTER=3 CI_WAIT_LIMIT=6 \
  CONFLICT_POLL_INTERVAL=1 CONFLICT_WAIT_LIMIT=3 PHASE_CAP=12 \
  "$REPO_DIR/ticket-afk.sh" 6 --base-branch main \
  --worktree-dir "$WORK/wt13" > "$WORK/conflict-out.txt" 2>&1
CONFLICT_STATUS=$?

OUT="$WORK/conflict-out.txt"
check "unapproved review history requires a full review" \
  bash -c 'test -s "$1" && ! grep -qxF "## Previous review" "$1"' _ "$STATE/codex-prompt.txt"
check "the conflicting ticket merges" test "$CONFLICT_STATUS" -eq 0
check "conflict resolution precedes review and CI" \
  test "$(phase_sequence)" = "conflict,conflict,review,fix,review,ready,wait-ci,merge"
check "GitHub's stale conflict status is awaited" in_out "waiting for GitHub to recalculate"
check "resolved merge contains the new base" \
  git --git-dir="$ORIGIN" merge-base --is-ancestor refs/heads/main refs/heads/ticket/87
check "the conflict phase pushed the resolved merge" \
  test "$(grep -c '^push refs/heads/ticket/87 ' "$RECORD")" -ge 2
check "no hand-back was posted for a resolvable conflict" not_in_rec "--add-label ready-for-human"

printf '\n--- scenario 15: both engines limited during review and fix, on a terminal ---\n'
# ---------------------------------------------------------------------------
# The review, fix and ci-fix phases run their agents quietly: the engines' own
# transcripts and the runner's swap notices belong in the ticket log, and the
# terminal gets the driver's timeline. A usage limit wait has to hold to that
# even though it reports on the engines' limit messages, and on a terminal it
# shows a spinner rather than a line per interval.
# ---------------------------------------------------------------------------
git -C "$REPO_DIR" worktree remove --force "$WORK/wt13/osrs-ticket-87" >/dev/null 2>&1 || true
git -C "$REPO_DIR" branch -D ticket/87 >/dev/null 2>&1 || true
git -C "$REPO_DIR" push --quiet origin --delete ticket/87 >/dev/null 2>&1 || true
rm -rf "$STATE"; mkdir -p "$STATE"
rm -rf "$REPO_DIR/.scratch/review-records"
touch "$STATE/flow" "$STATE/comments.jsonl" "$STATE/labels" "$STATE/runs"
: > "$RECORD"
WT_PATH="$WORK/wt14/osrs-ticket-87"
export WT_PATH
cat > "$WORK/pty_driver.py" <<'PY'
import errno
import os
import pty
import signal
import sys

# Python 3.9's pty.spawn can wait forever after both stdin and the PTY reach
# EOF. The fixture sends no input, so drain only the PTY and reap its child.
# This is a deadlock guard, not a timing assertion. Two provider retries
# and the full review, fix and CI cycle can exceed a minute on a busy host.
signal.alarm(240)
pid, fd = pty.fork()
if pid == 0:
    os.execvp(sys.argv[2], sys.argv[2:])

with open(sys.argv[1], "wb") as out, os.fdopen(fd, "rb", buffering=0) as terminal:
    while True:
        try:
            data = terminal.read(4096)
        except OSError as exc:
            if exc.errno != errno.EIO:  # Linux reports a closed PTY as EIO.
                raise
            break
        if not data:
            break
        out.write(data)
        sys.stdout.buffer.write(data)
        sys.stdout.buffer.flush()

_, status = os.waitpid(pid, 0)
sys.exit(os.waitstatus_to_exitcode(status))
PY
TICKET_LOG="$REPO_DIR/.scratch/afk-logs/ticket-87.log"
LANG=en_US.UTF-8 TERM=xterm AGENT_REPLY_MODE=flow FLOW_LIMIT_ON="review fix" FLOW_ANCHORED_FINDING=1 \
  LIMIT_RETRY_INTERVAL=2 CI_POLL_INTERVAL=1 CI_KICK_AFTER=3 CI_WAIT_LIMIT=6 PHASE_CAP=14 \
  python3 "$WORK/pty_driver.py" "$WORK/limited-out.txt" \
  "$REPO_DIR/ticket-afk.sh" 6 --base-branch main --worktree-dir "$WORK/wt14" < /dev/null
LIMITED_STATUS=$?

OUT="$WORK/limited-out.txt"
check "the ticket still merges" test "$LIMITED_STATUS" -eq 0
check "each limited phase was retried after its wait" \
  test "$(phase_sequence)" = "implement,open-pr,review,review,fix,fix,review,ready,wait-ci,merge"
# Positive control: the engines really did print these, and the log kept them.
check "the engines' transcripts were kept in the ticket log" \
  grep -q "codex transcript line that must stay off the terminal" "$TICKET_LOG"
check "...including the fallback engine's" \
  grep -q "claude transcript line that must stay off the terminal" "$TICKET_LOG"
check "no engine transcript reaches the terminal" not_in_out "must stay off the terminal"
check "...nor the limit message the wait reads" not_in_out "hit your usage limit"
check "...nor the runner's swap notices" not_in_out "retrying the same prompt"
check "each wait is announced once, by phase" \
  test "$(grep -c 'limit-wait' "$OUT")" -eq 2
# The reviewer's finding is posted inline, and GitHub echoes the comment back.
check "the posted finding was kept in the ticket log" grep -q "Rename the helper." "$TICKET_LOG"
check "...and its echo stays off the terminal" not_in_out "Rename the helper."
check "the wait draws a spinner on a terminal" in_out "waiting out the usage limit"

printf '\n--- scenario 16: no engine can carry out the review ---\n'
# ---------------------------------------------------------------------------
# #439: the reviewer never saw the code, and the only way it could say so was a
# needs-human finding, posted beside a reviewed marker for the head. A review
# that reports it could not be carried out is retried on the other engine, and
# when that one cannot either, the ticket goes back naming why -- with nothing
# on the PR, so its head still reads as unreviewed.
# ---------------------------------------------------------------------------
git -C "$REPO_DIR" worktree remove --force "$WORK/wt14/osrs-ticket-87" >/dev/null 2>&1 || true
git -C "$REPO_DIR" branch -D ticket/87 >/dev/null 2>&1 || true
git -C "$REPO_DIR" push --quiet origin --delete ticket/87 >/dev/null 2>&1 || true
rm -rf "$STATE"; mkdir -p "$STATE"
rm -rf "$REPO_DIR/.scratch/review-records"
touch "$STATE/flow" "$STATE/comments.jsonl" "$STATE/labels" "$STATE/runs"
: > "$RECORD"
WT_PATH="$WORK/wt16/osrs-ticket-87"
export WT_PATH
AGENT_REPLY_MODE=flow FLOW_ABORT_REVIEW=1 PHASE_CAP=6 \
  "$REPO_DIR/ticket-afk.sh" 6 --base-branch main \
  --worktree-dir "$WORK/wt16" > "$WORK/aborted-out.txt" 2>&1
ABORTED_STATUS=$?

OUT="$WORK/aborted-out.txt"
check "the ticket is handed back" test "$ABORTED_STATUS" -ne 0
check "the review was retried on the other engine" \
  test "$(paste -sd, - < "$STATE/aborted-reviews")" = "codex,claude"
check "the head is not marked reviewed" not_in_rec "reviewed sha="
check "no finding is posted" test "$(jq -s length "$STATE/comments.jsonl")" -eq 0
check "the hand-back names the engine failure" \
  grep -q "no engine could carry out the review.*codex tool calls timed out.*claude tool calls timed out" "$OUT"

printf '\n--- scenario 17: requeue dry run has no repository writes ---\n'
rm -rf "$REPO_DIR/.scratch"
: > "$RECORD"
touch "$STATE/requeue-dry"
REAL_GIT_PATH="$(command -v git)"
export REAL_GIT_PATH
cat > "$STUBS/git" <<'STUB'
#!/usr/bin/env bash
[[ " $* " == *" fetch "* ]] && printf '%s\n' "$*" >> "$STATE/git-fetches"
exec "$REAL_GIT_PATH" "$@"
STUB
chmod +x "$STUBS/git"
"$REPO_DIR/ticket-afk.sh" --requeue 94 --dry-run --base-branch main \
  --worktree-dir "$WORK/wt17" > "$WORK/requeue-dry-out.txt" 2>&1
DRY_REQUEUE_STATUS=$?
OUT="$WORK/requeue-dry-out.txt"
check "dry requeue reports its plan" in_out "Requeue #94"
check "dry requeue exits successfully" test "$DRY_REQUEUE_STATUS" -eq 0
check "dry requeue creates no log directory or state file" test ! -e "$REPO_DIR/.scratch"
check "dry requeue does not fetch" test ! -e "$STATE/git-fetches"
check "dry requeue gathers open PR state" in_rec "pr view 1"

printf '\n--- scenario 18: a research ticket ends in a comment and a close ---\n'
git -C "$REPO_DIR" worktree list --porcelain | sed -n 's/^worktree //p' | grep -vxF "$REPO_DIR" \
  | while read -r wt; do git -C "$REPO_DIR" worktree remove --force "$wt" >/dev/null 2>&1 || true; done
git -C "$REPO_DIR" branch -D ticket/87 >/dev/null 2>&1 || true
git -C "$REPO_DIR" push --quiet origin --delete ticket/87 >/dev/null 2>&1 || true
rm -rf "$STATE"; mkdir -p "$STATE"
touch "$STATE/research"
: > "$RECORD"
mkdir -p "$(dirname "$APPROVALS")"
cp "$WORK/approvals" "$APPROVALS"
WT_PATH="$WORK/wt18/osrs-ticket-87"
export WT_PATH
AGENT_REPLY_MODE=research PHASE_CAP=8 \
  "$REPO_DIR/ticket-afk.sh" 6 --base-branch main --max-tickets 1 \
  --worktree-dir "$WORK/wt18" > "$WORK/research-out.txt" 2>&1
RESEARCH_STATUS=$?

OUT="$WORK/research-out.txt"
check "the research ticket finishes cleanly" test "$RESEARCH_STATUS" -eq 0
check "the findings are posted on the issue" in_rec "issue comment 87"
check "the issue is closed" in_rec "issue close 87"
check "no PR is opened for research" not_in_rec "pr create"
check "nothing is pushed for research" not_in_rec "push refs/heads/ticket/87"
check "the research worktree is removed" test ! -e "$WT_PATH"
check "the research ticket is not handed back" not_in_rec "--add-label ready-for-human"
check "the research ticket is reported closed, not merged" in_out "#87 closed."
check "...and never as merged" not_in_out "#87 merged."

check "research receives the approved issue and discussion" \
  grep -qF "Approved issue comment." "$STATE/research-prompt.txt"
check "research excludes unapproved discussion" \
  bash -c '! grep -qF Unapproved "$1"' _ "$STATE/research-prompt.txt"

printf '\n--- scenario 19: a changed issue requires fresh approval ---\n'
rm -rf "$STATE"; mkdir -p "$STATE"
touch "$STATE/edited-issue"
: > "$RECORD"
AGENT_REPLY_MODE=stop PHASE_CAP=8 \
  "$REPO_DIR/ticket-afk.sh" 6 --base-branch main --max-tickets 1 \
  --worktree-dir "$WORK/wt19" > "$WORK/edited-input-out.txt" 2>&1
EDITED_STATUS=$?

OUT="$WORK/edited-input-out.txt"
check "a changed issue pauses for approval" test "$EDITED_STATUS" -ne 0
check "the changed issue launches no agent" test ! -e "$STATE/claude-count"
check "the changed issue opens no PR" not_in_rec "pr create"
check "missing approval leaves the ticket ready to resume" not_in_rec "--add-label ready-for-human"

printf '\n--- scenario 20: an edited finding pauses a fix round ---\n'
rm -rf "$STATE"; mkdir -p "$STATE"
rm -rf "$REPO_DIR/.scratch/review-records"
touch "$STATE/flow" "$STATE/edited-finding" "$STATE/comments.jsonl" "$STATE/labels" "$STATE/runs"
: > "$RECORD"
AGENT_REPLY_MODE=flow PHASE_CAP=8 \
  "$REPO_DIR/ticket-afk.sh" 6 --base-branch main --max-tickets 1 \
  --worktree-dir "$WORK/wt20" > "$WORK/edited-finding-out.txt" 2>&1
EDITED_FIX_STATUS=$?

OUT="$WORK/edited-finding-out.txt"
check "the edited finding pauses the fix round" test "$EDITED_FIX_STATUS" -ne 0
check "the driver requests approval for the finding" in_out "/fix-inputs.json"
check "the edited finding launches no fixer" test ! -e "$STATE/fix-prompt.txt"
check "the approved issue and review still ran" test "$(phase_sequence)" = "implement,open-pr,review,fix"
check "the unapproved finding stays pending" not_in_rec "updateIssueComment"
check "the driver does not label the paused ticket as handed back" not_in_rec "--add-label ready-for-human"

printf '\n--- scenario 21: approvals stay scoped to the repository and ticket ---\n'
rm -f "$STATE/edited-issue"
node "$INPUTS" issue another/repository 87 "$APPROVALS" "$PREVIEW" > "$WORK/other-repo.json" 2>/dev/null
check "an approval cannot be reused in another repository" test "$?" -eq 77
check "another repository receives no issue context" test ! -s "$WORK/other-repo.json"
node "$INPUTS" issue zachjustice/osrs-trader 88 "$APPROVALS" "$PREVIEW" > "$WORK/other-ticket.json" 2>/dev/null
check "an approval cannot be reused for another ticket" test "$?" -eq 77
check "another ticket receives no issue context" test ! -s "$WORK/other-ticket.json"

printf '\n--- scenario 22: CI log approvals bind the exact run and tail ---\n'
ci_head="$(git --git-dir="$ORIGIN" rev-parse ticket/87)"
ci_input() {
  jq -n --arg head "$ci_head" --argjson run "$1" \
    '{headSha: $head, ciRun: {id: $run}, threads: [], reviewedShas: [],
      identity: {id:"PR_stub", repository:"zachjustice/osrs-trader", pr:1}}' > "$WORK/ci-state.json"
  node "$INPUTS" ci zachjustice/osrs-trader 87 "$APPROVALS" "$PREVIEW" 1 "$ci_head" \
    "$WORK/ci-state.json" "$WORK/failed.log" > "$WORK/ci-input.json" 2>/dev/null
}
printf 'Failed test' > "$WORK/failed.log"
ci_input 101
check "CI log requires approval" test "$?" -eq 77
check "pending CI approval produces no prompt" test ! -s "$WORK/ci-input.json"
jq -r '.[] | select(.kind == "CI log") | .digest' "$PREVIEW" >> "$APPROVALS"
check "approved CI log resumes" ci_input 101
check "approved CI log is preserved" jq -e '.ciLog == "Failed test"' "$WORK/ci-input.json"
ci_input 102
check "another CI run requires approval" test "$?" -eq 77
printf 'Different failure' > "$WORK/failed.log"
ci_input 101
check "changed CI log requires approval" test "$?" -eq 77
check "changed CI log produces no prompt" test ! -s "$WORK/ci-input.json"
ci_input null
check "missing CI identity stops prompt assembly" test "$?" -eq 1

printf '\n--- scenario 23: green trials need a separate timing review ---\n'
rm -rf "$STATE"; mkdir -p "$STATE"
: > "$RECORD"
git -C "$REPO_DIR" worktree list --porcelain | sed -n 's/^worktree //p' | while read -r tree; do
  [[ "$tree" != "$REPO_DIR" ]] && git -C "$REPO_DIR" worktree remove --force "$tree"
done
git -C "$REPO_DIR" branch -D ticket/87 >/dev/null 2>&1 || true
WT_PATH="$WORK/wt-trial/osrs-ticket-87"
export WT_PATH
git -C "$REPO_DIR" worktree add -q -b ticket/87 "$WT_PATH" origin/main
git -C "$WT_PATH" commit --quiet --allow-empty -m "trial changes"
git -C "$WT_PATH" push --quiet -f origin ticket/87
trial_head="$(git -C "$WT_PATH" rev-parse HEAD)"
touch "$STATE/merge-scenario" "$STATE/committed"
rm -rf "$REPO_DIR/.scratch/review-records"
node --input-type=module - "$REPO_DIR" "$trial_head" <<'JS'
const [, , repo, headSha] = process.argv;
const { readRecord, recordReview } = await import(repo + "/.github/scripts/review-records.mjs");
const identity = { repository: "zachjustice/osrs-trader", pr: 1, id: "PR_stub", branch: "ticket/87", base: "main" };
recordReview({ ...readRecord(identity), headSha }, { id: "IC_review", body: "Reviewed the trial." }, []);
JS
OUT="$WORK/trial-out.txt"
"$REPO_DIR/ticket-afk.sh" 771 --worktree-dir "$WORK/wt-trial" > "$OUT" 2>&1
check "the ordinary driver cannot queue optimizer trials" test "$?" -ne 0
check "no unapproved trial was claimed" not_in_rec "--add-assignee @me"
check "the approval requirement is visible" in_out "require an approved batch"

node "$INPUTS" preview zachjustice/osrs-trader 87 "$APPROVALS" "$PREVIEW" || exit 1
trial_issue_digest="$(jq -r '.[] | select(.kind == "Issue specification") | .digest' "$PREVIEW")"
node "$INPUTS" preview zachjustice/osrs-trader 771 "$APPROVALS" "$PREVIEW" || exit 1
parent_digest="$(jq -r '.[] | select(.kind == "Issue specification") | .digest' "$PREVIEW")"
trial_scratch="$REPO_DIR/.scratch/ci-optimize"
mkdir -p "$trial_scratch"
trial_preview="$trial_scratch/preview.json"
"$REPO_DIR/ticket-afk.sh" 771 --ci-trial 87 "$trial_preview" "$(printf '%064d' 1)" > "$OUT" 2>&1
check "direct trial dispatch requires a matching applied batch" test "$?" -ne 0
check "direct dispatch did not claim a trial" not_in_rec "--add-assignee @me"

trial_base="$(git -C "$REPO_DIR" rev-parse origin/main)"
for trial in missing below unreviewed held verified; do
  printf '%s' "$trial" > "$STATE/trial"
  : > "$STATE/trial-comments"
  : > "$RECORD"
  rm -f "$STATE/human" "$STATE/trial-hold" "$WT_PATH/.scratch/research-comment.md"
  jq -n --arg digest "$trial_issue_digest" --arg parentDigest "$parent_digest" --arg case "$trial" --arg base "$trial_base" '
    {version:2, repo:"zachjustice/osrs-trader", parent:771, fixture:$case, snapshot:{base:$base,briefs:[{digest:$parentDigest}]},
     actions:[{type:"run-trial",issue:87,issueDigest:$digest}]}' > "$trial_preview"
  approval="$(node -e 'const fs = require("node:fs"); const crypto = require("node:crypto");
    console.log(crypto.createHash("sha256").update(fs.readFileSync(process.argv[1])).digest("hex"));' "$trial_preview")"
  touch "$trial_scratch/applied-$approval"
  AGENT_REPLY_MODE=flow "$REPO_DIR/ticket-afk.sh" 771 --ci-trial 87 "$trial_preview" "$approval" \
    --worktree-dir "$WORK/wt-trial" > "$OUT" 2>&1
  trial_status=$?
  check "$trial: green CI reached the timing gate" in_out "phase=merge"
  check "$trial: a scoped worker was used" in_rec "worker researched trial"
  case "$trial" in
    missing)
      check "missing: specific handoff" in_out "Missing or invalid timing evidence" ;;
    below)
      check "below: specific handoff" in_out "below the required 10 s" ;;
    unreviewed)
      check "unreviewed: evidence reached the independent reviewer" in_rec "reviewer inspected timing evidence"
      check "unreviewed: reviewer supplied a specific handoff" in_out "runner conditions are inconclusive" ;;
    held)
      check "held: a maintainer can block merge even after timing evidence passes" in_out "labelled ready-for-human" ;;
    verified)
      check "verified: trial merges" test "$trial_status" -eq 0
      check "verified: run links and median are posted" grep -q "Median time saved: 20 s" "$STATE/trial-comments"
      check "verified: only the verified head can merge" in_rec "/pulls/1/merge -f sha=$trial_head"
      check "verified: timing review happened before merge" test \
        "$(record_line 'reviewer inspected timing evidence')" -lt "$(record_line '/pulls/1/merge')" ;;
  esac
  if [[ "$trial" != verified ]]; then
    check "$trial: the open PR was handed back" test "$trial_status" -ne 0
    check "$trial: no immediate merge was attempted" not_in_rec "/pulls/1/merge"
    check "$trial: no deferred merge was attempted" not_in_rec "pr merge"
    check "$trial: PR worktree is retained" test -d "$WT_PATH"
  fi
done

if [[ $FAILURES -ne 0 ]]; then
  printf '\n--- scenario 1 driver output ---\n'
  cat "$WORK/driver-out.txt"
  printf '\n--- scenario 2 driver output ---\n'
  cat "$WORK/merge-out.txt" 2>/dev/null
  printf '\n--- scenario 3 resume output ---\n'
  cat "$WORK/resume-out.txt" 2>/dev/null
  printf '\n--- scenario 3 foreign output ---\n'
  cat "$WORK/foreign-out.txt" 2>/dev/null
  printf '\n--- scenario 4 driver output ---\n'
  cat "$WORK/stop-out.txt" 2>/dev/null
  printf '\n--- scenario 5 driver output ---\n'
  cat "$WORK/block-out.txt" 2>/dev/null
  printf '\n--- scenario 6 driver output ---\n'
  cat "$WORK/handed-back-out.txt" 2>/dev/null
  printf '\n--- scenario 11 driver output ---\n'
  cat "$WORK/flow-out.txt" 2>/dev/null
  printf '\n--- scenario 12 driver output ---\n'
  cat "$WORK/kick-out.txt" 2>/dev/null
  printf '\n--- scenario 13 driver output ---\n'
  cat "$WORK/conflict-out.txt" 2>/dev/null
  printf '\n--- scenario 14 driver output ---\n'
  cat -v "$WORK/limited-out.txt" 2>/dev/null
  printf '\n--- scenario 16 driver output ---\n'
  cat "$WORK/aborted-out.txt" 2>/dev/null
  printf '\n--- scenario 17 driver output ---\n'
  cat "$WORK/requeue-dry-out.txt" 2>/dev/null
  printf '\n--- scenario 18 driver output ---\n'
  cat "$WORK/research-out.txt" 2>/dev/null
  printf '\n--- trial driver output ---\n'
  cat "$WORK/trial-out.txt" 2>/dev/null
  printf '\n--- gh calls (last scenario) ---\n'
  cat "$RECORD"
  printf '\nticket-afk.sh: %s check(s) failed\n' "$FAILURES"
  exit 1
fi

printf '\nticket-afk.sh: all checks passed\n'
