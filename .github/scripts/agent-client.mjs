// Provider sign-in stays in the trusted client. Start outside every checkout
// with no host editing, shell, plugin or connected app tools.
import { spawnSync } from "node:child_process";
import { existsSync, mkdirSync, readFileSync, realpathSync } from "node:fs";
import { delimiter, dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const shell = fileURLToPath(new URL("./agent-shell.mjs", import.meta.url));
const schema = fileURLToPath(new URL("./review-findings.schema.json", import.meta.url));

// A CLI that cannot sign in exits non-zero before its first tool call. Codex
// echoes its prompt to stderr, and ticket text can mention signing in, so the
// prompt is cut from the log before matching.
const SIGNED_OUT = [/\bfailed to authenticate\b/i, /\boauth session expired\b/i, /\bnot logged in\b/i,
  /\bplease (?:run \/login|log ?in again|sign in again)\b/i, /\binvalid api key\b/i];
// Exit status run-agent.sh and ticket-afk.sh read as "stop for a sign-in".
export const EXIT_SIGNED_OUT = 79;

export function isSignedOutMessage(status, log, prompt) {
  return status !== 0 && SIGNED_OUT.some(pattern => pattern.test(log.split(prompt).join("")));
}

// Only a status command that ran and said so counts. A timeout, crash or
// unknown subcommand is an ordinary failure, which can still swap engines.
export function statusSaysSignedOut(provider, { status, stdout = "", stderr = "" }) {
  if (status !== 1) return false;
  if (provider === "codex") return /\bnot logged in\b/i.test(stdout + stderr);
  try { return JSON.parse(stdout).loggedIn === false; } catch { return false; }
}

export function workerExit({ status, signedOut }) {
  return signedOut === true ? EXIT_SIGNED_OUT : status > 74 ? 1 : status;
}

function authStatus(executable, provider, env) {
  const args = provider === "claude" ? ["auth", "status"] : ["login", "status"];
  return spawnSync(executable, args, { env, encoding: "utf8", timeout: 30000 });
}

function codexArgs(job, server, executable) {
  const disabled = ["shell_tool", "unified_exec", "view_image", "browser_use", "computer_use",
    "apps", "plugins", "hooks", "multi_agent", "image_generation", "shell_snapshot", "code_mode"];
  // The native sandbox helper must be able to execute Codex itself.
  const roots = new Set([":minimal", ":workspace_roots", "/bin", "/usr", "/System",
    dirname(executable), dirname(realpathSync(executable))]);
  const filesystem = [...roots].map(path => JSON.stringify(path) + '="read"').join(",");
  const args = ["exec", "--ignore-user-config", "--ignore-rules", "--strict-config",
    "--skip-git-repo-check", "--ephemeral", "--model", job.model,
    ...disabled.flatMap(feature => ["--disable", feature]), "--enable", "skip_host_skill_discovery",
    "-c", 'approval_policy="never"', "-c", 'web_search="disabled"',
    "-c", 'default_permissions="ticket"', "-c", `permissions.ticket.filesystem={${filesystem}}`,
    "-c", "permissions.ticket.network.enabled=false",
    "-c", "mcp_servers.ticket.command=" + JSON.stringify(server.command),
    "-c", "mcp_servers.ticket.args=" + JSON.stringify(server.args),
    "-c", 'mcp_servers.ticket.default_tools_approval_mode="approve"',
    "-c", "mcp_servers.ticket.required=true", "-c", "mcp_servers.ticket.tool_timeout_sec=620"];
  if (job.effort) args.push("-c", "model_reasoning_effort=" + JSON.stringify(job.effort));
  if (job.mode === "review") args.push("--output-schema", schema);
  return [...args, "-"];
}

function claudeArgs(job, server) {
  const args = ["-p", "--restricted", "--tools", "", "--disable-slash-commands",
    "--no-session-persistence", "--strict-mcp-config", "--permission-mode", "dontAsk",
    "--mcp-config", JSON.stringify({ mcpServers: { ticket: server } }),
    "--allowedTools", "mcp__ticket__shell", "--model", job.model];
  if (job.effort) args.push("--effort", job.effort);
  if (job.mode === "review") args.push("--output-format", "json", "--json-schema", readFileSync(schema, "utf8"));
  return args;
}

export function invoke(job, directory, container, context) {
  const cwd = join(directory, "client");
  mkdirSync(cwd);
  const marker = join(directory, "shell-used");
  const server = { command: process.execPath, args: [shell, container, marker] };
  if (context || process.env.DOCKER_CONTEXT) server.args.push(context || process.env.DOCKER_CONTEXT);
  if (job.prepared) server.args.push("clove");
  const executable = process.env.PATH.split(delimiter).filter(path => path.startsWith("/"))
    .map(path => join(path, job.provider)).find(existsSync);
  if (!executable) throw new Error("Provider unavailable");
  const claude = job.provider === "claude";
  const args = claude ? claudeArgs(job, server) : codexArgs(job, server, executable);
  const input = `Call the ticket MCP shell directly for ALL work. Do not use Code Mode. The actual repository is in that tool.
Read AGENTS.md there before working. Each Bash call starts in /tmp/work.
${job.prepared ? "Web dependencies are already installed in this private checkout. Run web checks directly; use agent-web-install after manifest changes or for a clean install." : "Go and npm dependencies are cached offline. Use agent-web-install in web for a clean offline dependency install, including after manifest changes."} Localhost works.
Commit any changes in the worker. The driver handles all remote operations.\n\n${job.prompt}`;
  const env = { HOME: process.env.HOME, TMPDIR: process.env.TMPDIR, USER: process.env.USER,
    LOGNAME: process.env.LOGNAME, PATH: process.env.PATH, LANG: "en_US.UTF-8" };
  const { status, stdout, stderr } = spawnSync(executable, args, {
    env, cwd, input, encoding: "utf8", timeout: 3600000, maxBuffer: 64 * 1024 * 1024,
  });
  const used = existsSync(marker);
  // Codex writes its full prompt and transcript to stderr. Only parse the
  // final message for outcomes. Keep errors for quota detection on failure.
  const log = status === 0 && used ? stdout : (stderr || "") + (stdout || "");
  const signedOut = !used && (isSignedOutMessage(status, log, input)
    || statusSaysSignedOut(job.provider, authStatus(executable, job.provider, env)));
  if (signedOut) console.error(`${job.provider} is signed out. Sign in again, then resume.`);
  else if (!used) console.error("No successful ticket shell call. Check provider sign-in, MCP support and Docker.");
  let review = "";
  if (used && job.mode === "review" && status === 0) {
    if (!claude) review = stdout;
    else {
      try { review = JSON.stringify(JSON.parse(stdout).structured_output) || ""; }
      catch { /* Driver validates results and detects provider limits. */ }
    }
  }
  return { status: used ? status ?? 1 : 1, log, review, signedOut };
}
