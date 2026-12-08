import { describe, it } from "node:test";
import assert from "node:assert/strict";
import { batchLine, canOK, queueSummary, took } from "./merge-queue.js";

describe("merge queue page", () => {
  it("says what is in CI", () => {
    const now = Date.parse("2026-12-08T20:30:00Z");
    assert.equal(batchLine(null, now), "Nothing in CI.");
    assert.equal(batchLine({ n: 7, prs: [1, 3], started: "2026-12-08T20:00:00Z" }, now), "Batch 7 is in CI with #1, #3, for 30 min.");
  });
  it("offers Martyn's ok only where it would count", () => {
    assert.equal(canOK({ head: "a".repeat(40), needs_ok: ["docs/security/x.md"] }), true);
    assert.equal(canOK({ head: "a".repeat(40) }), false);
    assert.equal(canOK({ needs_ok: ["x"] }), false);
  });
  it("gives how long a batch took", () => {
    assert.equal(took({ started: "2026-12-08T18:00:00Z", ended: "2026-12-08T19:25:00Z" }), "1 h 25 min");
    assert.equal(took({ started: "2026-12-08T18:00:00Z", ended: "2026-12-08T18:20:00Z" }), "20 min");
  });
  it("sums up the queue", () => {
    assert.equal(queueSummary({ next: [{}], held: [{}, {}], history: [{ outcome: "merged" }, { outcome: "red" }] }), "1 waiting, 2 held back, 1 of the last 2 batches merged");
  });
});
