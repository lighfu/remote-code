import { modKey, origin, proofKey } from "./connection.js";

const pollIntervalMs = 1_500;
const maxTextBytes = 200_000;
const nativeId = /^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/;
const proofHeader = "x-remote-code-claude-mod-proof";

function isNativeId(value) {
  return typeof value === "string" && value.length === 36 && nativeId.test(value);
}

function isKey(value) {
  return typeof value === "string" && value.length === 64 && !/[^0-9a-f]/.test(value);
}

function supportsUserPrompts(version) {
  const release = /^(\d+)\.(\d+)\.(\d+)$/.exec(version);
  if (!release) return false;
  const [major, minor, patch] = release.slice(1).map(Number);
  // Claude Code introduced asUser in 2.1.325.
  return major > 2 || (major === 2 && (minor > 1 || (minor === 1 && patch >= 325)));
}

function decodeHex(hex) {
  return Uint8Array.from(hex.match(/../g), byte => Number.parseInt(byte, 16));
}

function newNonce() {
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  return Array.from(bytes, byte => byte.toString(16).padStart(2, "0")).join("");
}

async function verifyProof(key, message, signature) {
  // Claude Code's sandbox provides SHA-256 digest. Construct its HMAC using RFC 2104.
  const blockLength = 64;
  const inner = new Uint8Array(blockLength + message.length);
  const outer = new Uint8Array(blockLength + signature.length);
  for (let index = 0; index < blockLength; index += 1) {
    const byte = key[index] ?? 0;
    inner[index] = byte ^ 0x36;
    outer[index] = byte ^ 0x5c;
  }
  inner.set(message, blockLength);
  outer.set(new Uint8Array(await crypto.subtle.digest("SHA-256", inner)), blockLength);
  const expected = new Uint8Array(await crypto.subtle.digest("SHA-256", outer));
  let difference = 0;
  for (let index = 0; index < signature.length; index += 1) {
    difference |= expected[index] ^ signature[index];
  }
  return difference === 0;
}

export function register(on) {
  const port = /^http:\/\/127\.0\.0\.1:([1-9]\d{0,4})$/.exec(origin)?.[1];
  if (origin !== `http://127.0.0.1:${port}` || !port || Number(port) > 65_535 ||
      !isKey(modKey) || !isKey(proofKey) || modKey === proofKey) {
    return;
  }

  const api = `${origin}/api/claude/mod`;
  const headers = { Authorization: `Bearer ${modKey}` };
  const encoder = new TextEncoder();
  const verificationKey = decodeHex(proofKey);
  let timer;
  let userPromptsSupported;
  let polling = false;
  let conversationRevision = 0;
  let endingSessionId;

  on("session.start", ($, event, next) => {
    timer?.cancel();
    conversationRevision += 1;
    endingSessionId = undefined;
    timer = $.clock.every(pollIntervalMs, async () => {
      if (polling) return;
      polling = true;
      const revision = conversationRevision;
      try {
        if (!(await $.session.surfaces()).includes("desktop")) return;
        userPromptsSupported ??= supportsUserPrompts((await $.session.version()).base);
        if (!userPromptsSupported) return;
        const sessionId = await $.session.id();
        if (revision !== conversationRevision || !isNativeId(sessionId) || sessionId === endingSessionId) return;
        endingSessionId = undefined;

        const nonce = newNonce();
        const response = await $.http.fetch(`${api}/poll?sessionId=${sessionId}&nonce=${nonce}`, { headers });
        const signature = response.headers?.[proofHeader];
        if (response.status !== 200 || !isKey(signature)) return;
        const signedBody = encoder.encode(`${nonce}\n${sessionId}\n${response.text}`);
        if (!(await verifyProof(verificationKey, signedBody, decodeHex(signature)))) return;

        const message = JSON.parse(response.text)?.message;
        if (!message || !isNativeId(message.id) ||
            typeof message.text !== "string" || !message.text.trim() ||
            encoder.encode(message.text).length > maxTextBytes) return;

        if (!(await $.session.surfaces()).includes("desktop")) return;
        if (await $.session.id() !== sessionId || revision !== conversationRevision) return;
        const result = await $.prompt.submit({ text: message.text, asUser: true });
        let status;
        if (typeof result?.drop === "string") status = "rejected";
        else if (typeof result?.text === "string") status = "accepted";
        else return;

        if (await $.session.id() !== sessionId || revision !== conversationRevision) return;
        await $.http.fetch(`${api}/complete`, {
          method: "POST",
          headers: { ...headers, "Content-Type": "application/json" },
          body: JSON.stringify({ sessionId, id: message.id, status }),
        });
      } catch {
        // The broker issues each claim once. Leave ambiguous submissions unconfirmed.
      } finally {
        polling = false;
      }
    });
    return next(event);
  });

  on("session.end", ($, event, next) => {
    conversationRevision += 1;
    endingSessionId = event.sessionId;
    if (event.reason !== "clear" && event.reason !== "resume") {
      timer?.cancel();
      timer = undefined;
    }
    return next(event);
  });
}
