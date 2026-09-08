import assert from "node:assert/strict";
import test from "node:test";

import { buildPayload } from "./generate-pages-data.mjs";

test("buildPayload calculates both profit figures and sorts by estimated hourly profit", () => {
  const payload = buildPayload(
    {
      shortlist: [
        {
          item_id: 2,
          name: "Second",
          members: true,
          buy_limit: 100,
          buy: 50,
          sell: 60,
          net_unit: 8,
          score: 200.4,
        },
        {
          item_id: 1,
          name: "First",
          members: false,
          buy_limit: 1_000,
          buy: 10,
          sell: 12,
          net_unit: 2,
          score: 500.6,
        },
      ],
    },
    new Date("2026-09-08T12:00:00Z"),
  );

  assert.equal(payload.updated_at, "2026-09-08T12:00:00.000Z");
  assert.equal(payload.horizon_minutes, 240);
  assert.equal(payload.buy_window_hours, 2);
  assert.equal(payload.sell_window_hours, 2);
  assert.equal(
    payload.calculation,
    "estimated profit/hour uses model expected profit ÷ expected slot time; " +
      "max profit is after-tax unit margin × GE buy limit",
  );
  assert.deepEqual(
    payload.items.map((item) => item.name),
    ["First", "Second"],
  );
  assert.equal(payload.items[0].estimated_profit_per_hour, 501);
  assert.equal(payload.items[0].max_profit, 2_000);
  assert.equal(payload.items[0].members, false);
  assert.equal(payload.items[1].estimated_profit_per_hour, 200);
  assert.equal(payload.items[1].max_profit, 800);
  assert.equal(payload.items[1].members, true);
  assert.equal(
    payload.items[0].url,
    "https://prices.runescape.wiki/osrs/item/1",
  );
});

test("buildPayload refuses to erase the last good data with an empty run", () => {
  assert.throws(() => buildPayload({ shortlist: [] }), /empty shortlist/);
});

test("buildPayload rejects incomplete or invalid shortlist rows", () => {
  assert.throws(
    () => buildPayload({ shortlist: [{ item_id: 1, name: "Incomplete" }] }),
    /missing members/,
  );
  assert.throws(
    () =>
      buildPayload({
        shortlist: [
          {
            item_id: 1,
            name: "Invalid",
            members: false,
            buy_limit: 0,
            buy: 1,
            sell: 2,
            net_unit: 1,
            score: 1,
          },
        ],
      }),
    /invalid buy limit/,
  );
});
