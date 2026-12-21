"""Read flip data-summary --json from stdin. Emit only block coverage."""
import json
import sys
from datetime import datetime, timezone

market = json.load(sys.stdin)["market"]
first, last = market["first_ts"], market["last_ts"]
missing = set()
for gap in market["gaps"] or []:
    missing.update(range(gap["from_ts"], gap["to_ts"] + 1, 300))


def date(ts):
    return datetime.fromtimestamp(ts, timezone.utc).date()


print("block start_utc end_exclusive present expected coverage longest_gap_minutes result")
for i in range(8):
    start = 1792972800 + i * 6 * 86400
    end = start + 6 * 86400
    ticks = range(start, end, 300)
    present = longest = run = 0
    for ts in ticks:
        if first is not None and first <= ts <= last and ts not in missing:
            present += 1
            run = 0
        else:
            run += 5
            longest = max(run, longest)
    passed = present * 1000 >= 975 * len(ticks) and longest <= 360
    print(f"t{i+1:02}", date(start), date(end), present, len(ticks),
          f"{present/len(ticks):.3%}", longest, "PASS" if passed else "FAIL")
