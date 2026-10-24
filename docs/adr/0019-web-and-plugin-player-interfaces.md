---
status: accepted
---

# Use the Web App and RuneLite Plugin as the player interfaces

The Web App and RuneLite Plugin are the only supported player interfaces.
The project is being prepared for production, and its operator no longer uses
terminal-based trading advice. Maintaining that interface would add a product
surface without serving a current need.

Command-line tools may remain for internal operations and agent research.
Market-history collection and suggestion grading are still used; retiring the
player CLI does not imply retiring those jobs. A command's existence does not
require a corresponding Web App feature.

Retain the internal research tools: `explain`, `collect`, `grade`,
`calibrate-fill`, `backtest`, `profile`, and `misses`, alongside service startup
and maintenance commands. These support model investigation and operations
without requiring additional player interfaces.

Retire this repository's public shortlist publishing workflow and its
supporting files. The separate public site repository is outside this cleanup.
Public recommendations belong in the supported player interfaces rather than
a separately published leaderboard.
