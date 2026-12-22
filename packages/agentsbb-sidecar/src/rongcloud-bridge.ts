/**
 * RongCloud SDK sidecar for the Go AgentsBB CLI.
 *
 * The Go CLI owns all commands, device config, agent runtime and business
 * protocols. This process only wraps the official @rongcloud/imlib-next
 * client SDK (no Go client SDK exists) and exposes a minimal JSON-lines RPC
 * over stdin/stdout:
 *
 *   Go -> bridge: {"type":"request","id":"1","method":"connect","params":{...}}
 *   bridge -> Go: {"type":"response","id":"1","ok":true,"result":{...}}
 *   bridge -> Go: {"type":"event","event":"message","data":{...}}
 *
 * stdout carries protocol frames only; all SDK logs go to stderr.
 */
import type { BaseMessage, IAReceivedMessage } from "@rongcloud/imlib-next";
import { cliVersion } from "./version.js";
import { planReadReceipt, type InboundIMMessage } from "./read-receipt.js";

declare const __AGENTSBB_VERSION__: string | undefined;

type CommandMessageCtor = new (content: Record<string, unknown>) => BaseMessage<Record<string, unknown>>;

const SEND_FREQUENCY_TOO_FAST = 20604;
const SEND_RETRY_ATTEMPTS = 4;
const SEND_RETRY_BASE_MS = 250;
const NOT_IN_CHATROOM = 23406;
const CHATROOM_NOT_EXIST = 23410;
const CHATROOM_REJOIN_ATTEMPTS = 2;
const SEND_QUEUE_INTERVAL_MS = 220;

// Must stay in sync with CUSTOM_MESSAGE_TYPES in run.ts and the web client.
const CUSTOM_MESSAGE_TYPES: ReadonlyArray<readonly [string, boolean, boolean]> = [
  ["command", false, false],
  ["card_message", true, true],
  ["card_update", true, true],
  ["card_action", false, false],
  ["chat_stream", true, false],
  ["chat_stream_chunk", true, false],
  ["chat_stop", false, false],
  ["chat_stop_result", false, false],
  ["file_message", true, true],
];

const CUSTOM_TYPE_NAME_MAX_CHARS = 32;

// Hub clients (agentsbb-rc-hub / xuangene) may pass an explicit custom type
// list; omitted keeps the legacy 9 types exactly as before.
function resolveCustomTypes(value: unknown): ReadonlyArray<readonly [string, boolean, boolean]> {
  if (value === undefined) return CUSTOM_MESSAGE_TYPES;
  if (!Array.isArray(value)) throw new Error("connect customTypes must be an array");
  const seen = new Set<string>();
  const types: Array<readonly [string, boolean, boolean]> = [];
  for (const entry of value) {
    if (!Array.isArray(entry) || entry.length !== 3) {
      throw new Error("connect customTypes entries must be [name, persisted, counted]");
    }
    const [name, persisted, counted] = entry as [unknown, unknown, unknown];
    if (typeof name !== "string" || !name || name.length > CUSTOM_TYPE_NAME_MAX_CHARS) {
      throw new Error("connect customTypes name must be a non-empty string up to 32 chars");
    }
    if (name.toUpperCase().startsWith("RC:")) {
      throw new Error("connect customTypes name must not start with RC:");
    }
    if (typeof persisted !== "boolean" || typeof counted !== "boolean") {
      throw new Error("connect customTypes persisted/counted must be booleans");
    }
    if (seen.has(name)) continue;
    seen.add(name);
    types.push([name, persisted, counted]);
  }
  return types;
}

type SendFailureAction = "rejoin" | "retry" | "fail";

function isChatroomMembershipError(code: number): boolean {
  return code === NOT_IN_CHATROOM || code === CHATROOM_NOT_EXIST;
}

function planSendFailure(code: number, attempt: number): SendFailureAction {
  if (isChatroomMembershipError(code) && attempt < CHATROOM_REJOIN_ATTEMPTS) return "rejoin";
  if (code === SEND_FREQUENCY_TOO_FAST && attempt < SEND_RETRY_ATTEMPTS) return "retry";
  return "fail";
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

class SendThrottle {
  private queue: Promise<void> = Promise.resolve();
  private lastStart = 0;

  run<T>(task: () => Promise<T>): Promise<T> {
    const result = this.queue.then(async () => {
      const wait = this.lastStart + SEND_QUEUE_INTERVAL_MS - Date.now();
      if (wait > 0) await sleep(wait);
      this.lastStart = Date.now();
      return task();
    });
    this.queue = result.then(
      () => undefined,
      () => undefined,
    );
    return result;
  }
}

function writeFrame(frame: Record<string, unknown>): void {
  process.stdout.write(JSON.stringify(frame) + "\n");
}

function writeLog(level: "warn" | "error", message: string, extra?: unknown): void {
  const suffix = extra === undefined ? "" : " " + JSON.stringify(extra);
  process.stderr.write("[rongcloud-bridge] " + level + " " + message + suffix + "\n");
}

let imlibModule: typeof import("@rongcloud/imlib-next") | null = null;
let selfUserId: string | undefined;
let listenerAttached = false;
let connectionListenerAttached = false;
let connectCredentials: { appKey: string; token: string } | null = null;
let explicitDisconnect = false;
let reconnectTimer: ReturnType<typeof setTimeout> | null = null;
let reconnectInFlight = false;
let reconnectAttempt = 0;
const customMessages = new Map<string, CommandMessageCtor>();
const joinedChatrooms = new Set<string>();
const sendThrottle = new SendThrottle();

async function loadImlib(): Promise<typeof import("@rongcloud/imlib-next")> {
  if (imlibModule) return imlibModule;
  const { installBrowserShim } = await import("./browser-shim.js");
  installBrowserShim();
  imlibModule = await import("@rongcloud/imlib-next");
  return imlibModule;
}

function toBaseMessage(imlib: typeof import("@rongcloud/imlib-next"), objectName: string, content: string): BaseMessage<never> {
  if (objectName === "RC:TxtMsg") {
    return new imlib.TextMessage(JSON.parse(content) as { content: string }) as BaseMessage<never>;
  }
  const custom = customMessages.get(objectName);
  if (custom) {
    return new custom(JSON.parse(content) as Record<string, unknown>) as BaseMessage<never>;
  }
  throw new Error("unsupported objectName: " + objectName);
}

async function ensureChatroomJoined(imlib: typeof import("@rongcloud/imlib-next"), targetId: string, force = false): Promise<void> {
  if (!force && joinedChatrooms.has(targetId)) return;
  joinedChatrooms.delete(targetId);
  const joined = await imlib.joinExistChatRoom(targetId, { count: -1 });
  if (joined.isOk) {
    joinedChatrooms.add(targetId);
    return;
  }
  const created = await imlib.joinChatRoom(targetId, { count: -1 });
  if (!created.isOk) throw new Error("join chatroom failed: " + created.code + " " + created.msg);
  joinedChatrooms.add(targetId);
}

async function acknowledgeReceipt(imlib: typeof import("@rongcloud/imlib-next"), m: IAReceivedMessage): Promise<void> {
  const plan = planReadReceipt(m, selfUserId);
  if (!plan) return;
  try {
    if (plan.channel === "private") {
      const res = await imlib.sendReadReceiptMessage(plan.targetId, plan.messageUId, plan.sentTime);
      if (!res.isOk) writeLog("warn", "read receipt (private) failed: " + res.code + " " + res.msg);
      return;
    }
    const res = await imlib.sendReadReceiptResponseV5(
      { conversationType: plan.conversationType, targetId: plan.targetId },
      [plan.messageUId],
    );
    if (!res.isOk) writeLog("warn", "read receipt (group) failed: " + res.code + " " + res.msg);
  } catch (err) {
    writeLog("warn", "read receipt failed: " + (err instanceof Error ? err.message : String(err)));
  }
}

async function connect(params: Record<string, unknown>): Promise<Record<string, unknown>> {
  const appKey = typeof params.appKey === "string" ? params.appKey.trim() : "";
  const token = typeof params.token === "string" ? params.token.trim() : "";
  if (!appKey || !token) throw new Error("connect requires appKey and token");
  const customTypes = resolveCustomTypes(params.customTypes);
  connectCredentials = { appKey, token };
  explicitDisconnect = false;
  reconnectAttempt = 0;
  if (reconnectTimer) {
    clearTimeout(reconnectTimer);
    reconnectTimer = null;
  }
  const imlib = await loadImlib();
  imlib.init({ appkey: appKey });
  joinedChatrooms.clear();
  customMessages.clear();
  for (const [name, persisted, counted] of customTypes) {
    customMessages.set(name, imlib.registerMessageType<Record<string, unknown>>(name, persisted, counted));
  }
  if (!listenerAttached) {
    listenerAttached = true;
    imlib.addEventListener(imlib.Events.MESSAGES, (evt: { messages: IAReceivedMessage[] }) => {
      for (const m of evt.messages) {
        void acknowledgeReceipt(imlib, m);
        const raw = m.content as unknown;
        const content = typeof raw === "string" ? raw : JSON.stringify(raw ?? {});
        const inbound: InboundIMMessage = {
          objectName: m.messageType,
          fromUserId: m.senderUserId,
          toUserId: "",
          targetId: m.targetId,
          conversationType: m.conversationType,
          content,
          ...(m.messageUId ? { messageUId: m.messageUId } : {}),
        };
        writeFrame({ type: "event", event: "message", data: inbound });
      }
    });
  }
  if (!connectionListenerAttached) {
    connectionListenerAttached = true;
    imlib.addEventListener(imlib.Events.DISCONNECT, (code: number) => {
      if (explicitDisconnect) return;
      writeLog("warn", "connection disconnected: code=" + String(code ?? "unknown"));
      writeFrame({ type: "event", event: "connection", data: { state: "disconnected", code: code ?? 0 } });
      scheduleReconnect("disconnect:" + String(code ?? "unknown"));
    });
    imlib.addEventListener(imlib.Events.CONNECTED, () => {
      if (explicitDisconnect) return;
      reconnectAttempt = 0;
      const uid = imlib.getCurrentUserId?.() || selfUserId || "";
      if (uid) selfUserId = uid;
      writeFrame({ type: "event", event: "connection", data: { state: "connected", selfUserId: selfUserId || "" } });
    });
  }
  const res = await imlib.connect(token);
  if (!res.isOk) throw new Error("imlib connect failed: " + res.code + " " + res.msg);
  selfUserId = res.data?.userId || imlib.getCurrentUserId() || undefined;
  writeFrame({ type: "event", event: "connection", data: { state: "connected", selfUserId: selfUserId || "" } });
  return { selfUserId: selfUserId || "" };
}

// When the hub manages the sidecar lifecycle (AGENTSBB_BRIDGE_MANAGED=1),
// the sidecar reports disconnects as events and never schedules its own
// reconnect; the hub/supervisor owns backoff and re-connect.
const MANAGED_BY_HUB = process.env.AGENTSBB_BRIDGE_MANAGED === "1";

function scheduleReconnect(reason: string): void {
  if (MANAGED_BY_HUB) return;
  if (!connectCredentials || explicitDisconnect || reconnectTimer) return;
  const attempt = reconnectAttempt++;
  const delay = Math.min(30000, 1000 * 2 ** Math.min(attempt, 5)) + Math.floor(Math.random() * 500);
  writeLog("warn", `scheduling reconnect in ${delay}ms reason=${reason} attempt=${attempt + 1}`);
  reconnectTimer = setTimeout(() => {
    reconnectTimer = null;
    void reconnectNow();
  }, delay);
}

async function reconnectNow(): Promise<void> {
  if (!connectCredentials || explicitDisconnect) return;
  if (reconnectInFlight) {
    scheduleReconnect("reconnect-busy");
    return;
  }
  reconnectInFlight = true;
  try {
    const imlib = await loadImlib();
    joinedChatrooms.clear();
    const res = await imlib.connect(connectCredentials.token);
    if (!res.isOk) throw new Error("imlib reconnect failed: " + res.code + " " + res.msg);
    selfUserId = res.data?.userId || imlib.getCurrentUserId() || selfUserId;
    reconnectAttempt = 0;
    writeLog("warn", "reconnected successfully");
    writeFrame({ type: "event", event: "connection", data: { state: "connected", selfUserId: selfUserId || "" } });
  } catch (err) {
    writeLog("warn", "reconnect failed: " + (err instanceof Error ? err.message : String(err)));
    reconnectInFlight = false;
    scheduleReconnect("retry");
    return;
  }
  reconnectInFlight = false;
}

async function sendPrivate(params: Record<string, unknown>): Promise<Record<string, unknown>> {
  const imlib = await loadImlib();
  const toUserId = typeof params.toUserId === "string" ? params.toUserId.trim() : "";
  const objectName = typeof params.objectName === "string" ? params.objectName : "";
  const content = typeof params.content === "string" ? params.content : "";
  if (!toUserId || !objectName) throw new Error("send requires toUserId and objectName");
  const conversation = { conversationType: imlib.ConversationType.PRIVATE, targetId: toUserId };
  const message = toBaseMessage(imlib, objectName, content);
  await sendThrottle.run(async () => {
    for (let attempt = 1; ; attempt += 1) {
      const res = await imlib.sendMessage(conversation, message);
      if (res.isOk) return;
      if (res.code !== SEND_FREQUENCY_TOO_FAST || attempt >= SEND_RETRY_ATTEMPTS) {
        throw new Error("imlib sendMessage failed: " + res.code + " " + res.msg);
      }
      await sleep(SEND_RETRY_BASE_MS * 2 ** (attempt - 1));
    }
  });
  return { ok: true };
}

async function sendConversation(params: Record<string, unknown>): Promise<Record<string, unknown>> {
  const imlib = await loadImlib();
  const conversationType = Number(params.conversationType);
  const targetId = typeof params.targetId === "string" ? params.targetId.trim() : "";
  const objectName = typeof params.objectName === "string" ? params.objectName : "";
  const content = typeof params.content === "string" ? params.content : "";
  if (![1, 3, 4].includes(conversationType) || !targetId || !objectName) {
    throw new Error("sendMessageTo requires conversationType(1|3|4), targetId and objectName");
  }
  const conversation = {
    conversationType:
      conversationType === 3 ? imlib.ConversationType.GROUP
      : conversationType === 4 ? imlib.ConversationType.CHATROOM
      : imlib.ConversationType.PRIVATE,
    targetId,
  };
  const message = toBaseMessage(imlib, objectName, content);
  const isChatroom = conversationType === 4;
  await sendThrottle.run(async () => {
    if (isChatroom) await ensureChatroomJoined(imlib, targetId).catch(() => {});
    for (let attempt = 1; ; attempt += 1) {
      const res = await imlib.sendMessage(conversation, message);
      if (res.isOk) return;
      const action = planSendFailure(res.code, attempt);
      if (action === "fail") throw new Error("imlib sendMessage failed: " + res.code + " " + res.msg);
      if (action === "rejoin") {
        await ensureChatroomJoined(imlib, targetId, true).catch((err: unknown) => {
          writeLog("warn", "join chatroom before retry failed: " + (err instanceof Error ? err.message : String(err)));
        });
        continue;
      }
      await sleep(SEND_RETRY_BASE_MS * 2 ** (attempt - 1));
    }
  });
  return { ok: true };
}

async function disconnect(): Promise<Record<string, unknown>> {
  explicitDisconnect = true;
  connectCredentials = null;
  if (reconnectTimer) {
    clearTimeout(reconnectTimer);
    reconnectTimer = null;
  }
  reconnectAttempt = 0;
  joinedChatrooms.clear();
  if (imlibModule) {
    try {
      await imlibModule.disconnect();
    } catch (err) {
      writeLog("warn", "disconnect failed: " + (err instanceof Error ? err.message : String(err)));
    }
  }
  selfUserId = undefined;
  writeFrame({ type: "event", event: "connection", data: { state: "disconnected" } });
  return { ok: true };
}

async function handleRequest(req: { id?: string; method?: string; params?: Record<string, unknown> }): Promise<void> {
  const id = typeof req.id === "string" ? req.id : String(req.id ?? "");
  const method = typeof req.method === "string" ? req.method : "";
  const params = req.params && typeof req.params === "object" ? req.params : {};
  try {
    let result: Record<string, unknown>;
    switch (method) {
      case "ping":
        result = { pong: true, selfUserId: selfUserId || "" };
        break;
      case "connect":
        result = await connect(params);
        break;
      case "disconnect":
        result = await disconnect();
        break;
      case "sendMessage":
        result = await sendPrivate(params);
        break;
      case "sendMessageTo":
        result = await sendConversation(params);
        break;
      default:
        throw new Error("unsupported method: " + method);
    }
    writeFrame({ type: "response", id, ok: true, result });
  } catch (err) {
    const message = err instanceof Error ? err.message : String(err);
    writeLog("error", "request failed method=" + method, { id, message });
    writeFrame({ type: "response", id, ok: false, error: { code: "bridge_error", message } });
  }
}

function main(): void {
  if (process.argv.includes("--version")) {
    const v = typeof __AGENTSBB_VERSION__ === "string" && __AGENTSBB_VERSION__.trim()
      ? __AGENTSBB_VERSION__.trim()
      : cliVersion();
    process.stdout.write(v + "\n");
    return;
  }
  // Protect the protocol stream: libraries sometimes log to stdout.
  console.log = (...args: unknown[]) => {
    process.stderr.write(args.map((a) => (typeof a === "string" ? a : JSON.stringify(a))).join(" ") + "\n");
  };
  console.info = console.log;
  // Keep the RPC sidecar alive if the RongCloud SDK raises from a background
  // request handler (for example a transient "Illegal buffer" protobuf decode
  // error). Letting Node exit here silently kills one agent's IM connection
  // while the supervisor still believes the agent is online.
  process.on("uncaughtException", (err: unknown) => {
    writeLog("error", "uncaught exception: " + (err instanceof Error ? err.stack || err.message : String(err)));
  });
  process.on("unhandledRejection", (reason: unknown) => {
    writeLog("error", "unhandled rejection: " + (reason instanceof Error ? reason.stack || reason.message : String(reason)));
  });

  let buffer = "";
  process.stdin.setEncoding("utf8");
  process.stdin.on("data", (chunk: string) => {
    buffer += chunk;
    let idx = buffer.indexOf("\n");
    while (idx >= 0) {
      const line = buffer.slice(0, idx).trim();
      buffer = buffer.slice(idx + 1);
      if (line) {
        try {
          const parsed = JSON.parse(line) as { type?: string; id?: string; method?: string; params?: Record<string, unknown> };
          if (parsed.type === "request" || parsed.method) {
            void handleRequest(parsed);
          }
        } catch (err) {
          writeLog("error", "invalid request json: " + (err instanceof Error ? err.message : String(err)));
        }
      }
      idx = buffer.indexOf("\n");
    }
  });
  process.stdin.on("end", () => {
    void disconnect().finally(() => process.exit(0));
  });
  const stop = () => {
    void disconnect().finally(() => process.exit(0));
  };
  process.on("SIGINT", stop);
  process.on("SIGTERM", stop);
  writeFrame({ type: "event", event: "ready", data: { version: cliVersion() } });
}

main();
