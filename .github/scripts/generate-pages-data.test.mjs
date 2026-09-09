import assert from "node:assert/strict";
import test from "node:test";

import { buildPayload } from "./generate-pages-data.mjs";

test("buildPayload merges both shortlists and sorts by estimated hourly profit", () => {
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
    {
      shortlist: [
        {
          item_id: 3,
          name: "Third",
          members: false,
          buy_limit: 10,
          buy: 20,
          sell: 30,
          net_unit: 7,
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
    ["First", "Third", "Second"],
  );
  assert.equal(payload.items[0].estimated_profit_per_hour, 501);
  assert.equal(payload.items[0].max_profit, 2_000);
  assert.equal(payload.items[0].members, false);
  assert.equal(payload.items[1].members, false);
  assert.equal(payload.items[2].estimated_profit_per_hour, 200);
  assert.equal(payload.items[2].max_profit, 800);
  assert.equal(payload.items[2].members, true);
  assert.equal(
    payload.items[0].url,
    "https://prices.runescape.wiki/osrs/item/1",
  );
});

test("buildPayload keeps all-account rows for duplicates and permits an empty F2P run", () => {
  const allAccount = {
    shortlist: [
      {
        item_id: 1,
        name: "All-account row",
        members: false,
        buy_limit: 100,
        buy: 10,
        sell: 12,
        net_unit: 1,
        score: 100,
      },
    ],
  };
  const f2p = {
    shortlist: [
      {
        item_id: 1,
        name: "F2P duplicate",
        members: false,
        buy_limit: 100,
        buy: 10,
        sell: 12,
        net_unit: 1,
        score: 999,
      },
    ],
  };

  assert.deepEqual(
    buildPayload(allAccount, f2p).items.map((item) => item.name),
    ["All-account row"],
  );
  assert.equal(buildPayload(allAccount, { shortlist: [] }).items.length, 1);
  assert.throws(
    () => buildPayload({ shortlist: [] }, f2p),
    /empty shortlist/,
  );
});

test("buildPayload rejects incomplete or invalid shortlist rows", () => {
  assert.throws(
    () =>
      buildPayload(
        { shortlist: [{ item_id: 1, name: "Incomplete" }] },
        { shortlist: [] },
      ),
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
      },
      { shortlist: [] },
    ),
    /invalid buy limit/,
  );
  assert.throws(
    () =>
      buildPayload(
        {
          shortlist: [
            {
              item_id: 1,
              name: "Valid",
              members: false,
              buy_limit: 1,
              buy: 1,
              sell: 2,
              net_unit: 1,
              score: 1,
            },
          ],
        },
        { shortlist: [{ item_id: 1, name: "Invalid duplicate" }] },
      ),
    /missing members/,
  );
});
