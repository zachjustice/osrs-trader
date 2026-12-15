Collect timing evidence for the approved CI trial. This is a separate worker
task after green PR CI. Inspect the candidate and baseline revisions and use
the Actions data staged in `/tmp/task/data/`. Write only the local JSON report
to `.scratch/research-comment.md`. If the staged data is missing or incomplete,
list the specific gaps in the report.

Time from the run's creation until its last applicable check completes. Use
distinct successful first-attempt runs of PR CI for both sides. Pair comparable
workloads, check sets, runner conditions and workflow triggers. If using manual
dispatches, explain which PR check set they represent and compare dispatch
against dispatch. Include every
other tested PR check set so the reviewer can check for a slowdown. Put the
target check set first. Explain how each side was selected and what could make
the comparison inconclusive. If the available data is insufficient, list the
missing runs or comparability gaps explicitly so the maintainer can act.

Write an object with these fields:
- `head`: the full candidate commit SHA.
- `methods`: how the runs were selected and compared.
- `gaps`: an array of specific outstanding gaps, empty for complete evidence.
- `cohorts`: an array of objects with `name` and `pairs`. Each pair has `before`
  and `after` set to full GitHub Actions run URLs. Include at least three
  comparable pairs for each measured check set to support a merge.
