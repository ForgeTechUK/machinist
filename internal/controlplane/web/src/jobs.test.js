import assert from "node:assert/strict";
import test from "node:test";
import { failedColumn, jobAsk, decisionLabel, boardColumns, isSentBack, queueAsk, queueOk, parkedOn, matchesQuick, whyNeedsYou, prColumn, queueLabel, capMeter, dispatchStopped, backlogLink, backlogOf, lastDispatch, runningByHarness, creditOf, boardDoneLimit, boardOf, doneHideAfter, showsBacklog, failureReason, filterJobs, formatDuration, isFinished, isWaitingForCI, linkParts, listPageSize, jobState, mergeGate, mergeGateDecision, mergeGateRisk, newestFirst, noPullRequest, orderSources, paginationOf, prChip, prLink, prState, prSummary, quickCounts, runningJobs, runningTickets, sourceLabel, issueRef, sourceLink, sourceLinkText, sourcesOf, stateLabels, ticketsPath } from "./jobs.js";

test("ticket states read as the UI's job states, keeping waiting and pr_ready distinct from done", () => {
  assert.equal(jobState({ state: "working" }), "queued");
  assert.equal(jobState({ state: "working" }, true), "running");
  assert.equal(jobState({ state: "waiting" }), "waiting");
  assert.equal(jobState({ state: "waiting" }, true), "waiting");
  assert.equal(jobState({ state: "pr_ready" }), "needs_you");
  assert.equal(jobState({ state: "pr_ready", shipping: '{"since":"2026-11-27T15:00:00Z","head":"abc"}' }), "waiting_for_ci");
  assert.equal(jobState({ state: "pr_ready", shipping: '{"since":"2026-11-27T15:00:00Z","hold":""}' }), "waiting_for_ci");
  assert.equal(jobState({ state: "pr_ready", shipping: '{"hold":"merge gate requires human review"}' }), "needs_you");
  assert.equal(jobState({ state: "pr_ready", shipping: "" }), "needs_you");
  assert.equal(jobState({ state: "pr_ready", shipping: "not-json" }), "needs_you");
  assert.equal(jobState({ state: "pr_ready", shipping: "null" }), "needs_you");
  assert.equal(jobState({ state: "pr_ready", shipping: "[]" }), "needs_you");
  assert.equal(jobState({ state: "done" }), "done");
  assert.equal(jobState({ state: "cancelled" }), "cancelled");
  assert.equal(jobState({ state: "failed" }), "failed");
  assert.equal(stateLabels.waiting, "Waiting");
  assert.equal(stateLabels.waiting_for_ci, "Waiting for CI");
  assert.equal(stateLabels.needs_you, "Needs you");
  assert.equal(isWaitingForCI({ state: "pr_ready", shipping: '{"since":"2026-11-27T15:00:00Z","head":"abc"}' }), true);
  assert.equal(isWaitingForCI({ state: "pr_ready", shipping: '{"hold":"merge gate requires human review"}' }), false);
  assert.equal(isWaitingForCI({ state: "pr_ready" }), false);
  assert.equal(isWaitingForCI({ state: "pr_ready", shipping: "{invalid" }), false);
  assert.equal(isWaitingForCI({ state: "done", shipping: '{"since":"2026-11-27T15:00:00Z","head":"abc"}' }), false);
  assert.equal(isWaitingForCI(null), false);
  assert.equal(isFinished("waiting"), false);
  assert.equal(isFinished("waiting_for_ci"), false);
  assert.equal(isFinished("needs_you"), true);
  assert.equal(isFinished("queued"), false);
  assert.equal(isFinished("running"), false);
});

test("jobs list newest first", () => {
  const jobs = [{ id: "a", created_at: "2026-11-17T10:00:00Z" }, { id: "b", created_at: "2026-11-17T12:00:00Z" }];
  assert.deepEqual(newestFirst(jobs).map(job => job.id), ["b", "a"]);
});

test("a job a runner holds is running", () => {
  assert.deepEqual([...runningTickets([{ jobs: [{ ticket_id: "t_1" }] }, {}])], ["t_1"]);
});

test("helpers", () => {
  assert.equal(prLink({ repo: "owner/repo", pr_number: 4 }), "https://github.com/owner/repo/pull/4");
  assert.equal(prLink({ repo: "owner/repo" }), "");
  assert.equal(formatDuration(5088), "5s");
  assert.equal(formatDuration(125000), "2m 5s");
  assert.equal(formatDuration(undefined), "");
});

test("the board puts each job in Queued, Running, Review or Done", () => {
  const at = minutes => new Date(Date.UTC(2026, 10, 19, 12, minutes)).toISOString();
  const tickets = [
    { id: "q_new", state: "working", created_at: at(5), updated_at: at(5) },
    { id: "q_old", state: "working", created_at: at(1), updated_at: at(1) },
    { id: "r", state: "working", created_at: at(2), updated_at: at(2) },
    { id: "ci", state: "pr_ready", shipping: '{"since":"2026-11-19T12:03:00Z","head":"abc"}', created_at: at(1), updated_at: at(3) },
    { id: "ok", state: "done", created_at: at(0), updated_at: at(3) },
    { id: "review", state: "pr_ready", created_at: at(0), updated_at: at(2) },
    { id: "gate", state: "waiting", created_at: at(0), updated_at: at(3) },
    { id: "held", state: "pr_ready", shipping: '{"hold":"merge gate requires human review"}', created_at: at(0), updated_at: at(4) },
    { id: "bad", state: "failed", created_at: at(0), updated_at: at(4) },
    { id: "stop", state: "cancelled", created_at: at(0), updated_at: at(1) },
  ];
  const board = boardOf(tickets, new Set(["r"]), { now: Date.parse(at(10)) });
  assert.deepEqual(board.queued.map(job => job.ticket.id), ["q_old", "q_new"], "the next to run is on top");
  assert.deepEqual(board.running.map(job => [job.ticket.id, job.state]), [["ci", "waiting_for_ci"], ["r", "running"]]);
  assert.deepEqual(board.needs_you.map(job => [job.ticket.id, job.state]), [["held", "needs_you"], ["gate", "waiting"], ["review", "needs_you"]]);
  assert.deepEqual(board.done.map(job => [job.ticket.id, job.state]), [["bad", "failed"], ["ok", "done"], ["stop", "cancelled"]]);
});

test("each running job carries the step it is on and its last action", () => {
  const job = { ticket_id: "t_1", step: "work", action: "Run go test ./..." };
  const found = runningJobs([{ jobs: [job] }, { jobs: [{ ticket_id: "t_2" }] }, {}]);
  assert.equal(found.get("t_1"), job);
  assert.deepEqual([...found.keys()], ["t_1", "t_2"]);
});

test("a job's pull request says whether it is open, merged or closed", () => {
  assert.equal(prState({ pr_number: 4, pr_state: "open" }), "Open");
  assert.equal(prState({ pr_number: 4, pr_state: "merged" }), "Merged");
  assert.equal(prState({ pr_number: 4, pr_state: "closed" }), "Closed");
  assert.equal(prState({ pr_number: 4 }), "");
  assert.equal(prState({ pr_state: "open" }), "");
  assert.equal(prSummary({ pr_number: 4, pr_state: "merged" }), "#4 · Merged");
  assert.equal(prSummary({ pr_number: 4 }), "#4");
  assert.equal(prSummary({}), "");
});

test("a job that ended without a pull request has none, not none yet", () => {
  assert.equal(noPullRequest("queued"), "None yet");
  assert.equal(noPullRequest("running"), "None yet");
  assert.equal(noPullRequest("waiting"), "None yet");
  assert.equal(noPullRequest("needs_you"), "None");
  assert.equal(noPullRequest("done"), "None");
  assert.equal(noPullRequest("failed"), "None");
  assert.equal(noPullRequest("cancelled"), "None");
});

test("a failed job's reason is the last thing Machinist said", () => {
  const entries = [
    { kind: "request", body: "Fix it" },
    { kind: "message", body: "https://github.com/owner/repo/pull/4" },
    { kind: "comment", body: "Try again" },
    { kind: "message", body: "Preset \"gone\" is not in the factory." },
    { kind: "comment", body: "Hm" },
  ];
  assert.equal(failureReason(entries), "Preset \"gone\" is not in the factory.");
  assert.equal(failureReason([{ kind: "request", body: "Fix it" }]), "");
  assert.equal(failureReason(), "");
});

test("links in text are split out so they can be clicked", () => {
  assert.deepEqual(linkParts("Merged: https://github.com/owner/repo/pull/642"), [{ text: "Merged: " }, { href: "https://github.com/owner/repo/pull/642" }]);
  assert.deepEqual(linkParts("See https://example.com/a. Then http://example.com/b, and done"), [
    { text: "See " }, { href: "https://example.com/a" }, { text: ". Then " }, { href: "http://example.com/b" }, { text: ", and done" },
  ]);
  assert.deepEqual(linkParts("(https://example.com/x)"), [{ text: "(" }, { href: "https://example.com/x" }, { text: ")" }]);
  assert.deepEqual(linkParts("no links here, javascript:alert(1)"), [{ text: "no links here, javascript:alert(1)" }]);
  assert.deepEqual(linkParts(""), []);
});

test("a job's source has a label, and a link only when it is a web link", () => {
  assert.equal(sourceLabel("linear"), "Linear");
  assert.equal(sourceLabel("api"), "API");
  assert.equal(sourceLabel("web"), "Web");
  assert.equal(sourceLabel("schedule"), "Schedule");
  assert.equal(sourceLabel("trigger"), "Trigger");
  assert.equal(sourceLabel("asana"), "Asana", "a tracker added later shows its name");
  assert.equal(sourceLabel(""), "Unknown");
  assert.equal(sourceLink({ source: "linear", source_url: "https://linear.app/x/issue/ENG-1" }), "https://linear.app/x/issue/ENG-1");
  assert.equal(sourceLink({ source: "api" }), "");
  assert.equal(sourceLink({ source: "linear", source_url: "javascript:alert(1)" }), "");
});

test("the source filter offers the sources the jobs came from, in a fixed order", () => {
  assert.deepEqual(sourcesOf([{ source: "linear" }, { source: "api" }, { source: "zendesk" }, { source: "web" }, { source: "linear" }, {}]), ["web", "api", "linear", "zendesk"]);
});

test("filtering by source shows only that source's jobs", () => {
  const tickets = [
    { id: "a", source: "linear", state: "working" },
    { id: "b", source: "api", state: "done" },
    { id: "c", source: "linear", state: "failed" },
  ];
  assert.deepEqual(filterJobs(tickets, { source: "linear" }).map(job => job.id), ["a", "c"]);
  assert.deepEqual(filterJobs(tickets, {}).map(job => job.id), ["a", "b", "c"]);
  assert.deepEqual(filterJobs(tickets, { source: "jira" }), []);
});

test("quick filters pick jobs by state, and count within the source", () => {
  const tickets = [
    { id: "run", source: "linear", state: "working" },
    { id: "queue", source: "linear", state: "working" },
    { id: "gate", source: "linear", state: "waiting" },
    { id: "review", source: "linear", state: "pr_ready", pr_number: 3, pr_state: "open" },
    { id: "merged", source: "api", state: "done" },
    { id: "bad", source: "api", state: "failed" },
    { id: "stop", source: "web", state: "cancelled" },
  ];
  const running = new Set(["run"]);
  const pick = quick => filterJobs(tickets, { quick }, running).map(job => job.id);
  assert.deepEqual(pick("running"), ["run"]);
  assert.deepEqual(pick("done"), ["review", "merged"]);
  assert.deepEqual(pick("failed"), ["bad"]);
  assert.deepEqual(pick("needs_person"), ["gate", "review"]);
  assert.deepEqual(pick("cancelled"), ["stop"]);
  assert.deepEqual(filterJobs(tickets, { source: "linear", quick: "done" }, running).map(job => job.id), ["review"]);
  assert.deepEqual(quickCounts(tickets, "", running), { running: 1, done: 2, failed: 1, needs_person: 2, cancelled: 1 });
  assert.deepEqual(quickCounts(tickets, "linear", running), { running: 1, done: 1, failed: 0, needs_person: 2, cancelled: 0 });
});

test("a job's pull request chip has its number, state and GitHub link", () => {
  assert.deepEqual(prChip({ repo: "owner/repo", pr_number: 4, pr_state: "merged" }), { number: 4, state: "merged", label: "Merged", href: "https://github.com/owner/repo/pull/4" });
  assert.deepEqual(prChip({ repo: "owner/repo", pr_number: 4 }), { number: 4, state: "", label: "", href: "https://github.com/owner/repo/pull/4" });
  assert.equal(prChip({ repo: "owner/repo" }), null);
});

test("a job's original is named by the site it is on", () => {
  assert.equal(sourceLinkText("https://linear.app/team/issue/ENG-1/fix"), "Open in Linear");
  assert.equal(sourceLinkText("https://github.com/owner/repo/issues/7"), "Open in GitHub");
  assert.equal(sourceLinkText("https://acme.atlassian.net/browse/OPS-1"), "Open in Jira");
  assert.equal(sourceLinkText("https://tracker.example.com/1"), "Open in tracker.example.com");
  assert.equal(sourceLinkText("not a link"), "Open the original");
});

test("boardOf caps Done to the 20 most recent finished jobs while keeping Queued and Running uncapped", () => {
  const at = minutes => new Date(Date.UTC(2026, 10, 19, 12, minutes)).toISOString();
  const tickets = [];
  const running = new Set();
  for (let i = 0; i < 24; i++) {
    tickets.push({ id: `q_${i}`, state: "working", created_at: at(i), updated_at: at(i) });
  }
  for (let i = 0; i < 22; i++) {
    tickets.push({ id: `r_${i}`, state: "working", created_at: at(i), updated_at: at(i) });
    running.add(`r_${i}`);
  }
  for (let i = 0; i < 30; i++) {
    tickets.push({ id: `d_${i}`, state: i % 2 === 0 ? "done" : "failed", created_at: at(i), updated_at: at(i) });
  }
  const board = boardOf(tickets, running, { now: Date.parse(at(40)) });
  assert.equal(boardDoneLimit, 20);
  assert.equal(board.queued.length, 24, "Queued stays uncapped");
  assert.equal(board.running.length, 22, "Running stays uncapped");
  assert.equal(board.done.length, 20, "Done is capped to 20 cards");
  assert.equal(board.doneTotal, 30, "doneTotal keeps the full finished count");
  assert.equal(board.done[0].ticket.id, "d_29", "most recently updated finished job is first");
  assert.equal(board.done[19].ticket.id, "d_10", "20th most recently updated finished job is last");
});

test("boardOf hides jobs that ended more than 48 hours ago unless asked to show them", () => {
  const now = Date.UTC(2026, 11, 7, 12, 0);
  const hoursAgo = h => new Date(now - h * 3600 * 1000).toISOString();
  const tickets = [
    { id: "recent", state: "done", created_at: hoursAgo(50), updated_at: hoursAgo(1) },
    { id: "edge", state: "failed", created_at: hoursAgo(50), updated_at: hoursAgo(48) },
    { id: "old", state: "done", created_at: hoursAgo(80), updated_at: hoursAgo(49) },
    { id: "older", state: "cancelled", created_at: hoursAgo(90), updated_at: hoursAgo(72) },
    { id: "queued", state: "working", created_at: hoursAgo(100), updated_at: hoursAgo(100) },
  ];
  const hidden = boardOf(tickets, new Set(), { showHidden: false, now });
  assert.deepEqual(hidden.done.map(job => job.ticket.id), ["recent", "edge"], "48 hours old stays; older leaves");
  assert.equal(hidden.doneHidden, 2);
  assert.equal(hidden.doneTotal, 4, "doneTotal still counts every ended job");
  assert.deepEqual(hidden.queued.map(job => job.ticket.id), ["queued"], "only Done hides; an old queued job stays");
  const shown = boardOf(tickets, new Set(), { showHidden: true, now });
  assert.deepEqual(shown.done.map(job => job.ticket.id), ["recent", "edge", "old", "older"]);
  assert.equal(shown.doneHidden, 2, "still counts the older ones, so the toggle can hide them again");
});

test("ticketsPath builds board and paginated list queries with filters", () => {
  assert.equal(ticketsPath({ view: "board" }), "/api/v1/tickets?view=board&done_limit=20");
  assert.equal(ticketsPath({ view: "board", source: "linear", quick: "failed" }), "/api/v1/tickets?source=linear&state=failed&view=board&done_limit=20");
  assert.equal(ticketsPath({ view: "list", page: 0 }), `/api/v1/tickets?limit=${listPageSize}&offset=0`);
  assert.equal(ticketsPath({ view: "list", page: 4, pageSize: 50 }), "/api/v1/tickets?limit=50&offset=200");
  assert.equal(ticketsPath({ view: "list", page: 1, pageSize: 25, source: "api", quick: "done" }), "/api/v1/tickets?source=api&state=done%2Cpr_ready&limit=25&offset=25");
  assert.equal(ticketsPath({ view: "list", page: 0, quick: "needs_person" }), `/api/v1/tickets?state=pr_ready%2Cwaiting&limit=${listPageSize}&offset=0`);
  assert.equal(ticketsPath({ view: "list", page: 0, quick: "running" }), `/api/v1/tickets?state=running&limit=${listPageSize}&offset=0`);
});

test("paginationOf computes page bounds and navigation flags beyond 200 jobs", () => {
  assert.deepEqual(paginationOf({ total: 230, offset: 0, count: 50, pageSize: 50 }), { page: 1, totalPages: 5, start: 1, end: 50, total: 230, hasPrev: false, hasNext: true });
  assert.deepEqual(paginationOf({ total: 230, offset: 200, count: 30, pageSize: 50 }), { page: 5, totalPages: 5, start: 201, end: 230, total: 230, hasPrev: true, hasNext: false });
  assert.deepEqual(paginationOf({ total: 0, offset: 0, count: 0, pageSize: 50 }), { page: 1, totalPages: 1, start: 0, end: 0, total: 0, hasPrev: false, hasNext: false });
  assert.deepEqual(orderSources(["linear", "web", "", "api", "linear"]), ["web", "api", "linear"]);
});

test("merge gate helpers normalize risk levels, decisions, and absent verdicts", () => {
  assert.deepEqual(mergeGateRisk({ merge_gate_risk: "low" }), { level: "low", label: "Low" });
  assert.deepEqual(mergeGateRisk({ merge_gate_risk: "medium" }), { level: "medium", label: "Medium" });
  assert.deepEqual(mergeGateRisk({ merge_gate_risk: " HIGH " }), { level: "high", label: "High" });
  assert.equal(mergeGateRisk({ merge_gate_risk: "unknown" }), null);
  assert.equal(mergeGateRisk({}), null);

  assert.deepEqual(mergeGateDecision({ merge_gate_decision: "approve" }), { value: "approve", label: "Approved" });
  assert.deepEqual(mergeGateDecision({ merge_gate_decision: "human_review" }), { value: "human_review", label: "Human review" });
  assert.equal(mergeGateDecision({ merge_gate_decision: "other" }), null);
  assert.equal(mergeGateDecision({}), null);

  assert.deepEqual(mergeGate({
    merge_gate_decision: "human_review",
    merge_gate_risk: "high",
    merge_gate_reason: "  Touches auth middleware. ",
  }), {
    decision: { value: "human_review", label: "Human review" },
    risk: { level: "high", label: "High" },
    reason: "Touches auth middleware.",
  });
  assert.deepEqual(mergeGate({ merge_gate_risk: "medium" }), {
    decision: null,
    risk: { level: "medium", label: "Medium" },
    reason: "",
  });
  assert.deepEqual(mergeGate({ merge_gate_reason: "Held by policy." }), {
    decision: null,
    risk: null,
    reason: "Held by policy.",
  });
  assert.equal(mergeGate({}), null);
  assert.equal(mergeGate({ merge_gate_decision: "", merge_gate_risk: "  ", merge_gate_reason: "  " }), null);
});

test("Done hides jobs that ended more than 48 hours ago unless asked to show them", () => {
  const now = Date.parse("2026-12-07T12:00:00Z");
  const ago = hours => new Date(now - hours * 3600_000).toISOString();
  const tickets = [
    { id: "fresh", state: "done", created_at: ago(2), updated_at: ago(1) },
    { id: "edge", state: "failed", created_at: ago(48), updated_at: ago(47.9) },
    { id: "old", state: "done", created_at: ago(80), updated_at: ago(72) },
  ];
  assert.equal(doneHideAfter, 48 * 3600_000);
  const hidden = boardOf(tickets, new Set(), { now });
  assert.deepEqual(hidden.done.map(job => job.ticket.id), ["fresh", "edge"]);
  assert.equal(hidden.doneHidden, 1);
  const shown = boardOf(tickets, new Set(), { now, showHidden: true });
  assert.deepEqual(shown.done.map(job => job.ticket.id), ["fresh", "edge", "old"]);
});

test("backlogOf puts the next up first and keeps each issue's repository", () => {
  const { queued, blocked } = backlogOf([
    { repo: "acme/app", queued: [{ number: 3, title: "Later" }, { number: 2, title: "Soon", next: true }], blocked: [{ number: 9, reason: "blocked by #2", blocked_by: [2] }, { number: 5 }] },
    { repo: "acme/web", queued: null, blocked: [{ number: 1 }] },
  ]);
  assert.deepEqual(queued.map(item => [item.repo, item.number, Boolean(item.next)]), [["acme/app", 2, true], ["acme/app", 3, false]]);
  assert.deepEqual(blocked.map(item => `${item.repo}#${item.number}`), ["acme/app#5", "acme/app#9", "acme/web#1"]);
  const split = backlogOf([{ repo: "acme/app", queued: [], blocked: [{ number: 9 }], human: [{ number: 7, reason: "held: ready-for-human" }, { number: 4 }] }, { repo: "acme/web", queued: [], blocked: [] }]);
  assert.deepEqual(split.human.map(item => `${item.repo}#${item.number}`), ["acme/app#4", "acme/app#7"]);
  assert.deepEqual(split.blocked.map(item => item.number), [9]);
  assert.equal(backlogLink("acme/app", { number: 4, url: "javascript:alert(1)" }), "https://github.com/acme/app/issues/4");
  assert.equal(backlogLink("acme/app", { number: 4, url: "https://github.com/acme/app/issues/4" }), "https://github.com/acme/app/issues/4");
  assert.equal(showsBacklog({}), true);
  assert.equal(showsBacklog({ source: "github" }), true);
  assert.equal(showsBacklog({ source: "linear" }), false);
  assert.equal(showsBacklog({ quick: "running" }), false);
});

test("lastDispatch says when the dispatch last ran and whether it failed", () => {
  assert.equal(lastDispatch([]), null);
  assert.deepEqual(lastDispatch([{ generated_at: "2026-12-07T10:00:00Z" }]), { at: "2026-12-07T10:00:00Z", state: "done", id: "" });
  assert.deepEqual(lastDispatch([
    { generated_at: "2026-12-07T10:00:00Z", last_run: { id: "t_1", state: "failed", updated_at: "2026-12-07T10:05:00Z" } },
    { generated_at: "2026-12-07T09:00:00Z", last_run: { id: "t_0", state: "done", updated_at: "2026-12-07T09:01:00Z" } },
  ]), { at: "2026-12-07T10:05:00Z", state: "failed", id: "t_1" });
  assert.equal(lastDispatch([{ last_run: { id: "t_2", state: "working", updated_at: "2026-12-07T11:00:00Z" } }]).state, "running");
});

test("runningByHarness counts the agents running now on each harness, busiest first", () => {
  assert.deepEqual(runningByHarness([
    { jobs: [{ running_agent: { name: "fix", harness: "pi" } }, { running_agent: { name: "implement", harness: "claude" } }, { agents: [{ harness: "agy" }] }] },
    { jobs: [{ running_agent: { name: "refactor", harness: "pi" } }] },
    {},
  ]), [{ harness: "pi", count: 2 }, { harness: "claude", count: 1 }]);
});

test("creditOf lists each harness out of credit, soonest back first, and the reduced slots", () => {
  const now = Date.parse("2026-12-07T21:00:00Z");
  const credit = creditOf([
    { name: "devvm", out: { agy: "2026-12-08T04:00:00Z", claude: "2026-12-07T23:00:00Z", old: "2026-12-07T20:00:00Z" }, reduced: 2 },
    { name: "other", out: { claude: "2026-12-07T23:30:00Z", "": "x", codex: "never" } },
    { name: "idle" },
  ], now);
  assert.deepEqual(credit.out.map(({ harness, until }) => [harness, new Date(until).toISOString()]), [
    ["claude", "2026-12-07T23:30:00.000Z"],
    ["agy", "2026-12-08T04:00:00.000Z"],
  ]);
  assert.equal(credit.reduced, 2);
  assert.deepEqual(creditOf(null, now), { out: [], reduced: 0 });
});

test("a finished job's card goes where its pull request stands in the merge queue", () => {
  const pr = labels => ({ id: labels.join(), state: "pr_ready", pr_number: 7, pr_labels: labels, updated_at: "2026-12-08T10:00:00Z" });
  assert.equal(prColumn(pr(["queue:done", "product:core"])), "merge_queue");
  assert.equal(prColumn(pr(["queue:hold"])), "merge_queue");
  assert.equal(prColumn(pr(["queue:failed"])), "sent_back");
  assert.equal(prColumn(pr(["queue:done", "needs-martyn"])), "needs_you", "held for a person beats in the queue");
  assert.equal(prColumn(pr([])), "merge_queue", "a factory fix or retro outside the queue waits for the scheduled review");
  assert.equal(prColumn(pr(["queue:done", "needs-martyn", "queue:resolving"])), "sent_back");
  assert.equal(prColumn(pr(["queue:done", "needs-martyn", "martyn-ok"])), "merge_queue", "an ok answers its needs- label");
  assert.equal(prColumn(pr(["queue:failed", "needs-martyn", "martyn-ok"])), "sent_back", "red is the factory's to fix first");
  assert.equal(prColumn(pr(["queue:conflict", "needs-martyn"])), "sent_back");
  // The pill says the same as the column, so a queued pull request never reads Needs you.
  assert.equal(jobState(pr(["queue:hold"])), "in_merge_queue");
  assert.equal(jobState(pr(["queue:failed", "needs-martyn", "martyn-ok"])), "sent_back");
  assert.equal(jobState(pr(["needs-martyn"])), "needs_you");
  assert.equal(stateLabels.in_merge_queue, "Waiting to merge");
  assert.ok(isFinished("sent_back") && isFinished("in_merge_queue"));
  assert.equal(queueLabel(pr(["product:core", "queue:failed"])), "queue:failed");
  assert.equal(queueLabel(pr(["queue:done", "martyn-ok", "queue:failed", "needs-martyn"])), "queue:failed", "the card names why it was sent back");
  assert.equal(queueLabel(pr(["queue:done", "needs-martyn"])), "needs-martyn");
  const board = boardOf([pr(["queue:done"]), pr(["queue:failed"]), pr(["needs-martyn"])]);
  assert.deepEqual([board.merge_queue.length, board.sent_back.length, board.needs_you.length], [1, 1, 1]);
});

test("the cap meter reads dispatch's count of jobs in flight", () => {
  assert.equal(capMeter([{ repo: "a/b" }]), null);
  assert.deepEqual(capMeter([{ in_flight: { live: 2, cap: 5, merge_queue: 3, waiting_on_a_person: 1 } }]),
    { live: 2, cap: 5, mergeQueue: 3, waiting: 1 });
});

test("a job waiting at a gate with a pull request in the merge queue sits in that column", () => {
  const board = boardOf([
    { id: "a", state: "waiting", pr_number: 7, pr_labels: ["queue:done"], updated_at: new Date().toISOString() },
    { id: "b", state: "waiting", updated_at: new Date().toISOString() },
  ]);
  assert.deepEqual(board.merge_queue.map(job => job.ticket.id), ["a"]);
  assert.deepEqual(board.needs_you.map(job => job.ticket.id), ["b"]);
});

test("whyNeedsYou reads the doctor's note, then the merge queue's ask", () => {
  const failed = { state: "failed", doctor: { what: "red found every criterion already met", needs_you: false, action: { kind: "retry", why: "a flake" }, outcome: "Retried (1 of 2).", model: "claude-opus-5-5" } };
  const why = whyNeedsYou(failed);
  assert.equal(why.what, "red found every criterion already met");
  assert.equal(why.needsYou, false);
  assert.equal(why.action, "Retry");
  assert.equal(why.outcome, "Retried (1 of 2).");
  const refused = { state: "failed", doctor: { what: "a flake", needs_you: true, action: { kind: "ask", requested: "retry", question: "Retry it yourself." }, outcome: "Not retried: the doctor has used its retries on this job, or already retried this failure." } };
  const ask = whyNeedsYou(refused);
  assert.equal(ask.action, "Your call", "a refused retry is not offered as a retry");
  assert.equal(ask.needsYou, true);
  assert.equal(ask.ask, "Retry it yourself.");
  const held = { state: "pr_ready", pr_number: 3877, pr_labels: ["queue:done", "needs-martyn"] };
  assert.match(whyNeedsYou(held, { next: [{ n: 3877, needs_ok: ["a new dependency: x"] }] }).why, /new dependency/);
  assert.equal(whyNeedsYou({ state: "pr_ready", pr_number: 9, pr_labels: [] }), null, "a pull request outside the queue waits for the scheduled review");
  assert.equal(whyNeedsYou({ state: "pr_ready", pr_number: 9, pr_labels: ["queue:done"] }), null, "a queued pull request needs nobody");
  assert.equal(whyNeedsYou({ state: "failed" }), null);
});

test("a job parked for model credit waits in Queued, not Needs you", () => {
  const parked = { id: "t_1", state: "waiting", gate: { step: "credit:implement", timeout_at: "2026-12-12T18:00:00Z" } };
  const gated = { id: "t_2", state: "waiting", gate: { step: "approve" } };
  assert.deepEqual(parkedOn(parked), { on: "credit", step: "implement" });
  assert.equal(parkedOn(gated), null);
  assert.equal(jobState(parked), "waiting_for_credit");
  assert.equal(stateLabels.waiting_for_credit, "Waiting for credit");
  const board = boardOf([parked, gated]);
  assert.deepEqual(board.queued.map(job => job.ticket.id), ["t_1"]);
  assert.deepEqual(board.needs_you.map(job => job.ticket.id), ["t_2"]);
  assert.equal(matchesQuick(parked, false, "needs_person"), false);
  assert.equal(matchesQuick(gated, false, "needs_person"), true);
});

test("a job parked while its tests run says so, and needs nobody", () => {
  const parked = { id: "t_1", state: "waiting", gate: { step: "tests:review", timeout_at: "2026-12-29T13:00:00Z" } };
  assert.deepEqual(parkedOn(parked), { on: "tests", step: "review" });
  assert.equal(stateLabels[jobState(parked)], "Waiting for tests");
  assert.deepEqual(boardOf([parked]).queued.map(job => job.ticket.id), ["t_1"]);
  assert.equal(matchesQuick(parked, false, "needs_person"), false);
});

test("a job whose pull request the merge queue sent back stays in Sent back while its fix runs", () => {
  const job = (id, state, labels, extra = {}) => ({ id, state, pr_number: 7, pr_labels: labels, updated_at: "2026-12-21T18:34:00Z", ...extra });
  const fixing = job("fixing", "working", ["queue:done", "martyn-ok", "queue:failed", "needs-martyn"]);
  const waiting = job("waiting", "working", ["queue:conflict"], { updated_at: "2026-12-21T18:00:00Z" });
  const resolving = job("resolving", "failed", ["queue:done", "queue:resolving"]);
  const merged = job("merged", "done", ["queue:failed"], { pr_state: "merged" });
  const gone = job("gone", "working", ["queue:failed"], { pr_state: "closed" });
  const board = boardOf([waiting, fixing, resolving, merged, gone], new Set(["fixing"]), { now: Date.parse("2026-12-21T20:00:00Z") });
  assert.deepEqual(board.sent_back.map(one => one.ticket.id), ["fixing", "waiting", "resolving"], "the running fix first, then the order runners take them");
  assert.deepEqual(board.sent_back.map(one => one.state), ["running", "queued", "failed"], "the card still says whether its fix is running");
  assert.deepEqual(board.done.map(one => one.ticket.id), ["merged"]);
  assert.deepEqual(board.queued.map(one => one.ticket.id), ["gone"], "a closed pull request is nothing to send back");
  assert.equal(isSentBack({ pr_labels: ["queue:failed"] }), false, "no pull request, nothing sent back");
});

test("the board's columns run left to right in the order work flows", () => {
  assert.deepEqual(boardColumns.map(column => column.label), ["Blocked", "Needs a human", "Queued", "Sent back", "Running", "Needs you", "Waiting to merge", "Done"]);
});

test("queueAsk offers an ok only for a pull request the merge queue holds for one", () => {
  const head = "a".repeat(40);
  const queue = { next: [{ n: 5, head, needs_ok: ["a new dependency"] }], held: [{ n: 6, head, needs_ok: [] }, { n: 7, head: "short", needs_ok: ["x"] }] };
  const job = (n, labels) => ({ state: "pr_ready", pr_number: n, pr_labels: labels });
  assert.deepEqual(queueAsk(job(5, ["queue:done", "needs-martyn"]), queue), { n: 5, head, asks: ["a new dependency"] });
  assert.equal(queueAsk(job(6, ["queue:done", "needs-martyn"]), queue), null, "nothing asked");
  assert.equal(queueAsk(job(7, ["queue:done", "needs-martyn"]), queue), null, "no full head commit to give it at");
  assert.equal(queueAsk(job(5, ["queue:done", "needs-martyn", "queue:failed"]), queue), null, "sent back is fixed first");
  assert.equal(queueAsk(job(5, ["queue:done", "needs-martyn"]), null), null);
  assert.equal(queueAsk(job(8, ["queue:done", "needs-martyn"]), queue), null);
});

test("an ok the merge queue holds moves a pull request to Waiting to merge, though it adds no label", () => {
  const head = "b".repeat(40);
  const job = n => ({ id: `t_${n}`, state: "waiting", gate: { step: "queue-2" }, pr_number: n, pr_state: "open", pr_labels: ["queue:done", "needs-martyn"], updated_at: "2026-12-21T21:00:00Z" });
  const queue = {
    next: [{ n: 4534, head, approval: { sha: head, by: "martyn" } }],
    held: [{ n: 4510, head, needs_ok: ["a decision"] }, { n: 4527, head, approval: { sha: "c".repeat(40) } }],
  };
  assert.equal(queueOk(job(4534), queue), true);
  assert.equal(queueOk(job(4510), queue), false, "still asked");
  assert.equal(queueOk(job(4527), queue), false, "an ok for an older head doesn't count");
  assert.equal(queueOk(job(4534), null), false);
  const board = boardOf([job(4534), job(4510), job(4527)], new Set(), { queue });
  assert.deepEqual(board.merge_queue.map(one => one.ticket.id), ["t_4534"]);
  assert.deepEqual(board.needs_you.map(one => one.ticket.id).sort(), ["t_4510", "t_4527"]);
  assert.equal(queueAsk(job(4534), queue), null, "nothing left to approve");
});

test("a failed job goes where its remaining work is, and to Done only with none left", () => {
  const job = (id, extra) => ({ id, state: "failed", updated_at: "2026-12-21T21:00:00Z", ...extra });
  const asks = { doctor: { what: "x", needs_you: true, action: { kind: "ask", question: "Which?" } } };
  const marked = { doctor: { ...asks.doctor, for_person: "Which guest?" } };
  const board = boardOf([
    job("asks", asks),
    job("marked", marked),
    job("marked_sent_back", { ...marked, pr_number: 1, pr_state: "open", pr_labels: ["queue:failed"] }),
    job("open", { pr_number: 2, pr_state: "open", pr_labels: [], doctor: { what: "x", needs_you: false } }),
    job("held", { pr_number: 3, pr_state: "open", pr_labels: ["queue:done", "queue:hold"] }),
    job("requeued", { ...marked, pr_number: 4, pr_state: "open", pr_labels: ["queue:done", "needs-martyn", "martyn-ok"] }),
    job("merged", { ...marked, pr_number: 5, pr_state: "merged" }),
    job("nothing"),
  ], new Set(), { now: Date.parse("2026-12-21T22:00:00Z") });
  const ids = column => board[column].map(one => one.ticket.id).sort();
  assert.deepEqual(ids("needs_you"), ["marked", "marked_sent_back"]);
  assert.deepEqual(ids("sent_back"), ["asks", "held", "open"], "a question nobody has gone through is the sweep's first");
  assert.deepEqual(ids("merge_queue"), ["requeued"], "back in the queue, so its old question holds nothing");
  assert.deepEqual(ids("done"), ["merged", "nothing"]);
  assert.equal(whyNeedsYou(job("marked", marked)).ask, "Which guest?", "the job page asks the marked question");
});

test("a job's issue number comes from the job or its link", () => {
  assert.equal(issueRef({ issue_number: 7, source_url: "https://github.com/o/r/issues/8" }), "#7");
  assert.equal(issueRef({ source_url: "https://github.com/ForgeTechUK/Forge/issues/3911" }), "#3911");
  assert.equal(issueRef({ source_url: "https://github.com/o/r/issues/3911#issuecomment-1" }), "#3911");
  assert.equal(issueRef({ source_url: "https://linear.app/team/issue/ENG-158/fix" }), "ENG-158");
  assert.equal(issueRef({ source_url: "https://github.com/o/r/pull/12" }), "");
  assert.equal(issueRef({ source: "schedule" }), "");
});

test("a proposal needs you even while the merge queue has the pull request", () => {
  const ticket = { state: "failed", pr_number: 4, pr_state: "open", pr_labels: ["queue:done"] };
  assert.equal(failedColumn(ticket), "merge_queue");
  const ask = { id: "a", kind: "proposal", title: "Release a test?" };
  assert.equal(failedColumn({ ...ticket, ask }), "needs_you");
  assert.equal(failedColumn({ ...ticket, pr_state: "merged", ask }), "done");
  assert.equal(jobAsk({ state: "working", ask }), null);
  assert.equal(decisionLabel({ decision: "approved", under_id: "d_1" }), "Approved as before:");
});

test("the board says why the last dispatch started nothing", () => {
  assert.equal(dispatchStopped([{ repo: "a/b" }, { repo: "a/c", stopped: "Drain PR queue mode is on." }]), "Drain PR queue mode is on.");
  assert.equal(dispatchStopped([{ stopped: "" }]), "");
  assert.equal(dispatchStopped(undefined), "");
});
