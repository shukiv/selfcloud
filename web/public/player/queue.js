// SPDX-License-Identifier: AGPL-3.0-or-later

const PLAYER_CALL_TIMEOUT_MS = 10_000;

// Calls are serialized, and each failure is reported without poisoning the queue. A timed-out call no longer holds up
// later commands, even if libmedia leaves its promise pending forever.
export function createPlayerCallQueue(onError, timeoutMs = PLAYER_CALL_TIMEOUT_MS) {
  let chain = Promise.resolve();
  return (action) => {
    const call = chain.then(async () => {
      let timer;
      try {
        await Promise.race([
          Promise.resolve().then(action),
          new Promise((_, reject) => {
            timer = setTimeout(() => reject(new Error("player call timed out")), timeoutMs);
          }),
        ]);
      } catch {
        try { onError(); } catch {}
      } finally {
        clearTimeout(timer);
      }
    });
    chain = call;
    return call;
  };
}
