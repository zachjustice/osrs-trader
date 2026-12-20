import assert from "node:assert/strict";
import test from "node:test";

import { EXIT_SIGNED_OUT, isSignedOutMessage, statusSaysSignedOut, workerExit } from "./agent-client.mjs";

const prompt = "Fix the page that says Not logged in when a session expires.";

test("an expired Claude session is a sign-out", () => {
  assert.ok(isSignedOutMessage(1, "Failed to authenticate: OAuth session expired and could not be refreshed\n", prompt));
});

test("a provider failure that is not about sign-in is not a sign-out", () => {
  assert.ok(!isSignedOutMessage(1, "MCP server ticket failed to start\n", prompt));
  assert.ok(!isSignedOutMessage(1, "You've hit your usage limit. Try again at 2031-01-01T00:00:00Z\n", prompt));
});

test("ticket text echoed in the prompt is not a sign-out", () => {
  assert.ok(!isSignedOutMessage(1, `user\n${prompt}\nMCP server ticket failed to start\n`, prompt));
});

test("a reply that succeeded is not a sign-out, whatever it says", () => {
  assert.ok(!isSignedOutMessage(0, "The user is not logged in on that page.\n", prompt));
});

test("only a status command that reports a sign-out counts", () => {
  assert.ok(statusSaysSignedOut("claude", { status: 1, stdout: '{"loggedIn":false}' }));
  assert.ok(statusSaysSignedOut("codex", { status: 1, stdout: "Not logged in\n" }));
  assert.ok(!statusSaysSignedOut("claude", { status: 0, stdout: '{"loggedIn":true}' }));
  assert.ok(!statusSaysSignedOut("claude", { status: null, stdout: "" }), "timeout");
  assert.ok(!statusSaysSignedOut("claude", { status: 1, stderr: "error: unknown command 'auth'" }));
  assert.ok(!statusSaysSignedOut("codex", { status: 1, stderr: "Error loading configuration" }));
});

test("a sign-out takes precedence over the worker status", () => {
  assert.equal(workerExit({ status: 1, signedOut: true }), EXIT_SIGNED_OUT);
  assert.equal(workerExit({ status: 1, signedOut: false }), 1);
  assert.equal(workerExit({ status: 75 }), 1);
  assert.equal(workerExit({ status: 1, signedOut: "yes" }), 1);
});
