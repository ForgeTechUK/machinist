import { describe, it } from "node:test";
import assert from "node:assert/strict";
import { batchItems, batchLine, canOK, queueSummary, took } from "./merge-queue.js";

describe("merge queue page", () => {
  it("says what is in CI", () => {
    const now = Date.parse("2026-12-08T20:30:00Z");
    assert.equal(batchLine(null, now), "Nothing in CI.");
    assert.equal(batchLine({ n: 7, prs: [1, 3], started: "2026-12-08T20:00:00Z" }, now), "in CI for 30 min, carrying 2 pull requests.");
  });
  it("shows the batch's pull requests as cards", () => {
    assert.deepEqual(batchItems({ prs: [1, 3], items: [{ n: 1, title: "a" }, { n: 3, title: "b" }] }).map(i => i.n), [1, 3]);
    assert.deepEqual(batchItems({ prs: [4] }), [{ n: 4, title: "" }]);
    assert.deepEqual(batchItems(null), []);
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
