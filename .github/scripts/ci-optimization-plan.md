Assess the parent issue's objective against the current base before proposing
work. Read the parent brief, prior decisions, closed child issues, PR evidence,
recent successful PR run timings, and CI on origin/main. Do not modify files
or GitHub state.

Use queue offsets, job completion offsets, and step durations to identify the
critical path for the observed PR check sets. Flag missing cohorts and
distinguish timings from old revisions from evidence about current main.

Return one of:
- `met` when the evidence satisfies the parent's completion criteria. Write a
  final report with the measured results, merged PRs, remaining bottlenecks or
  limits, and links to evidence. Return an empty tickets array.
- `try` when the objective still needs work and research identifies a
  worthwhile next experiment. Describe the evidence and expected gain, then
  propose a small batch of independent code tickets within the available
  budget. Propose one if its result could change the priority of the others.
  Defer dependent work until a later assessment. Follow the parent's
  instructions and add checkable criteria specific to each experiment. The
  script appends the common child requirements verbatim. If the budget is
  zero, describe the next useful work in the report and return no tickets.
- `inconclusive` when evidence or a blocker prevents an assessment and no
  actionable experiment can resolve it. State exactly what is missing or
  blocked. Return an empty tickets array.

Cite run and PR URLs. Account for earlier attempts before revisiting an idea.
Use actual PR timings where possible. If dispatch runs different work, explain
which PR cases it can represent. Never claim a proposed change was measured.
