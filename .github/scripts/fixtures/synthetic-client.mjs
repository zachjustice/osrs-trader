#!/usr/bin/env node
// Only installed on PATH inside agent-publisher.test.mjs's fixture.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { existsSync, readFileSync } from "node:fs";

const args = process.argv.slice(2);
const flag = name => args[args.indexOf(name) + 1];
assert.equal(process.env.GH_TOKEN, undefined);
assert.equal(process.env.PRODUCTION_KEY, undefined);
assert.equal(existsSync("hello"), false);
let server;
if (args[0] === "exec") {
  for (const name of ["--ignore-user-config", "--ignore-rules", "--strict-config",
    "shell_tool", "unified_exec", "view_image", "apps", "plugins", 'approval_policy="never"']) {
    assert.ok(args.includes(name), name);
  }
  const value = key => JSON.parse(args.find(arg => arg.startsWith(key + "=")).slice(key.length + 1));
  server = { command: value("mcp_servers.ticket.command"), args: value("mcp_servers.ticket.args") };
} else {
  assert.ok(args.includes("--restricted") && args.includes("--strict-mcp-config"));
  assert.equal(flag("--tools"), "");
  assert.equal(flag("--allowedTools"), "mcp__ticket__shell");
  server = JSON.parse(flag("--mcp-config")).mcpServers.ticket;
}
const script = readFileSync(0, "utf8").split("SYNTHETIC_RESPONSE\n")[1];
const messages = [
  { method: "initialize", params: { protocolVersion: "2025-06-18" } },
  { method: "tools/list" },
  { method: "tools/call", params: { name: "shell", arguments: { script } } },
];
const result = spawnSync(server.command, server.args, {
  encoding: "utf8",
  input: messages.map((message, id) => JSON.stringify({ jsonrpc: "2.0", id, ...message })).join("\n") + "\n",
});
assert.equal(result.status, 0, result.stderr);
const [, list, call] = result.stdout.trim().split("\n").map(line => JSON.parse(line).result);
assert.deepEqual(list.tools.map(t => t.name), ["shell"]);
assert.equal(call.isError, false, call.content[0].text);
assert.match(call.content[0].text, /fixture checks passed/);
console.log("OUTCOME: complete");
