// src/wake-context.ts — wake-context extraction and per-session delivery.
//
// WHY THIS MODULE EXISTS
// ----------------------
// `mpm_context / read_wake_context` with `format: "system-prompt"` returns
//
//     {"content": "<prose>", "format": "system-prompt", "success": true}
//
// at the TOP LEVEL of the `mpm call` envelope — there is no `payload`
// wrapper and no `context`/`text` key. The adapter's `callMpm` stores the
// whole parsed envelope in `CallResult.payload`, so the extraction used to
//
//     payload?.context ?? payload?.text ?? ""
//
// which yields "" for every real response. The hook then skipped the push
// (`if (context)`), the per-session cache never populated, and every
// subsequent `context` hook re-spawned `mpm` to fetch a context it
// discarded.
//
// The projection variants remain supported and must stay that way:
//
//   default projection        -> a flat wake-context object (no string body)
//   {projection: "compact"}   -> {"context": {…object…}, "projection": …}
//   {format: "system-prompt"} -> {"content": "<string>"}     <- canonical
//
// `context` in the compact projection is a DICT. Coercing it would push
// "[object Object]" into the system prompt, so extraction only ever returns
// a string, and only when the value really is one.
//
// RETRIEVAL IS NOT DELIVERY (Agent Readiness 001, F1)
// ---------------------------------------------------
// `ctx.session.hook("context")` runs for EVERY model request, and OpenCode
// rebuilds the model-facing system array for later requests (after a tool
// result, on a second turn, on a resumed turn in the same process). The
// previous injector marked the session "done" after the first successful
// push and returned early on every later hook. The host then built a fresh
// system array with no wake in it.
//
// This injector keeps TWO separate facts:
//
//   * one validated wake TEXT is retrieved per session (so the substrate
//     snapshot and its handoff consumption happen once);
//   * that text is DELIVERED into every applicable system array the host
//     builds, exactly once per array.
//
// The cached text is an INITIAL session snapshot. It is not a claim that
// substrate state stays live; agents still retrieve current information
// through the existing tools.

/** A part appended to the host's system prompt for the current build. */
export interface SystemPromptPart {
  type: string;
  text: string;
  [key: string]: unknown;
}

/**
 * Ordered candidate keys for the wake-context body, most-canonical first.
 *
 * `content` is what `format: "system-prompt"` actually returns and is the
 * only shape the current substrate emits. `context` and `text` are the
 * legacy/alternate string shapes the adapter has always accepted, and are
 * kept so a substrate-side rename does not silently blank the injection
 * again.
 */
export const WAKE_CONTEXT_TEXT_KEYS = ["content", "context", "text"] as const;

/**
 * Extract the wake-context body from a parsed `mpm call` envelope.
 *
 * Returns `""` — never a non-string coercion — when:
 *   * the envelope is null / not an object,
 *   * none of the candidate keys holds a string, or
 *   * the only candidate is empty or whitespace-only.
 *
 * The returned string is the value verbatim (no trimming), so formatting in
 * the substrate's prose survives.
 */
export function extractWakeContextText(payload: unknown): string {
  if (payload === null || typeof payload !== "object" || Array.isArray(payload)) {
    return "";
  }
  const envelope = payload as Record<string, unknown>;
  for (const key of WAKE_CONTEXT_TEXT_KEYS) {
    const value = envelope[key];
    if (typeof value === "string" && value.trim() !== "") {
      return value;
    }
  }
  return "";
}

/** Bounded retries per session: a transient failure recovers, a permanent
 *  substrate outage does not spawn a process on every model request. */
export const DEFAULT_WAKE_MAX_ATTEMPTS = 3;

export interface WakeContextInjectorDeps {
  /**
   * Performs the substrate call and returns the extracted text. Returning
   * `""` or throwing means "this attempt produced nothing" — the session is
   * NOT cached, so a later hook can retry (up to `maxAttempts`).
   *
   * The session id is passed in so the call can be ATTRIBUTED: the wake
   * fetch is a real MPM tool call, and a row with a null
   * framework_session_id cannot be tied to any conversation.
   */
  fetch: (sessionID?: string) => Promise<string>;
  /** Injectable for tests; defaults to a fresh Map. */
  cache?: Map<string, string>;
  /** Failed retrieval attempts before this session degrades. Default 3. */
  maxAttempts?: number;
}

export interface WakeContextInjector {
  /** sessionID -> validated wake text. Populated only after a successful fetch. */
  readonly cache: Map<string, string>;
  /** sessionID -> failed retrieval attempts. Exposed for gate assertions. */
  readonly attempts: ReadonlyMap<string, number>;
  /**
   * Ensure this session's wake text is present in `system`.
   *
   * Fetch at most once per session (concurrent callers share the in-flight
   * retrieval), then push the cached text into THIS array if it is not
   * already there.
   *
   * Returns `true` exactly when this call pushed a part — not when the
   * array already carried it, and not when retrieval failed. Callers must
   * measure fetch counts separately from delivery counts.
   *
   * Rules, in order:
   *   1. no sessionID                 -> no fetch, no push (unattributable)
   *   2. no system array              -> no fetch, no push (no target)
   *   3. cached text                  -> no fetch, push into this array
   *   4. attempt budget exhausted     -> no fetch, no push (degraded)
   *   5. fetch running for this session -> await it, then push (deduped)
   *   6. empty/throwing fetch         -> no push, budget consumed, retry later
   *   7. non-empty fetch              -> cache + push once into each array
   */
  inject(sessionID: string | undefined, system: unknown): Promise<boolean>;
  /**
   * Drops the cache and ALL bookkeeping (plugin teardown). Outstanding
   * retrievals from before this call are invalidated: their completions can
   * neither repopulate the cache nor deliver wake.
   */
  clear(): void;
  /**
   * Drops one session's state and invalidates its outstanding retrieval.
   *
   * This is an exported helper for a future host session-disposal event.
   * The supported OpenCode V2 surface exposes no such event, and the plugin
   * does not call it; clear() is the only connected lifecycle call.
   */
  forget(sessionID: string): void;
}

/** Push `text` into a freshly built OR already-populated system array.
 *  Returns false when the array already contains exactly one copy. */
function deliver(system: unknown, text: string): boolean {
  if (!Array.isArray(system)) {
    return false;
  }
  const parts = system as SystemPromptPart[];
  for (const part of parts) {
    if (part && typeof part.text === "string" && part.text === text) {
      return false;
    }
  }
  parts.push({ type: "text", text });
  return true;
}

export function createWakeContextInjector(
  deps: WakeContextInjectorDeps,
): WakeContextInjector {
  const cache = deps.cache ?? new Map<string, string>();
  const attempts = new Map<string, number>();
  const inFlight = new Map<string, Promise<string>>();
  const maxAttempts = Math.max(1, deps.maxAttempts ?? DEFAULT_WAKE_MAX_ATTEMPTS);

  // Invalidation guard. Every retrieval captures a token; clear() bumps the
  // global epoch and forget() bumps the session epoch. A completion whose
  // token is stale may not cache, deliver, or touch newer bookkeeping.
  // Without this, a retrieval that outlives clear()/forget() repopulated the
  // cache and delivered an obsolete snapshot over a replacement.
  let globalEpoch = 0;
  const sessionEpoch = new Map<string, number>();

  const epochToken = (sessionID: string): string =>
    `${globalEpoch}:${sessionEpoch.get(sessionID) ?? 0}`;

  const isCurrent = (sessionID: string, token: string): boolean =>
    epochToken(sessionID) === token;

  /** One retrieval per session; concurrent callers await the same promise. */
  const retrieve = async (sessionID: string, token: string): Promise<string> => {
    const existing = inFlight.get(sessionID);
    if (existing) {
      return existing;
    }
    attempts.set(sessionID, (attempts.get(sessionID) ?? 0) + 1);
    const pending = (async () => {
      try {
        const text = await deps.fetch(sessionID);
        if (typeof text !== "string" || text.trim() === "") {
          return "";
        }
        if (!isCurrent(sessionID, token)) {
          // Invalidated while the substrate call was outstanding. The call
          // itself may already have consumed a handoff; this guard controls
          // cache/delivery only, it cannot reverse that execution.
          return "";
        }
        cache.set(sessionID, text);
        return text;
      } catch {
        // A thrown fetch is a failed attempt, not a permanent verdict.
      }
      return "";
    })();
    inFlight.set(sessionID, pending);
    try {
      return await pending;
    } finally {
      // A stale completion must not delete a replacement's bookkeeping.
      if (inFlight.get(sessionID) === pending) {
        inFlight.delete(sessionID);
      }
    }
  };

  return {
    cache,
    attempts,

    async inject(sessionID: string | undefined, system: unknown): Promise<boolean> {
      if (!sessionID) {
        return false;
      }
      if (!Array.isArray(system)) {
        // No target to deliver into. Do not consume a handoff by fetching.
        return false;
      }
      const cached = cache.get(sessionID);
      if (cached) {
        return deliver(system, cached);
      }
      if (!inFlight.has(sessionID) && (attempts.get(sessionID) ?? 0) >= maxAttempts) {
        return false;
      }
      const token = epochToken(sessionID);
      const text = await retrieve(sessionID, token);
      // Re-check after the await: forget()/clear() may have invalidated this
      // caller between the retrieval committing and this continuation.
      if (!text || !isCurrent(sessionID, token)) {
        return false;
      }
      return deliver(system, text);
    },

    clear(): void {
      globalEpoch += 1;
      sessionEpoch.clear();
      cache.clear();
      attempts.clear();
      inFlight.clear();
    },

    forget(sessionID: string): void {
      sessionEpoch.set(sessionID, (sessionEpoch.get(sessionID) ?? 0) + 1);
      cache.delete(sessionID);
      attempts.delete(sessionID);
      inFlight.delete(sessionID);
    },
  };
}
