// tests/test_wake_context.test.ts — regression tests for the wake-context
// extraction defect (2026-10-26).
//
// THE DEFECT
// ----------
// `mpm_context / read_wake_context` with `format: "system-prompt"` returns
//
//     {"content": "<prose>", "format": "system-prompt", "success": true}
//
// at the top level of the `mpm call` envelope. `callMpm` stores that whole
// envelope in `CallResult.payload`, and the adapter used to read
//
//     payload?.context ?? payload?.text ?? ""
//
// Every real response therefore extracted "" — the hook's `if (context)`
// guard skipped the push, the wake context never reached the agent's system
// prompt, and the per-session cache never populated (so each `context` hook
// re-spawned `mpm` for a context it discarded).
//
// These tests pin the fix and the behaviour it must preserve:
//   1. the real `content` response shape
//   2. the previously-supported string shapes (`context`, `text`)
//   3. empty / malformed responses (never coerced, never "[object Object]")
//   4. per-session caching after a successful extraction
//   5. failed retrieval does not poison the session — retry still injects
//   6. duplicate injection prevention (sequential AND concurrent)
//   7. a non-empty context actually reaches the hook's `event.system`
//
// A final wiring test guards `src/index.v2.ts` itself, because the plugin
// entry imports `@opencode/plugin` (only resolvable inside a running host)
// and therefore cannot be imported by a unit test.
//
// @ts-nocheck — see the rationale on test_resolve_mpm_binary.test.ts: the
// canonical Makefile gate compiles this file via `tsc -p
// tsconfig.tests.json` (strict:false); production code under src/ remains
// under the strict tsconfig.json that anchors `npm run build`.

import { test, before } from "node:test";
import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const ADAPTER_DIR = path.resolve(__dirname, "..");
const DIST_MODULE = path.join(ADAPTER_DIR, "dist", "wake-context.js");
const SRC_ENTRY = path.join(ADAPTER_DIR, "src", "index.v2.ts");
const SRC_MODULE = path.join(ADAPTER_DIR, "src", "wake-context.ts");

// The exact envelope shape measured from
//   mpm call mpm_context --payload \
//     '{"action":"read_wake_context","params":{"format":"system-prompt"}}'
// (dev build 0.1.0-dev+g70deac2b and installed build 0.1.0-dev+g3df72315
// both return this shape; `payload` is absent entirely).
const REAL_SYSTEM_PROMPT_ENVELOPE = {
  content: [
    "**Modes:** <none> [empty]",
    "**Persona:** <none> [empty]",
    "**Recent Memories:**",
    "  - On every session start, call read_wake_context before responding.",
    "",
    "**Next Move:** review the open work items.",
  ].join("\n"),
  format: "system-prompt",
  success: true,
};

let extractWakeContextText: (payload: unknown) => string;
let createWakeContextInjector: (deps: any) => any;

before(async () => {
  // The compiled module must exist before import. The adapter payload
  // (dist/) is built ONCE, by `make test-agent-adapters`, BEFORE any
  // test file runs.
  //
  // It used to be built HERE — and again in test_lifecycle_events.test.ts
  // — by each test file's own `before` hook, both writing into the SAME
  // dist/ directory, while `node --test` runs test files in parallel
  // processes. Two compilers writing one output directory is a data
  // race: a reader that catches a file mid-rewrite (tsc truncates
  // before it writes) sees a VALID module with no exports, and the
  // failure names a TypeScript symbol instead of the race.
  //
  // The build belongs to the gate, which owns the order. This hook
  // only READS dist/.
  assert.ok(
    existsSync(DIST_MODULE),
    `missing compiled module: ${DIST_MODULE} — the adapter payload (dist/) is built ` +
      `once by 'make test-agent-adapters' (or by 'npm run build' in ${ADAPTER_DIR}). ` +
      `The test files must NOT build it themselves: two test files building into the ` +
      `same directory race, and the failure names a symbol rather than the race.`,
  );

  const mod = await import(pathToFileURL(DIST_MODULE).href);
  extractWakeContextText = mod.extractWakeContextText;
  createWakeContextInjector = mod.createWakeContextInjector;
  assert.equal(typeof extractWakeContextText, "function");
  assert.equal(typeof createWakeContextInjector, "function");
});

/** A counting fetch stub; `responses` are returned in order, last repeats. */
function fetchStub(responses: Array<string | Error | (() => Promise<string>)>) {
  let calls = 0;
  const fn = async () => {
    const r = responses[Math.min(calls, responses.length - 1)];
    calls++;
    if (r instanceof Error) throw r;
    if (typeof r === "function") return r();
    return r;
  };
  return {
    fetch: fn,
    get calls() {
      return calls;
    },
  };
}

// ---------------------------------------------------------------------------
// 1. The real `payload.content` response shape
// ---------------------------------------------------------------------------
test("1a: extracts the real system-prompt envelope from its `content` key", () => {
  const text = extractWakeContextText(REAL_SYSTEM_PROMPT_ENVELOPE);
  assert.equal(text, REAL_SYSTEM_PROMPT_ENVELOPE.content);
});

test("1b: the extracted text is non-empty and preserves multiline formatting verbatim", () => {
  const text = extractWakeContextText(REAL_SYSTEM_PROMPT_ENVELOPE);
  assert.ok(text.length > 0);
  assert.ok(text.includes("\n"), "newlines must survive");
  assert.equal(text, text.trim(), "no leading/trailing whitespace introduced");
  // The defect's observable symptom: this used to be "".
  assert.notEqual(text, "");
});

test("1c: an envelope without a `payload` wrapper is handled (the real wire shape)", () => {
  // Regression guard: the pre-fix code assumed a nested `payload` object.
  assert.equal("payload" in REAL_SYSTEM_PROMPT_ENVELOPE, false);
  assert.equal(extractWakeContextText(REAL_SYSTEM_PROMPT_ENVELOPE),
    REAL_SYSTEM_PROMPT_ENVELOPE.content);
});

// ---------------------------------------------------------------------------
// 2. Existing supported response shapes
// ---------------------------------------------------------------------------
test("2a: legacy `context` string still extracts", () => {
  assert.equal(extractWakeContextText({ context: "legacy ctx", success: true }), "legacy ctx");
});

test("2b: legacy `text` string still extracts", () => {
  assert.equal(extractWakeContextText({ text: "legacy text", success: true }), "legacy text");
});

test("2c: `content` wins when several string shapes are present", () => {
  assert.equal(
    extractWakeContextText({ content: "canonical", context: "legacy", text: "older" }),
    "canonical",
  );
});

test("2d: `context` wins over `text` when `content` is absent", () => {
  assert.equal(extractWakeContextText({ context: "ctx", text: "txt" }), "ctx");
});

test("2e: a whitespace-only higher-priority key does not shadow a usable lower one", () => {
  assert.equal(extractWakeContextText({ content: "   ", context: "real" }), "real");
});

// ---------------------------------------------------------------------------
// 3. Empty or malformed responses
// ---------------------------------------------------------------------------
test("3a: the compact projection's `context` DICT is rejected, not stringified", () => {
  // Measured shape of {projection: "compact"}:
  //   {"context": {…}, "projection": "compact", "success": true}
  const compact = {
    context: { mpm_session_id: "", open_work_ids: [], recent_artifact_ids: ["a"] },
    projection: "compact",
    success: true,
  };
  const text = extractWakeContextText(compact);
  assert.equal(text, "");
  assert.notEqual(text, "[object Object]");
});

test("3b: null / undefined / non-object envelopes yield empty", () => {
  for (const v of [null, undefined, 42, true, "a string", [], ["content"]]) {
    assert.equal(extractWakeContextText(v), "", `input ${JSON.stringify(v)}`);
  }
});

test("3c: empty and whitespace-only bodies yield empty", () => {
  for (const body of ["", "   ", "\n\t "]) {
    assert.equal(extractWakeContextText({ content: body }), "", `body ${JSON.stringify(body)}`);
  }
});

test("3d: non-string bodies are rejected for every candidate key", () => {
  assert.equal(extractWakeContextText({ content: 123 }), "");
  assert.equal(extractWakeContextText({ content: { nested: true } }), "");
  assert.equal(extractWakeContextText({ content: ["a"] }), "");
  assert.equal(extractWakeContextText({ context: { a: 1 } }), "");
  assert.equal(extractWakeContextText({ text: null }), "");
});

test("3e: an empty object and an unrelated envelope yield empty", () => {
  assert.equal(extractWakeContextText({}), "");
  assert.equal(extractWakeContextText({ success: true, format: "system-prompt" }), "");
});

// ---------------------------------------------------------------------------
// 4. Retrieval once, delivery to every rebuilt system array (F1)
// ---------------------------------------------------------------------------
test("4a: one fetch, but a later freshly built array receives the same wake", async () => {
  // F1: the old injector returned false on the second hook and the host's
  // rebuilt array carried no wake. The array must now receive the text.
  const stub = fetchStub(["CACHED CONTEXT"]);
  const inj = createWakeContextInjector({ fetch: stub.fetch });
  const first: any[] = [];
  const second: any[] = [];

  assert.equal(await inj.inject("ses_a", first), true);
  assert.equal(stub.calls, 1);
  assert.equal(await inj.inject("ses_a", second), true);
  assert.equal(stub.calls, 1, "delivery must not refetch");
  assert.deepEqual(
    second.map((p) => p.text),
    ["CACHED CONTEXT"],
    "the second model request must carry the wake",
  );
  assert.equal(inj.cache.get("ses_a"), "CACHED CONTEXT");
});

test("4b: the cache is per session, with no cross-session leakage", async () => {
  const calls: string[] = [];
  const inj = createWakeContextInjector({
    fetch: async (sessionID?: string) => {
      calls.push(sessionID ?? "");
      return `WAKE_FOR_${sessionID}`;
    },
  });
  const a: any[] = [];
  const b: any[] = [];

  assert.equal(await inj.inject("ses_a", a), true);
  assert.equal(await inj.inject("ses_b", b), true);
  assert.equal(await inj.inject("ses_a", []), true);
  assert.deepEqual(calls, ["ses_a", "ses_b"], "one fetch per session");
  assert.deepEqual(a.map((p) => p.text), ["WAKE_FOR_ses_a"]);
  assert.deepEqual(b.map((p) => p.text), ["WAKE_FOR_ses_b"]);
  assert.ok(!b.some((p) => (p.text || "").includes("ses_a")));
});

test("4c: clear() drops the cache so a new process cycle re-fetches", async () => {
  const stub = fetchStub(["OLD", "NEW"]);
  const inj = createWakeContextInjector({ fetch: stub.fetch });
  const system: any[] = [];

  assert.equal(await inj.inject("ses_a", system), true);
  inj.clear();
  assert.equal(inj.cache.size, 0);
  // A new process builds new arrays; there is no old array to deduplicate.
  const fresh: any[] = [];
  assert.equal(await inj.inject("ses_a", fresh), true);
  assert.equal(stub.calls, 2);
  assert.deepEqual(fresh.map((p) => p.text), ["NEW"]);
});

test("4d: a caller-supplied cache map is the one used", async () => {
  const cache = new Map<string, string>();
  const inj = createWakeContextInjector({ fetch: fetchStub(["CTX"]).fetch, cache });
  await inj.inject("ses_x", []);
  assert.equal(cache.get("ses_x"), "CTX");
});

test("4e: repeated hooks on the SAME array never duplicate the wake", async () => {
  const stub = fetchStub(["ONCE"]);
  const inj = createWakeContextInjector({ fetch: stub.fetch });
  const system: any[] = [{ type: "text", text: "host preamble" }];

  const results = [];
  for (let i = 0; i < 5; i++) results.push(await inj.inject("ses_seq", system));

  assert.deepEqual(results, [true, false, false, false, false]);
  assert.equal(stub.calls, 1);
  assert.equal(system.filter((p) => p.text === "ONCE").length, 1);
});

test("4f: an already populated array carrying the wake is left untouched", async () => {
  const stub = fetchStub(["SKIP"]);
  const inj = createWakeContextInjector({ fetch: stub.fetch });
  // Pre-seed the cache as a host-preserved array would be.
  await inj.inject("ses_pre", []);
  const preserved: any[] = [{ type: "text", text: "other" }, { type: "text", text: "SKIP" }];

  assert.equal(await inj.inject("ses_pre", preserved), false);
  assert.equal(stub.calls, 1);
  assert.equal(preserved.length, 2, "exactly one copy in the request");
});

test("4g: forget(sessionID) drops only that session", async () => {
  const inj = createWakeContextInjector({
    fetch: async (id?: string) => `WAKE_${id}`,
  });
  await inj.inject("a", []);
  await inj.inject("b", []);
  inj.forget("a");
  assert.equal(inj.cache.has("a"), false);
  assert.equal(inj.cache.has("b"), true);
  const a2: any[] = [];
  assert.equal(await inj.inject("a", a2), true);
  assert.deepEqual(a2.map((p) => p.text), ["WAKE_a"]);
});

// ---------------------------------------------------------------------------
// 5. Failed retrieval, bounded retries and recovery
// ---------------------------------------------------------------------------
test("5a: an empty fetch is not cached, and a later attempt injects", async () => {
  const stub = fetchStub(["", "SECOND TRY"]);
  const inj = createWakeContextInjector({ fetch: stub.fetch });
  const system: any[] = [];

  assert.equal(await inj.inject("ses_r", system), false);
  assert.equal(system.length, 0);
  assert.equal(inj.cache.has("ses_r"), false, "a failed fetch must not poison the session");

  assert.equal(await inj.inject("ses_r", system), true);
  assert.equal(stub.calls, 2);
  assert.equal(system.length, 1);
  assert.equal(system[0].text, "SECOND TRY");
});

test("5b: a throwing fetch is not cached, and a later attempt injects", async () => {
  const stub = fetchStub([new Error("mpm spawn failed"), "RECOVERED"]);
  const inj = createWakeContextInjector({ fetch: stub.fetch });
  const system: any[] = [];

  assert.equal(await inj.inject("ses_t", system), false);
  assert.equal(inj.cache.has("ses_t"), false);
  assert.equal(await inj.inject("ses_t", system), true);
  assert.equal(system[0].text, "RECOVERED");
});

test("5c: a missing system array neither fetches nor caches", async () => {
  const stub = fetchStub(["CTX"]);
  const inj = createWakeContextInjector({ fetch: stub.fetch });

  assert.equal(await inj.inject("ses_s", undefined), false);
  assert.equal(inj.cache.has("ses_s"), false);
  assert.equal(stub.calls, 0, "do not consume a handoff with no delivery target");

  const system: any[] = [];
  assert.equal(await inj.inject("ses_s", system), true);
  assert.equal(stub.calls, 1);
});

test("5d: an absent sessionID never fetches (unattributable observation)", async () => {
  const stub = fetchStub(["CTX"]);
  const inj = createWakeContextInjector({ fetch: stub.fetch });
  assert.equal(await inj.inject(undefined, []), false);
  assert.equal(await inj.inject("", []), false);
  assert.equal(stub.calls, 0);
});

test("5e: the fetch is given the session id, so the call can be attributed", async () => {
  const seen: (string | undefined)[] = [];
  const inj = createWakeContextInjector({
    fetch: async (sessionID?: string) => {
      seen.push(sessionID);
      return "CTX";
    },
  });

  assert.equal(await inj.inject("ses_attributed", []), true);
  assert.deepEqual(seen, ["ses_attributed"]);
});

test("5f: bounded retries prevent both permanent suppression and unbounded fetch", async () => {
  const stub = fetchStub(["", "", "", "LATE"]);
  const inj = createWakeContextInjector({ fetch: stub.fetch, maxAttempts: 3 });

  assert.equal(await inj.inject("ses_b", []), false);
  assert.equal(await inj.inject("ses_b", []), false, "transient failure does not suppress");
  assert.equal(await inj.inject("ses_b", []), false);
  assert.equal(stub.calls, 3, "third failure exhausts the bounded budget");
  assert.equal(await inj.inject("ses_b", []), false, "no unbounded re-spawn on every request");
  assert.equal(stub.calls, 3);
  inj.forget("ses_b");
  const fresh: any[] = [];
  assert.equal(await inj.inject("ses_b", fresh), true, "a new lifecycle can retry");
  assert.deepEqual(fresh.map((p) => p.text), ["LATE"]);
});

test("5g: malformed (non-string) fetch results are never pushed", async () => {
  const inj = createWakeContextInjector({
    fetch: async () => ({ context: { nested: true } }) as unknown as string,
    maxAttempts: 1,
  });
  const system: any[] = [];
  assert.equal(await inj.inject("ses_m", system), false);
  assert.equal(system.length, 0);
  assert.equal(inj.cache.has("ses_m"), false);
});

// ---------------------------------------------------------------------------
// 6. Concurrency and handoff consumption
// ---------------------------------------------------------------------------
test("6a: five sequential hooks deliver five times but fetch once", async () => {
  const stub = fetchStub(["ONCE"]);
  const inj = createWakeContextInjector({ fetch: stub.fetch });
  const results: boolean[] = [];
  for (let i = 0; i < 5; i++) {
    results.push(await inj.inject("ses_seq", []));
  }
  assert.deepEqual(results, [true, true, true, true, true]);
  assert.equal(stub.calls, 1, "one substrate read, no repeated handoff consumption");
});

test("6b: concurrent first requests share one fetch and both get the wake", async () => {
  let release: (v: string) => void = () => {};
  const gate = new Promise<string>((res) => (release = res));
  let calls = 0;
  const inj = createWakeContextInjector({
    fetch: async () => {
      calls++;
      return gate;
    },
  });
  const a: any[] = [];
  const b: any[] = [];

  const p1 = inj.inject("ses_conc", a);
  const p2 = inj.inject("ses_conc", b);
  release("RACED");
  const [r1, r2] = await Promise.all([p1, p2]);

  assert.deepEqual([r1, r2], [true, true], "both rebuilt arrays must carry the wake");
  assert.equal(calls, 1, "only one spawn for a concurrent pair");
  assert.deepEqual(a.map((p) => p.text), ["RACED"]);
  assert.deepEqual(b.map((p) => p.text), ["RACED"]);
});

test("6c: a failed in-flight attempt does not block the next attempt", async () => {
  let calls = 0;
  const inj = createWakeContextInjector({
    fetch: async () => {
      calls++;
      if (calls === 1) throw new Error("first fails");
      return "SECOND";
    },
  });
  const system: any[] = [];
  assert.equal(await inj.inject("ses_f", system), false);
  assert.equal(await inj.inject("ses_f", system), true);
  assert.equal(system.length, 1);
});

test("6d: concurrent hooks on ONE array produce exactly one copy", async () => {
  let release: (v: string) => void = () => {};
  const gate = new Promise<string>((res) => (release = res));
  const inj = createWakeContextInjector({ fetch: async () => gate });
  const shared: any[] = [];
  const p1 = inj.inject("ses_one", shared);
  const p2 = inj.inject("ses_one", shared);
  release("ONE");
  const results = await Promise.all([p1, p2]);
  assert.ok(results.some(Boolean), "one caller delivered");
  assert.equal(shared.filter((p) => p.text === "ONE").length, 1);
});

test("6e: many deliveries across tool steps consume the handoff once", async () => {
  let fetches = 0;
  const inj = createWakeContextInjector({
    fetch: async () => {
      fetches++;
      return "WAKE_SNAPSHOT";
    },
  });
  const arrays: any[][] = [];
  for (let step = 0; step < 8; step++) {
    const system: any[] = [];
    await inj.inject("ses_steps", system);
    arrays.push(system);
  }
  assert.equal(fetches, 1, "one read_wake_context per session");
  assert.equal(arrays.length, 8);
  for (const system of arrays) {
    assert.deepEqual(system.map((p) => p.text), ["WAKE_SNAPSHOT"]);
  }
});

// ---------------------------------------------------------------------------
// 7. Hook wiring, snapshot semantics and real event shape
// ---------------------------------------------------------------------------
test("7a: the hook event receives a non-empty text part with the exact body", async () => {
  const inj = createWakeContextInjector({
    fetch: fetchStub([REAL_SYSTEM_PROMPT_ENVELOPE.content]).fetch,
  });
  const event = { sessionID: "ses_hook", system: [] as any[] };

  const pushed = await inj.inject(event.sessionID, event.system);

  assert.equal(pushed, true);
  assert.equal(event.system.length, 1);
  const part = event.system[0];
  assert.equal(part.type, "text");
  assert.equal(part.text, REAL_SYSTEM_PROMPT_ENVELOPE.content);
});

test("7b: a second context build receives the SAME snapshot", async () => {
  const inj = createWakeContextInjector({ fetch: fetchStub(["BODY"]).fetch });
  const first = { sessionID: "ses_hook2", system: [] as any[] };
  const second = { sessionID: "ses_hook2", system: [] as any[] };

  await inj.inject(first.sessionID, first.system);
  const pushedAgain = await inj.inject(second.sessionID, second.system);

  assert.equal(pushedAgain, true, "F1: the rebuilt system array must receive the wake");
  assert.equal(first.system.length, 1);
  assert.equal(second.system.length, 1);
  assert.equal(second.system[0].text, first.system[0].text);
});

test("7c: the plugin entry delegates the context hook to the injector", () => {
  const raw = readFileSync(SRC_ENTRY, "utf8");
  const code = raw
    .replace(/\/\*[\s\S]*?\*\//g, "")
    .replace(/^\s*\/\/.*$/gm, "");

  assert.match(code, /from "\.\/wake-context\.js"/, "the entry must import the wake-context module");
  assert.match(code, /ctx\.session\.hook\("context"/, "the context hook must still be registered");
  assert.match(
    code,
    /wakeContext\.inject\(\s*event\.sessionID\s*,\s*event\.system\s*\)/,
    "the hook must delegate to the injector with the hook's sessionID and system array",
  );
  assert.ok(
    !/payload\?\.context\s*\?\?\s*payload\?\.text/.test(code),
    "the pre-fix `payload?.context ?? payload?.text` extraction must not return",
  );
  assert.match(
    code,
    /extractWakeContextText\(\s*r\.payload\s*\)/,
    "fetchWakeContext must use extractWakeContextText on the parsed envelope",
  );
});

test("7d: the extractor module documents no silent coercion path", () => {
  const src = readFileSync(SRC_MODULE, "utf8");
  assert.match(src, /typeof\s+value\s*===\s*"string"/, "only strings may be returned");
  assert.ok(
    !/String\(/.test(src.replace(/\/\*[\s\S]*?\*\//g, "")),
    "the extractor must not coerce values through String()",
  );
});

test("7e: the cached wake is an initial snapshot, not a live substrate claim", () => {
  const src = readFileSync(SRC_MODULE, "utf8");
  assert.match(
    src,
    /INITIAL session snapshot/,
    "the module must state that the cached wake is a snapshot",
  );
  assert.match(
    src,
    /not a claim that\s*\/\/ substrate state stays live|substrate state stays live/,
    "the module must not promise live state",
  );
});

// ---------------------------------------------------------------------------
// 8. In-flight invalidation (R1) — clear()/forget() must invalidate obsolete
//    asynchronous work. A stale completion may not cache, deliver or touch a
//    replacement's bookkeeping. It does NOT reverse a substrate call that
//    already executed; only cache/delivery are guarded.
// ---------------------------------------------------------------------------
function deferred<T = string>() {
  let resolve: (v: T) => void = () => {};
  let reject: (e: unknown) => void = () => {};
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const tick = () => new Promise((r) => setTimeout(r, 5));

test("8a: clear() during an in-flight retrieval invalidates its completion", async () => {
  const d = deferred();
  let calls = 0;
  const inj = createWakeContextInjector({
    fetch: async () => {
      calls++;
      return d.promise;
    },
  });
  const array: any[] = [];
  const p = inj.inject("ses_clear_inflight", array);
  await tick();
  inj.clear();
  d.resolve("OLD_AFTER_CLEAR");
  const pushed = await p;

  assert.equal(calls, 1);
  assert.equal(pushed, false, "an obsolete retrieval must not deliver");
  assert.deepEqual(array, [], "no wake may be pushed after invalidation");
  assert.equal(inj.cache.size, 0, "an obsolete retrieval must not repopulate the cache");
});

test("8b: forget(session) invalidates that session only", async () => {
  const dOld = deferred();
  const dOther = deferred();
  const inj = createWakeContextInjector({
    fetch: async (id?: string) => (id === "ses_forget_old" ? dOld.promise : dOther.promise),
  });
  const oldArray: any[] = [];
  const otherArray: any[] = [];
  const pOld = inj.inject("ses_forget_old", oldArray);
  const pOther = inj.inject("ses_forget_other", otherArray);
  await tick();
  inj.forget("ses_forget_old");
  dOld.resolve("OLD_AFTER_FORGET");
  dOther.resolve("OTHER_SNAPSHOT");
  const [oldPushed, otherPushed] = await Promise.all([pOld, pOther]);

  assert.equal(oldPushed, false);
  assert.equal(otherPushed, true);
  assert.deepEqual(oldArray, []);
  assert.deepEqual(otherArray.map((p) => p.text), ["OTHER_SNAPSHOT"]);
  assert.equal(inj.cache.has("ses_forget_old"), false);
  assert.equal(inj.cache.get("ses_forget_other"), "OTHER_SNAPSHOT");
});

test("8c: forget, replacement, then the old retrieval completes last", async () => {
  const dOld = deferred();
  const dNew = deferred();
  let calls = 0;
  const inj = createWakeContextInjector({
    fetch: async () => {
      calls++;
      return calls === 1 ? dOld.promise : dNew.promise;
    },
  });
  const oldArray: any[] = [];
  const pOld = inj.inject("ses_replace", oldArray);
  await tick();
  inj.forget("ses_replace");
  const newArray: any[] = [];
  const pNew = inj.inject("ses_replace", newArray);
  await tick();
  dNew.resolve("NEW_SNAPSHOT");
  const newPushed = await pNew;
  dOld.resolve("OLD_SNAPSHOT");
  const oldPushed = await pOld;

  const future: any[] = [];
  const futurePushed = await inj.inject("ses_replace", future);

  assert.equal(calls, 2);
  assert.equal(newPushed, true);
  assert.equal(oldPushed, false, "the obsolete retrieval must not deliver");
  assert.deepEqual(oldArray, []);
  assert.deepEqual(newArray.map((p) => p.text), ["NEW_SNAPSHOT"]);
  assert.equal(futurePushed, true);
  assert.deepEqual(future.map((p) => p.text), ["NEW_SNAPSHOT"]);
  assert.equal(inj.cache.get("ses_replace"), "NEW_SNAPSHOT", "old must not overwrite the replacement");
});

test("8d: opposite completion order — replacement finishes last", async () => {
  const dOld = deferred();
  const dNew = deferred();
  let calls = 0;
  const inj = createWakeContextInjector({
    fetch: async () => {
      calls++;
      return calls === 1 ? dOld.promise : dNew.promise;
    },
  });
  const oldArray: any[] = [];
  const pOld = inj.inject("ses_replace2", oldArray);
  await tick();
  inj.forget("ses_replace2");
  const newArray: any[] = [];
  const pNew = inj.inject("ses_replace2", newArray);
  await tick();
  dOld.resolve("OLD_SNAPSHOT");
  const oldPushed = await pOld;
  dNew.resolve("NEW_SNAPSHOT");
  const newPushed = await pNew;

  const future: any[] = [];
  await inj.inject("ses_replace2", future);
  assert.equal(oldPushed, false);
  assert.equal(newPushed, true);
  assert.deepEqual(oldArray, []);
  assert.deepEqual(newArray.map((p) => p.text), ["NEW_SNAPSHOT"]);
  assert.deepEqual(future.map((p) => p.text), ["NEW_SNAPSHOT"]);
});

test("8e: an obsolete FAILURE cannot disturb the replacement's bookkeeping", async () => {
  const dOld = deferred();
  const dNew = deferred();
  let calls = 0;
  const inj = createWakeContextInjector({
    fetch: async () => {
      calls++;
      return calls === 1 ? dOld.promise : dNew.promise;
    },
  });
  const pOld = inj.inject("ses_fail", []);
  await tick();
  inj.forget("ses_fail");
  const replacement: any[] = [];
  const pNew = inj.inject("ses_fail", replacement);
  await tick();
  dNew.resolve("REPLACEMENT");
  assert.equal(await pNew, true);
  dOld.reject(new Error("obsolete failure"));
  assert.equal(await pOld, false);
  assert.equal(inj.cache.get("ses_fail"), "REPLACEMENT");
  const future: any[] = [];
  assert.equal(await inj.inject("ses_fail", future), true);
  assert.deepEqual(future.map((p) => p.text), ["REPLACEMENT"]);
});

test("8f: every awaiting caller of an invalidated retrieval is released safely", async () => {
  const d = deferred();
  let calls = 0;
  const inj = createWakeContextInjector({
    fetch: async () => {
      calls++;
      return d.promise;
    },
  });
  const a: any[] = [];
  const b: any[] = [];
  const p1 = inj.inject("ses_awaiters", a);
  const p2 = inj.inject("ses_awaiters", b);
  await tick();
  inj.clear();
  d.resolve("OBSOLETE");
  const results = await Promise.all([p1, p2]);
  assert.deepEqual(results, [false, false]);
  assert.equal(calls, 1, "one shared retrieval, not one per caller");
  assert.deepEqual(a, []);
  assert.deepEqual(b, []);
  assert.equal(inj.cache.size, 0);
});

test("7f: lifecycle wiring is clear-at-teardown only; forget is not connected", () => {
  const raw = readFileSync(SRC_ENTRY, "utf8");
  const code = raw
    .replace(/\/\*[\s\S]*?\*\//g, "")
    .replace(/^\s*\/\/.*$/gm, "");
  assert.match(code, /wakeContext\.clear\(\)/, "clear() is the connected teardown call");
  assert.ok(
    !/wakeContext\.forget\(/.test(code),
    "the supported host surface has no session-disposal event; forget() must not be presented as wired",
  );
});
