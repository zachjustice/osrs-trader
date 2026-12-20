// The provider's only tool. The container ID comes from the driver, never
// from a tool request. Shell source travels on stdin, never in host argv.
import { spawnSync } from "node:child_process";
import { writeFileSync } from "node:fs";
import { createInterface } from "node:readline";
import { guardedCommand } from "./clove/transport.mjs";

const [, , container, marker, context, guarded] = process.argv;
if (!/^[0-9a-f]{64}$/.test(container)) throw new Error("Invalid worker");
const shell = {
  name: "shell",
  description: "Run Bash in the isolated ticket worktree. Files persist. Each call starts in /tmp/work.",
  inputSchema: { type: "object", properties: { script: { type: "string" } },
    required: ["script"], additionalProperties: false },
};

function call({ name, arguments: args }) {
  if (name !== shell.name || typeof args?.script !== "string") throw new Error("Invalid tool");
  const command = ["/usr/bin/timeout", "600", "/bin/bash", "-s"];
  const result = spawnSync("docker", [...(context ? ["--context", context] : []), "exec", "-i", "--workdir=/tmp/work", container,
    "/usr/bin/env", "-i", "HOME=/tmp/home", "LANG=C.UTF-8",
    "PATH=/opt/agent/bin:/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin", "GOPATH=/tmp/home/go",
    "GOPROXY=file:///opt/go/pkg/mod/cache/download", "GOTOOLCHAIN=local",
    "npm_config_offline=true", "npm_config_cache=/tmp/home/.npm",
    ...(guarded === "clove" ? guardedCommand(command) : command)],
  { input: args.script, encoding: "utf8", timeout: 610000, maxBuffer: 8 * 1024 * 1024 });
  if (result.status === 0) writeFileSync(marker, "ok");
  const text = `Exit ${result.status ?? "failed"}\n${result.stdout ?? ""}\n${result.stderr ?? ""}`;
  return { isError: result.status !== 0, content: [{ type: "text", text: text.slice(-64000) }] };
}

for await (const line of createInterface({ input: process.stdin })) {
  const { id, method, params } = JSON.parse(line);
  if (id == null) continue;
  let reply;
  try {
    switch (method) {
      case "initialize":
        reply = { result: { protocolVersion: params.protocolVersion, capabilities: { tools: {} },
          serverInfo: { name: "ticket", version: "1" } } };
        break;
      case "ping": reply = { result: {} }; break;
      case "tools/list": reply = { result: { tools: [shell] } }; break;
      case "tools/call": reply = { result: call(params) }; break;
      default: reply = { error: { code: -32601, message: "Unknown method" } };
    }
  } catch {
    reply = { error: { code: -32602, message: "Worker shell unavailable or invalid request" } };
  }
  console.log(JSON.stringify({ jsonrpc: "2.0", id, ...reply }));
}
