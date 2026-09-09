import { mkdirSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { pathToFileURL } from "node:url";

function pageItem(row) {
  const required = [
    "item_id",
    "name",
    "members",
    "buy_limit",
    "buy",
    "sell",
    "net_unit",
    "score",
  ];
  for (const field of required) {
    if (row[field] === undefined || row[field] === null) {
      throw new Error(`shortlist row is missing ${field}`);
    }
  }
  if (row.buy_limit <= 0) {
    throw new Error(`invalid buy limit for ${row.name}: ${row.buy_limit}`);
  }

  return {
    id: row.item_id,
    name: row.name,
    members: row.members,
    url: `https://prices.runescape.wiki/osrs/item/${row.item_id}`,
    recommended_buy: row.buy,
    recommended_sell: row.sell,
    buy_limit: row.buy_limit,
    estimated_profit_per_hour: Math.round(row.score),
    max_profit: Math.round(row.net_unit * row.buy_limit),
  };
}

export function buildPayload(allAccountRun, f2pRun, updatedAt = new Date()) {
  if (
    !Array.isArray(allAccountRun?.shortlist) ||
    allAccountRun.shortlist.length === 0
  ) {
    throw new Error("refusing to replace the last good data with an empty shortlist");
  }
  if (!Array.isArray(f2pRun?.shortlist)) {
    throw new Error("F2P run is missing a shortlist");
  }

  // Insert the all-account rows first so they remain canonical for duplicates.
  const itemsByID = new Map(
    allAccountRun.shortlist.map((row) => [row.item_id, pageItem(row)]),
  );
  for (const row of f2pRun.shortlist) {
    const item = pageItem(row);
    if (!itemsByID.has(row.item_id)) {
      itemsByID.set(row.item_id, item);
    }
  }
  const items = [...itemsByID.values()];

  items.sort(
    (a, b) =>
      b.estimated_profit_per_hour - a.estimated_profit_per_hour ||
      a.name.localeCompare(b.name),
  );

  return {
    updated_at: updatedAt.toISOString(),
    horizon_minutes: 240,
    buy_window_hours: 2,
    sell_window_hours: 2,
    calculation:
      "estimated profit/hour uses model expected profit ÷ expected slot time; " +
      "max profit is after-tax unit margin × GE buy limit",
    items,
  };
}

function main() {
  const [, , allAccountInputPath, f2pInputPath, outputPath] = process.argv;
  if (!allAccountInputPath || !f2pInputPath || !outputPath) {
    throw new Error(
      "usage: node generate-pages-data.mjs ALL_SHORTLIST_JSON F2P_SHORTLIST_JSON OUTPUT_JSON",
    );
  }

  const allAccountRun = JSON.parse(readFileSync(allAccountInputPath, "utf8"));
  const f2pRun = JSON.parse(readFileSync(f2pInputPath, "utf8"));
  const payload = buildPayload(allAccountRun, f2pRun);
  const output = resolve(outputPath);
  const temporary = `${output}.tmp`;

  mkdirSync(dirname(output), { recursive: true });
  writeFileSync(temporary, `${JSON.stringify(payload, null, 2)}\n`);
  renameSync(temporary, output);
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
