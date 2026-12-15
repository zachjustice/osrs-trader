import assert from "node:assert/strict";
import test from "node:test";

import { signedOutMessage } from "./agent-client.mjs";

test("an expired Claude session is a sign-out", () => {
  assert.ok(signedOutMessage("Failed to authenticate: OAuth session expired and could not be refreshed\n"));
});

test("a provider failure that is not about sign-in is not a sign-out", () => {
  assert.ok(!signedOutMessage("MCP server ticket failed to start\n"));
  assert.ok(!signedOutMessage("You've hit your usage limit. Try again at 2031-01-01T00:00:00Z\n"));
});
