import { mkdirSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { pathToFileURL } from "node:url";

export function buildPayload(run, updatedAt = new Date()) {
  if (!Array.isArray(run?.shortlist) || run.shortlist.length === 0) {
    throw new Error("refusing to replace the last good data with an empty shortlist");
  }

  const items = run.shortlist.map((row) => {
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
  });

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
  const [, , inputPath, outputPath] = process.argv;
  if (!inputPath || !outputPath) {
    throw new Error(
      "usage: node generate-pages-data.mjs SHORTLIST_JSON OUTPUT_JSON",
    );
  }

  const run = JSON.parse(readFileSync(inputPath, "utf8"));
  const payload = buildPayload(run);
  const output = resolve(outputPath);
  const temporary = `${output}.tmp`;

  mkdirSync(dirname(output), { recursive: true });
  writeFileSync(temporary, `${JSON.stringify(payload, null, 2)}\n`);
  renameSync(temporary, output);
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
