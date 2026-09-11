---
status: accepted
---

# Replay causally with canonical simulation

Historical replay evaluates only data available at each decision time and
carries capital, inventory, and physical GE slots across decisions. A replayed
trade buys before it sells and retains its resources until the relevant offer
closes. Fill-event implementations stay aligned with the canonical simulation
and parity tests so a favorable backtest cannot arise from lookahead, impossible
resource reuse, or a second interpretation of a fill.
