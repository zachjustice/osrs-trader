---
status: accepted
---

# Separate browse allocation from live allocation

The normal shortlist is a leaderboard: every candidate is independently
afforded against the full available gold so the operator can compare
alternatives. Live recommendation placement instead consumes actual remaining
gold, slots, and buy-limit capacity as it walks the list. Combining these
semantics would either hide useful alternatives in browse mode or recommend
orders that cannot coexist in a live session.
