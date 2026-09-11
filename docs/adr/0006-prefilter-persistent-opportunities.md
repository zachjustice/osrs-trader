---
status: accepted
---

# Prefilter persistent opportunities with a thin-history fallback

The prefilter admits an item from recent hourly evidence rather than one live
snapshot, because a single quiet or lucky hour is a poor proxy for an
opportunity worth expensive evaluation. When local history is too short it
uses the same one-hour gate on current data instead of rejecting the item for
missing history; this preserves startup and newly collected markets without
making persistence optional for well-observed items.
