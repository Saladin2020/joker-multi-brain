#!/usr/bin/env node
/**
 * Joker Brain MCP (stdio) — command analyze / paper / playbooks / settings from Cursor chat.
 *
 * Env:
 *   JOKER_BRAIN_URL  default http://127.0.0.1:8080
 */
import { createInterface } from "node:readline";

const BASE = (process.env.JOKER_BRAIN_URL || "http://127.0.0.1:8080").replace(/\/$/, "");

async function brain(path, { method = "GET", body } = {}) {
  const ctrl = AbortSignal.timeout(20000);
  const opts = {
    method,
    signal: ctrl,
    headers: body ? { "Content-Type": "application/json", Accept: "application/json" } : { Accept: "application/json" },
  };
  if (body !== undefined) opts.body = JSON.stringify(body);
  const res = await fetch(`${BASE}${path}`, opts);
  const text = await res.text();
  let data;
  try {
    data = text ? JSON.parse(text) : {};
  } catch {
    data = { raw: text };
  }
  if (!res.ok) {
    const err = new Error(data.error || data.hint_th || res.statusText || `HTTP ${res.status}`);
    err.data = data;
    throw err;
  }
  return data;
}

function okText(obj) {
  return {
    content: [{ type: "text", text: typeof obj === "string" ? obj : JSON.stringify(obj, null, 2) }],
  };
}

function errText(e) {
  return {
    isError: true,
    content: [{ type: "text", text: e?.message || String(e) }],
  };
}

const TOOLS = [
  {
    name: "joker_analyze",
    description:
      "Analyze Joker Brain: regime, gates, walk-forward, pairs EV, shadow/pairs live, why no trade. Use when user asks วิเคราะห์ระบบ.",
    inputSchema: {
      type: "object",
      properties: {
        save_playbook: { type: "boolean", description: "Save this analyze as a playbook" },
        text: { type: "string", description: "Optional note" },
        title: { type: "string" },
      },
    },
  },
  {
    name: "joker_command",
    description:
      "Run agent command: help|analyze|status|set_paper|paper|playbook.save|playbook.list. Live trading is blocked in phase 1.",
    inputSchema: {
      type: "object",
      properties: {
        cmd: { type: "string", description: "Command name" },
        text: { type: "string" },
        title: { type: "string" },
        symbol: { type: "string" },
        side: { type: "string", enum: ["buy", "sell"] },
        legs: { type: "string" },
        strategy: { type: "string" },
        paper_mode: { type: "boolean" },
        save_playbook: { type: "boolean" },
        method: { type: "object" },
        tags: { type: "array", items: { type: "string" } },
        limit: { type: "number" },
      },
      required: ["cmd"],
    },
  },
  {
    name: "joker_paper",
    description: "Send a paper signal (no real order) and save playbook. For practice / method logging from chat.",
    inputSchema: {
      type: "object",
      properties: {
        symbol: { type: "string", description: "e.g. EURUSDm" },
        side: { type: "string", enum: ["buy", "sell"] },
        text: { type: "string", description: "Reason / method" },
        title: { type: "string" },
        strategy: { type: "string" },
      },
      required: ["side"],
    },
  },
  {
    name: "joker_set_paper_mode",
    description: "Turn Brain paper_mode on/off (paper=true means no real orders).",
    inputSchema: {
      type: "object",
      properties: {
        paper_mode: { type: "boolean" },
      },
      required: ["paper_mode"],
    },
  },
  {
    name: "joker_playbooks",
    description: "List saved playbooks (methods + outcomes).",
    inputSchema: {
      type: "object",
      properties: {
        limit: { type: "number" },
      },
    },
  },
  {
    name: "joker_playbook_save",
    description: "Save a method/playbook from chat without sending a signal.",
    inputSchema: {
      type: "object",
      properties: {
        title: { type: "string" },
        text: { type: "string" },
        mode: { type: "string", description: "analyze|paper|status" },
        method: { type: "object" },
        tags: { type: "array", items: { type: "string" } },
      },
      required: ["title"],
    },
  },
  {
    name: "joker_health",
    description: "Brain health + regime + production gates snapshot.",
    inputSchema: { type: "object", properties: {} },
  },
  {
    name: "joker_settings_get",
    description: "Get current Brain settings JSON.",
    inputSchema: { type: "object", properties: {} },
  },
  {
    name: "joker_settings_patch",
    description:
      "Patch settings (merge over current). Only pass fields to change. Never wipe unrelated keys.",
    inputSchema: {
      type: "object",
      properties: {
        patch: { type: "object", description: "Partial settings object" },
      },
      required: ["patch"],
    },
  },
];

async function callTool(name, args = {}) {
  switch (name) {
    case "joker_analyze": {
      const q = new URLSearchParams();
      if (args.save_playbook) q.set("save", "1");
      if (args.text) q.set("text", args.text);
      if (args.title) q.set("title", args.title);
      const qs = q.toString();
      return okText(await brain(`/api/agent/analyze${qs ? `?${qs}` : ""}`));
    }
    case "joker_command":
      return okText(await brain("/api/agent/command", { method: "POST", body: args }));
    case "joker_paper":
      return okText(
        await brain("/api/agent/command", {
          method: "POST",
          body: {
            cmd: "paper",
            symbol: args.symbol || "EURUSDm",
            side: args.side || "buy",
            text: args.text || "",
            title: args.title || `mcp paper ${args.side} ${args.symbol || "EURUSDm"}`,
            strategy: args.strategy || "agent_paper",
            save_playbook: true,
            method: { summary: args.text || "from Cursor MCP", source: "mcp" },
          },
        })
      );
    case "joker_set_paper_mode":
      return okText(
        await brain("/api/agent/command", {
          method: "POST",
          body: { cmd: "set_paper", paper_mode: !!args.paper_mode, save_playbook: true },
        })
      );
    case "joker_playbooks":
      return okText(await brain(`/api/agent/playbooks?limit=${args.limit || 30}`));
    case "joker_playbook_save":
      return okText(
        await brain("/api/agent/command", {
          method: "POST",
          body: {
            cmd: "playbook.save",
            title: args.title,
            text: args.text || "",
            tags: args.tags || ["mcp", "chat"],
            method: { ...(args.method || {}), mode: args.mode || "analyze", source: "mcp" },
          },
        })
      );
    case "joker_health":
      return okText(await brain("/api/health"));
    case "joker_settings_get":
      return okText(await brain("/api/settings"));
    case "joker_settings_patch": {
      const cur = await brain("/api/settings");
      const merged = { ...cur, ...(args.patch || {}) };
      return okText(await brain("/api/settings", { method: "POST", body: merged }));
    }
    default:
      return errText(new Error(`unknown tool: ${name}`));
  }
}

function write(msg) {
  process.stdout.write(JSON.stringify(msg) + "\n");
}

async function handle(msg) {
  const { id, method, params } = msg;
  if (method === "initialize") {
    write({
      jsonrpc: "2.0",
      id,
      result: {
        protocolVersion: "2024-11-05",
        capabilities: { tools: {} },
        serverInfo: { name: "joker-brain", version: "1.0.0" },
      },
    });
    return;
  }
  if (method === "notifications/initialized" || method === "initialized") return;
  if (method === "tools/list") {
    write({ jsonrpc: "2.0", id, result: { tools: TOOLS } });
    return;
  }
  if (method === "tools/call") {
    const name = params?.name;
    const args = params?.arguments || {};
    try {
      const result = await callTool(name, args);
      write({ jsonrpc: "2.0", id, result });
    } catch (e) {
      write({ jsonrpc: "2.0", id, result: errText(e) });
    }
    return;
  }
  if (method === "ping") {
    write({ jsonrpc: "2.0", id, result: {} });
    return;
  }
  if (id !== undefined) {
    write({
      jsonrpc: "2.0",
      id,
      error: { code: -32601, message: `Method not found: ${method}` },
    });
  }
}

const rl = createInterface({ input: process.stdin, crlfDelay: Infinity });
rl.on("line", (line) => {
  const trimmed = line.trim();
  if (!trimmed) return;
  let msg;
  try {
    msg = JSON.parse(trimmed);
  } catch {
    return;
  }
  handle(msg).catch((e) => {
    if (msg?.id !== undefined) write({ jsonrpc: "2.0", id: msg.id, result: errText(e) });
  });
});

process.stderr.write(`joker-mcp ready → ${BASE}\n`);
