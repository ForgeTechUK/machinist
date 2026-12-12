import assert from "node:assert/strict";
import test from "node:test";
import { everyLine, reportFailure, reportLine, reportSrc } from "./reports.js";

const now = Date.parse("2026-12-12T19:00:00Z");

test("a report says when it was built and how often", () => {
  assert.equal(reportLine({ updated_at: "2026-12-12T18:55:00Z", every_seconds: 1200 }, now), "Updated 5m ago, rebuilt every 20 minutes.");
  assert.equal(reportLine({ running: true, ready: true, every_seconds: 3600 }, now), "Rebuilding now, rebuilt every 1 hour.");
  assert.equal(reportLine({ running: true, ready: false, every_seconds: 60 }, now), "Building for the first time, rebuilt every 1 minute.");
  assert.equal(reportLine({ every_seconds: 7200 }, now), "Not built yet, rebuilt every 2 hours.");
  assert.equal(everyLine(0), "");
  assert.equal(reportLine({ updated_at: "2026-12-12T18:55:00Z", every_seconds: 1200, after_merge: true }, now), "Updated 5m ago, rebuilt after each merge and every 20 minutes.");
  assert.equal(reportLine({ updated_at: "2026-12-12T18:55:00Z", every_seconds: 1200, after_merge: true, queued_for: "2026-12-12T19:01:30Z" }, now), "Updated 5m ago, rebuilt after each merge and every 20 minutes. A batch merged: rebuilding in 2 minutes.");
  assert.equal(reportLine({ updated_at: "2026-12-12T18:55:00Z", every_seconds: 1200, queued_for: "2026-12-12T19:00:10Z" }, now), "Updated 5m ago, rebuilt every 20 minutes. A batch merged: rebuilding shortly.");
});

test("a failed build says why in one line and that the last good page stays", () => {
  assert.equal(reportFailure({ ok: true }), "");
  assert.equal(reportFailure({ ok: false, error: "x", running: true }), "");
  assert.match(reportFailure({ ok: false, ready: true, error: "exit status 1\nGitHub said no" }), /^The last build failed: exit status 1 Showing the last good one\.$/);
  assert.match(reportFailure({ ok: false, ready: false, error: "\nno token" }), /failed: no token$/);
});

test("the frame reloads only when a new build lands", () => {
  assert.equal(reportSrc({ name: "build-map" }), "/reports/build-map/");
  assert.equal(reportSrc({ name: "build-map", updated_at: "2026-12-12T18:55:00Z" }), "/reports/build-map/?v=2026-12-12T18%3A55%3A00Z");
});
