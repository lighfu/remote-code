import assert from "node:assert/strict";
import { createHmac } from "node:crypto";
import { readFile } from "node:fs/promises";
import test from "node:test";

const origin = "http://127.0.0.1:8787";
const modKey = "a".repeat(64);
const proofKey = "b".repeat(64);
const sessionId = "a876de02-475e-4b13-8de3-9b18e5b09a80";
const otherSessionId = "bb4e936a-e3cf-4afd-b06a-b50a791f8e83";
const message = { id: "23ae7cc1-b83f-4835-9d5c-1945b62f42af", text: "  こんにちは\nSecond line  " };
const modSource = await readFile(new URL("../hooks/register.js", import.meta.url), "utf8");

function moduleUrl(source) {
  return `data:text/javascript,${encodeURIComponent(source)}`;
}

async function loadRegister(config = {}) {
  const connection = { origin, modKey, proofKey, ...config };
  const connectionSource = Object.entries(connection)
    .map(([name, value]) => `export const ${name} = ${JSON.stringify(value)};`)
    .join("\n");
  const source = modSource.replace('"./connection.js"', JSON.stringify(moduleUrl(connectionSource)));
  return (await import(moduleUrl(source))).register;
}

function signedPoll(url, value) {
  const body = JSON.stringify({ message: value });
  const { searchParams } = new URL(url);
  const signature = createHmac("sha256", Buffer.from(proofKey, "hex"))
    .update(`${searchParams.get("nonce")}\n${searchParams.get("sessionId")}\n${body}`)
    .digest("hex");
  return { status: 200, headers: { "x-remote-code-claude-mod-proof": signature }, text: body };
}

async function startBridge() {
  const bridge = {
    sessionId,
    surfaces: ["desktop"],
    engineVersion: "2.1.331",
    poll: url => signedPoll(url, message),
    submit: input => ({ text: input.text }),
    complete: () => ({ status: 204 }),
    requests: [],
    prompts: [],
    timers: [],
  };
  const hooks = new Map();
  const register = await loadRegister();
  register((name, hook) => hooks.set(name, hook));
  const api = {
    clock: { every: (interval, tick) => {
      const timer = { interval, tick, cancelled: false, cancel() { this.cancelled = true; } };
      bridge.timers.push(timer);
      return timer;
    } },
    session: {
      id: async () => bridge.sessionId,
      surfaces: async () => bridge.surfaces,
      version: async () => ({ base: bridge.engineVersion }),
    },
    http: { fetch: async (url, request) => {
      bridge.requests.push({ url, request });
      return request.method === "POST" ? bridge.complete() : bridge.poll(url);
    } },
    prompt: { submit: async input => {
      bridge.prompts.push(input);
      return bridge.submit(input);
    } },
  };
  bridge.emit = (name, event) => hooks.get(name)(api, event, value => value);
  bridge.emit("session.start", { surface: null });
  bridge.tick = () => bridge.timers.at(-1).tick();
  return bridge;
}

test("submits the original text to the active Desktop chat and acknowledges its claim", async () => {
  const bridge = await startBridge();
  await bridge.tick();
  const [poll, complete] = bridge.requests;
  const pollUrl = new URL(poll.url);
  assert.equal(pollUrl.origin, origin);
  assert.equal(pollUrl.pathname, "/api/claude/mod/poll");
  assert.equal(pollUrl.searchParams.get("sessionId"), sessionId);
  assert.match(pollUrl.searchParams.get("nonce"), /^[0-9a-f]{32}$/);
  assert.equal(poll.request.headers.Authorization, `Bearer ${modKey}`);
  assert.deepEqual(bridge.prompts, [{ text: message.text, asUser: true }]);
  assert.equal(complete.url, `${origin}/api/claude/mod/complete`);
  assert.deepEqual(JSON.parse(complete.request.body), { sessionId, id: message.id, status: "accepted" });
});

test("ignores an altered body and replayed proof without submitting", async () => {
  const bridge = await startBridge();
  let original;
  bridge.poll = url => {
    original = signedPoll(url, message);
    return { ...original, text: JSON.stringify({ message: { ...message, text: "modified" } }) };
  };
  await bridge.tick();
  bridge.poll = () => original;
  await bridge.tick();
  assert.equal(bridge.requests.length, 2);
  assert.notEqual(new URL(bridge.requests[0].url).search, new URL(bridge.requests[1].url).search);
  assert.deepEqual(bridge.prompts, []);
});

test("does not poll a terminal chat, invalid session ID, or unconfigured origin", async () => {
  const bridge = await startBridge();
  bridge.surfaces = ["terminal"];
  await bridge.tick();
  bridge.surfaces = ["desktop"];
  bridge.sessionId = `${sessionId}\n`;
  await bridge.tick();
  assert.deepEqual(bridge.requests, []);
  for (const config of [{ origin: "" }, { origin: "http://localhost:8787" }, { proofKey: modKey }]) {
    const register = await loadRegister(config);
    register(() => assert.fail("unconfigured bridge registered a hook"));
  }
});

test("does not register Desktop engines from before user prompt support", async () => {
  const bridge = await startBridge();
  bridge.engineVersion = "2.1.323";
  await bridge.tick();
  assert.deepEqual(bridge.requests, []);
});

test("drops an old claim across resume and registers the newly opened conversation", async () => {
  const bridge = await startBridge();
  bridge.poll = url => {
    bridge.emit("session.end", { reason: "resume", sessionId });
    return signedPoll(url, message);
  };
  await bridge.tick();
  await bridge.tick();
  assert.equal(bridge.requests.length, 1);
  assert.deepEqual(bridge.prompts, []);

  bridge.sessionId = otherSessionId;
  bridge.poll = url => signedPoll(url, message);
  await bridge.tick();
  assert.equal(bridge.requests.length, 3);
  assert.equal(JSON.parse(bridge.requests[2].request.body).sessionId, otherSessionId);
});

test("allows one in-flight submission and suppresses ACK when the session changes", async () => {
  const bridge = await startBridge();
  const started = Promise.withResolvers();
  const finished = Promise.withResolvers();
  bridge.submit = () => {
    started.resolve();
    return finished.promise;
  };
  const pending = bridge.tick();
  await started.promise;
  await bridge.tick();
  bridge.sessionId = otherSessionId;
  finished.resolve({ text: message.text });
  await pending;
  assert.equal(bridge.requests.length, 1);
  assert.equal(bridge.prompts.length, 1);
});

test("acknowledges an explicit drop and leaves an unexpected failure unconfirmed", async () => {
  const bridge = await startBridge();
  bridge.submit = () => ({ drop: "Declined" });
  await bridge.tick();
  assert.equal(JSON.parse(bridge.requests[1].request.body).status, "rejected");

  bridge.submit = () => { throw new Error("Submit interrupted"); };
  await bridge.tick();
  assert.equal(bridge.requests.length, 3);
  assert.equal(bridge.prompts.length, 2);
});

test("cleans up timers on reload and process exit", async () => {
  const bridge = await startBridge();
  bridge.emit("session.start", { surface: "desktop" });
  bridge.emit("session.end", { reason: "prompt_input_exit", sessionId });
  assert.deepEqual(bridge.timers.map(timer => [timer.interval, timer.cancelled]), [[1500, true], [1500, true]]);
});
