import assert from "node:assert/strict";
import test from "node:test";
import React, { act } from "react";
import { JSDOM } from "jsdom";
import { createServer } from "vite";

function makeTicket(index, { state = "done", source = "api", minutesAgo = index } = {}) {
  const time = new Date(Date.now() - minutesAgo * 60_000).toISOString();
  return {
    id: `t_${String(index).padStart(4, "0")}`,
    title: `Job #${index}`,
    repo: "owner/repo",
    agent: "default",
    state,
    source,
    created_at: time,
    updated_at: time,
  };
}

function setupDOM(initialView = "board") {
  const dom = new JSDOM('<div id="root"></div>', { url: "http://localhost/#/jobs" });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "HTMLElement", "MouseEvent", "Event", "localStorage", "fetch", "IS_REACT_ACT_ENVIRONMENT"]) {
    previous.set(name, Object.getOwnPropertyDescriptor(globalThis, name));
    if (name in dom.window) Object.defineProperty(globalThis, name, { configurable: true, writable: true, value: dom.window[name] });
  }
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  dom.window.localStorage.setItem("machinist-jobs-view", initialView);
  return {
    dom,
    cleanup() {
      dom.window.close();
      for (const [name, descriptor] of previous) {
        if (descriptor) Object.defineProperty(globalThis, name, descriptor);
        else delete globalThis[name];
      }
    },
  };
}

async function eventually(check, attempts = 60) {
  for (let i = 0; i < attempts; i++) {
    try { check(); return; } catch (error) { if (i === attempts - 1) throw error; }
    await act(() => new Promise(resolve => setTimeout(resolve, 20)));
  }
}

test("Board caps Done to 20 cards, keeps Queued and Running uncapped, and jumps to paginated List past 200 jobs", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  // 23 active jobs (12 queued + 11 running) + 215 finished jobs = 238 total (> 200 cliff).
  const queued = Array.from({ length: 12 }, (_, i) => makeTicket(i + 1, { state: "working", source: "web", minutesAgo: 400 + i }));
  const running = Array.from({ length: 11 }, (_, i) => makeTicket(100 + i, { state: "working", source: "linear", minutesAgo: 300 + i }));
  const finished = Array.from({ length: 215 }, (_, i) => makeTicket(1000 + i, {
    state: i % 5 === 0 ? "failed" : "done",
    source: i % 2 === 0 ? "linear" : "api",
    minutesAgo: i,
  }));
  const all = [...finished, ...running, ...queued];
  const runningSet = new Set(running.map(ticket => ticket.id));
  const runners = [{ name: "runner-1", jobs: running.map(ticket => ({ ticket_id: ticket.id, step: "work" })) }];
  const requests = [];

  globalThis.fetch = async url => {
    requests.push(url);
    const parsed = new URL(url, "http://localhost");
    const source = parsed.searchParams.get("source") || "";
    const stateParam = parsed.searchParams.get("state") || "";
    const view = parsed.searchParams.get("view") || "";

    const matchesSource = ticket => !source || ticket.source === source;
    const states = stateParam ? stateParam.split(",") : [];
    const matchesState = ticket => {
      if (!states.length) return true;
      return states.some(st => {
        if (st === "running") return ticket.state === "working" && runningSet.has(ticket.id);
        if (st === "queued") return ticket.state === "working" && !runningSet.has(ticket.id);
        return ticket.state === st;
      });
    };

    const bySource = all.filter(matchesSource);
    const counts = {
      queued: bySource.filter(t => t.state === "working" && !runningSet.has(t.id)).length,
      running: bySource.filter(t => t.state === "working" && runningSet.has(t.id)).length,
      done: bySource.filter(t => t.state === "done" || t.state === "pr_ready").length,
      failed: bySource.filter(t => t.state === "failed").length,
      needs_person: bySource.filter(t => t.state === "pr_ready").length,
      cancelled: bySource.filter(t => t.state === "cancelled").length,
    };
    const sources = ["api", "linear", "web"];
    const matching = bySource.filter(matchesState);

    if (view === "board") {
      const doneLimit = Number(parsed.searchParams.get("done_limit") || 20);
      const active = matching.filter(t => t.state === "working" || t.state === "pr_ready");
      const done = matching.filter(t => t.state !== "working" && t.state !== "pr_ready");
      const capped = done.slice(0, doneLimit);
      return {
        ok: true,
        status: 200,
        json: async () => ({
          tickets: [...active, ...capped],
          total: active.length + done.length,
          limit: doneLimit,
          offset: 0,
          has_more: done.length > capped.length,
          done_total: done.length,
          done_limit: doneLimit,
          counts,
          sources,
        }),
      };
    }

    const limit = Number(parsed.searchParams.get("limit") || 50);
    const offset = Number(parsed.searchParams.get("offset") || 0);
    const page = matching.slice(offset, offset + limit);
    return {
      ok: true,
      status: 200,
      json: async () => ({
        tickets: page,
        total: matching.length,
        limit,
        offset,
        has_more: offset + page.length < matching.length,
        counts,
        sources,
      }),
    };
  };

  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  await act(async () => root.render(React.createElement(JobsPage, { runners, onSignedOut() {} })));

  // Board shows all 12 Queued, all 11 Running, and caps Done to 20 cards while showing total 215.
  await eventually(() => assert.equal(document.querySelectorAll('[aria-labelledby="board-done"] .board-card').length, 20));
  assert.equal(document.querySelectorAll('[aria-labelledby="board-queued"] .board-card').length, 12, "all Queued jobs stay visible");
  assert.equal(document.querySelectorAll('[aria-labelledby="board-running"] .board-card').length, 11, "all Running jobs stay visible");
  assert.equal(document.querySelector('#board-done .board-count').textContent, "215");
  assert.match(document.querySelector(".board-column-summary").textContent, /Showing 20 of 215/);

  // Footer button switches to List view and fetches page 1 (limit=50&offset=0).
  const viewAll = document.querySelector(".board-view-all");
  assert.equal(viewAll.textContent, "View all in List");
  await act(async () => viewAll.dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));

  await eventually(() => assert.equal(document.querySelectorAll("table.jobs tbody tr").length, 50));
  assert.equal(dom.window.localStorage.getItem("machinist-jobs-view"), "list");
  assert.equal(document.querySelector(".pagination-summary").textContent, "Showing 1–50 of 238");
  assert.equal(document.querySelector(".pagination-page").textContent, "Page 1 of 5");

  const prevButton = () => [...document.querySelectorAll(".pagination button")].find(btn => btn.textContent.includes("Previous"));
  const nextButton = () => [...document.querySelectorAll(".pagination button")].find(btn => btn.textContent.includes("Next"));
  assert.equal(prevButton().disabled, true);
  assert.equal(nextButton().disabled, false);

  // Navigate to Page 5 (offset 200), proving rows beyond 200 are browsable.
  for (let expectedPage = 2; expectedPage <= 5; expectedPage++) {
    await act(async () => nextButton().dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));
    await eventually(() => assert.equal(document.querySelector(".pagination-page").textContent, `Page ${expectedPage} of 5`));
  }
  assert.equal(document.querySelector(".pagination-summary").textContent, "Showing 201–238 of 238");
  assert.equal(document.querySelectorAll("table.jobs tbody tr").length, 38);
  assert.equal(prevButton().disabled, false);
  assert.equal(nextButton().disabled, true);
  assert.ok(requests.some(url => url.includes("limit=50&offset=200")), `expected offset=200 request, got ${requests.join(", ")}`);

  // Step back to Page 4.
  await act(async () => prevButton().dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));
  await eventually(() => assert.equal(document.querySelector(".pagination-page").textContent, "Page 4 of 5"));
  assert.equal(document.querySelector(".pagination-summary").textContent, "Showing 151–200 of 238");

  // Applying a quick filter resets to Page 1 and queries with state=failed.
  const failedChip = document.querySelector('.filter-chip[data-filter="failed"]');
  assert.equal(failedChip.querySelector(".filter-chip-count").textContent, "43", "chip counts span all 238 jobs");
  await act(async () => failedChip.dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));
  await eventually(() => assert.equal(document.querySelectorAll("table.jobs tbody tr").length, 43));
  assert.equal(document.querySelector(".pagination"), null, "single-page results hide pagination controls");
  assert.ok(requests.some(url => url.includes("state=failed&limit=50&offset=0")));
});

test("Board cards and List rows show Low, Medium, and High merge-gate risk badges and omit them when absent", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  const tickets = [
    {
      ...makeTicket(1, { state: "done", source: "linear", minutesAgo: 1 }),
      title: "Auto-merged low risk",
      pr_number: 101,
      pr_state: "merged",
      merge_gate_decision: "approve",
      merge_gate_risk: "low",
      merge_gate_reason: "Small docs update covered by tests.",
    },
    {
      ...makeTicket(2, { state: "pr_ready", source: "linear", minutesAgo: 2 }),
      title: "Held medium risk",
      pr_number: 102,
      pr_state: "open",
      merge_gate_decision: "approve",
      merge_gate_risk: "medium",
      merge_gate_reason: "Changes API response schema.",
    },
    {
      ...makeTicket(3, { state: "pr_ready", source: "api", minutesAgo: 3 }),
      title: "Held high risk",
      pr_number: 103,
      pr_state: "open",
      merge_gate_decision: "human_review",
      merge_gate_risk: "high",
      merge_gate_reason: "Alters authentication token handling.",
    },
    {
      ...makeTicket(4, { state: "working", source: "web", minutesAgo: 4 }),
      title: "Plain queued job",
      source_url: "https://github.com/owner/repo/issues/3911",
    },
    {
      ...makeTicket(5, { state: "pr_ready", source: "api", minutesAgo: 5 }),
      title: "Legacy PR without merge gate",
      pr_number: 105,
      pr_state: "open",
    },
  ];

  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  await act(async () => root.render(React.createElement(JobsPage, { tickets, runners: [], loaded: true })));

  const cardByTitle = title => [...document.querySelectorAll(".board-card")].find(card => card.querySelector(".board-card-title")?.textContent === title);

  const ref = cardByTitle("Plain queued job").querySelector(".board-card-ref");
  assert.equal(ref.textContent, "#3911");
  assert.equal(ref.href, "https://github.com/owner/repo/issues/3911");
  assert.equal(cardByTitle("Auto-merged low risk").querySelector(".board-card-ref"), null, "a job with no issue shows no number");

  const lowCard = cardByTitle("Auto-merged low risk");
  assert.ok(lowCard.querySelector(".board-card-foot .pr-chip"), "PR chip stays in card footer");
  const lowBadge = lowCard.querySelector('.board-card-foot .risk-badge[data-risk="low"]');
  assert.ok(lowBadge, "expected Low risk badge in .board-card-foot");
  assert.equal(lowBadge.textContent, "Low");
  assert.match(lowBadge.getAttribute("title"), /Small docs update covered by tests\./);

  const mediumCard = cardByTitle("Held medium risk");
  assert.ok(mediumCard.querySelector(".board-card-foot .pr-chip"));
  const mediumBadge = mediumCard.querySelector('.board-card-foot .risk-badge[data-risk="medium"]');
  assert.ok(mediumBadge, "expected Medium risk badge in .board-card-foot");
  assert.equal(mediumBadge.textContent, "Medium");

  const highCard = cardByTitle("Held high risk");
  assert.ok(highCard.querySelector(".board-card-foot .pr-chip"));
  const highBadge = highCard.querySelector('.board-card-foot .risk-badge[data-risk="high"]');
  assert.ok(highBadge, "expected High risk badge in .board-card-foot");
  assert.equal(highBadge.textContent, "High");

  const plainCard = cardByTitle("Plain queued job");
  assert.equal(plainCard.querySelector(".preset-badge")?.textContent, "default", "queued card shows its preset badge");
  assert.equal(plainCard.querySelector(".pr-chip"), null);
  assert.equal(plainCard.querySelector(".risk-badge"), null);

  const legacyCard = cardByTitle("Legacy PR without merge gate");
  assert.ok(legacyCard.querySelector(".board-card-foot .pr-chip"));
  assert.equal(legacyCard.querySelector(".risk-badge"), null, "card without merge_gate_risk shows no risk badge");

  // Switch to List view and verify the Risk column renders matching badges cleanly.
  const listButton = [...document.querySelectorAll(".range button")].find(button => button.textContent.includes("List"));
  await act(async () => listButton.dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));

  assert.equal(document.querySelector("table.jobs thead th.job-risk")?.textContent, "Risk");
  const rowByTitle = title => [...document.querySelectorAll("table.jobs tbody tr")].find(row => row.querySelector(".job-title a")?.textContent === title);

  assert.equal(rowByTitle("Auto-merged low risk").querySelector('.job-risk .risk-badge[data-risk="low"]')?.textContent, "Low");
  assert.equal(rowByTitle("Held medium risk").querySelector('.job-risk .risk-badge[data-risk="medium"]')?.textContent, "Medium");
  assert.equal(rowByTitle("Held high risk").querySelector('.job-risk .risk-badge[data-risk="high"]')?.textContent, "High");
  assert.equal(rowByTitle("Plain queued job").querySelector(".job-ref")?.textContent, "#3911");
  assert.equal(rowByTitle("Plain queued job").querySelector(".job-risk .risk-badge"), null);
  assert.equal(rowByTitle("Legacy PR without merge gate").querySelector(".job-risk .risk-badge"), null);
});

test("Board places auto-merging PRs waiting on CI in Running with Waiting for CI status, not Review", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  const tickets = [
    {
      ...makeTicket(1, { state: "pr_ready", source: "linear", minutesAgo: 1 }),
      title: "Approved PR waiting on CI",
      pr_number: 201,
      pr_state: "open",
      shipping: '{"since":"2026-11-27T15:00:00Z","head":"abc"}',
    },
    {
      ...makeTicket(2, { state: "pr_ready", source: "linear", minutesAgo: 2 }),
      title: "Held PR needing review",
      pr_number: 202,
      pr_state: "open",
      shipping: '{"hold":"merge gate requires human review"}',
    },
  ];

  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  await act(async () => root.render(React.createElement(JobsPage, { tickets, runners: [], loaded: true })));

  const runningTitles = [...document.querySelectorAll('[aria-labelledby="board-running"] .board-card-title')].map(el => el.textContent);
  const reviewTitles = [...document.querySelectorAll('[aria-labelledby="board-needs_you"] .board-card-title')].map(el => el.textContent);
  assert.deepEqual(runningTitles, ["Approved PR waiting on CI"]);
  assert.deepEqual(reviewTitles, ["Held PR needing review"]);

  const ciCard = document.querySelector('[aria-labelledby="board-running"] .board-card[data-state="waiting_for_ci"]');
  assert.ok(ciCard, "expected waiting_for_ci card in Running column");
  assert.match(ciCard.querySelector(".pill.pill-info")?.textContent || "", /Waiting for CI/);

  // Switch to List view and confirm the Status column distinguishes Waiting for CI from Needs you.
  const listButton = [...document.querySelectorAll(".range button")].find(button => button.textContent.includes("List"));
  await act(async () => listButton.dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));
  const rowByTitle = title => [...document.querySelectorAll("table.jobs tbody tr")].find(row => row.querySelector(".job-title a")?.textContent === title);
  assert.match(rowByTitle("Approved PR waiting on CI").querySelector(".pill.pill-info")?.textContent || "", /Waiting for CI/);
  assert.match(rowByTitle("Held PR needing review").querySelector(".pill.pill-warning")?.textContent || "", /Needs you/);
});

test("Board places waiting gate jobs in Review with a Gate badge and includes them in Needs a person", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  const tickets = [
    {
      ...makeTicket(1, { state: "waiting", source: "linear", minutesAgo: 1 }),
      title: "Approve production deploy",
      gate: { step: "approve-prod", message: "Promote build to production?" },
    },
    {
      ...makeTicket(2, { state: "pr_ready", source: "linear", minutesAgo: 2 }),
      title: "Open PR needing review",
      pr_number: 301,
      pr_state: "open",
      shipping: '{"hold":"merge gate requires human review"}',
    },
    {
      ...makeTicket(3, { state: "done", source: "api", minutesAgo: 3 }),
      title: "Finished job",
    },
  ];

  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  await act(async () => root.render(React.createElement(JobsPage, { tickets, runners: [], loaded: true })));

  const reviewTitles = [...document.querySelectorAll('[aria-labelledby="board-needs_you"] .board-card-title')].map(el => el.textContent);
  assert.deepEqual(reviewTitles, ["Approve production deploy", "Open PR needing review"]);
  assert.equal(document.querySelector("#board-needs_you .board-count")?.textContent, "2");

  const gateCard = document.querySelector('[aria-labelledby="board-needs_you"] .board-card[data-state="waiting"]');
  assert.ok(gateCard, "expected waiting card in Review column");
  const gateBadge = gateCard.querySelector(".board-card-foot .gate-badge");
  assert.ok(gateBadge, "expected Gate badge in waiting card footer");
  assert.equal(gateBadge.textContent, "Gate");
  assert.match(gateBadge.getAttribute("title") || "", /Promote build to production\?/);

  // Needs a person filter counts and matches both waiting and pr_ready jobs.
  const needsPersonChip = document.querySelector('.filter-chip[data-filter="needs_person"]');
  assert.equal(needsPersonChip.querySelector(".filter-chip-count")?.textContent, "2");
  await act(async () => needsPersonChip.dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));
  const filteredTitles = [...document.querySelectorAll(".board-card-title")].map(el => el.textContent);
  assert.deepEqual(filteredTitles, ["Approve production deploy", "Open PR needing review"]);

  // Switch to List view and verify Waiting status pill renders cleanly.
  const listButton = [...document.querySelectorAll(".range button")].find(button => button.textContent.includes("List"));
  await act(async () => listButton.dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));
  const rowByTitle = title => [...document.querySelectorAll("table.jobs tbody tr")].find(row => row.querySelector(".job-title a")?.textContent === title);
  assert.match(rowByTitle("Approve production deploy").querySelector(".pill.pill-warning")?.textContent || "", /Waiting/);
});

test("Board cards show preset badges and Trigger source icon so parent and child jobs are distinct", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  const tickets = [
    {
      ...makeTicket(1, { state: "done", source: "linear", minutesAgo: 2 }),
      title: "Ship billing v2",
      pipeline: "feature",
      agent: "feature",
    },
    {
      ...makeTicket(2, { state: "working", source: "trigger", minutesAgo: 1 }),
      title: "Ship billing v2",
      preset: "deploy",
      agent: "",
      parent_ticket_id: "t_0001",
    },
  ];

  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  await act(async () => root.render(React.createElement(JobsPage, { tickets, runners: [], loaded: true })));

  const doneCard = document.querySelector('[aria-labelledby="board-done"] .board-card');
  const queuedCard = document.querySelector('[aria-labelledby="board-queued"] .board-card');
  assert.equal(doneCard.querySelector(".preset-badge")?.textContent, "feature");
  assert.equal(doneCard.querySelector(".preset-badge")?.getAttribute("title"), "Pipeline: feature");
  assert.equal(queuedCard.querySelector(".preset-badge")?.textContent, "deploy");
  assert.equal(queuedCard.querySelector(".preset-badge")?.getAttribute("title"), "Pipeline: deploy");
  assert.ok(queuedCard.querySelector('.source[data-source="trigger"] svg'), "trigger source renders its icon");
  assert.equal(queuedCard.querySelector('.source[data-source="trigger"]')?.getAttribute("title"), "Trigger");

  // List view column header says Pipeline and reads pipeline || preset || agent.
  await act(async () => [...document.querySelectorAll(".range button")].find(btn => btn.textContent === "List").click());
  assert.equal(document.querySelector("table.jobs thead th.job-preset")?.textContent, "Pipeline");
  assert.deepEqual([...document.querySelectorAll("table.jobs tbody td.job-preset")].map(td => td.textContent), ["deploy", "feature"]);
});

test("Jobs empty state renders structured panel with role-aware New job CTA, Automations link, and API pointer", { timeout: 30000 }, async context => {
  const { cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");

  for (const role of ["admin", "member"]) {
    await act(async () => root.render(React.createElement(JobsPage, { tickets: [], runners: [], loaded: true, role })));
    const panel = document.querySelector("section.panel.jobs-empty");
    assert.ok(panel, `${role} sees structured jobs-empty panel`);
    assert.match(panel.textContent, /No jobs yet/);
    assert.match(panel.textContent, /POST \/machinist\/run/);
    assert.ok(panel.querySelector('a[href="#/new"]'), `${role} sees New job CTA`);
    assert.ok(panel.querySelector('a[href="#/automations"]'), `${role} sees Automations link`);
  }

  await act(async () => root.render(React.createElement(JobsPage, { tickets: [], runners: [], loaded: true, role: "viewer" })));
  const viewerPanel = document.querySelector("section.panel.jobs-empty");
  assert.ok(viewerPanel, "viewer sees structured jobs-empty panel");
  assert.equal(document.querySelector('a[href="#/new"]'), null, "viewer must not see New job CTA");
  assert.ok(viewerPanel.querySelector('a[href="#/automations"]'), "viewer still sees Automations pointer");
  assert.match(viewerPanel.textContent, /POST \/machinist\/run/);
});

test("Board shows the GitHub backlog: Blocked with why, Queued with NEXT UP, and Do this next", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  const posted = [];
  let backlog = { repo: "acme/app", queued: [{ number: 11, title: "First", next: true }, { number: 12, title: "Second" }], blocked: [{ number: 20, title: "Waits", reason: "blocked by #11", blocked_by: [11] }], human: [{ number: 30, title: "Hands on", reason: "held: ready-for-human" }, { number: 25, title: "Mine", reason: "claimed by me", claimed: true }] };
  globalThis.fetch = dom.window.fetch = async (path, options = {}) => {
    const reply = body => ({ ok: true, status: 200, json: async () => body });
    if (path === "/api/v1/backlog/next") {
      posted.push(JSON.parse(options.body));
      backlog = { ...backlog, queued: [{ number: 12, title: "Second", next: true, priority: true }, { number: 11, title: "First" }] };
      return reply({ backlogs: [backlog] });
    }
    if (path === "/api/v1/backlog") return reply({ backlogs: [backlog] });
    return reply({ tickets: [], total: 0 });
  };
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  const old = { ...makeTicket(1, { state: "done", minutesAgo: 72 * 60 }), title: "Old job" };
  const fresh = { ...makeTicket(2, { state: "done", minutesAgo: 5 }), title: "Fresh job" };
  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  await act(async () => root.render(React.createElement(JobsPage, { tickets: [old, fresh], runners: [], loaded: true })));

  await eventually(() => assert.equal(document.querySelectorAll('[aria-labelledby="board-queued"] .issue-card').length, 2));
  const blocked = document.querySelector('[aria-labelledby="board-blocked"] .issue-card');
  assert.match(blocked.textContent, /Blocked by #11/);
  assert.match(blocked.textContent, /blocked by #11/);
  const human = document.querySelector('[aria-labelledby="board-human"] .issue-card');
  assert.match(human.textContent, /held: ready-for-human/);
  assert.equal(human.dataset.state, "human");
  assert.equal(human.querySelector(".do-next"), null, "a ticket that needs a human can't be done next");
  const heads = [...document.querySelectorAll(".board-column-head .board-column-name")].map(el => el.textContent);
  assert.deepEqual(heads.slice(0, 3), ["Blocked", "Needs a human", "Queued"]);
  const humanColumn = [...document.querySelector('[aria-labelledby="board-human"] .board-cards').children];
  assert.deepEqual(humanColumn.map(el => el.classList.contains("board-subhead") ? "Claimed" : el.querySelector("a")?.textContent),
    [humanColumn[0].querySelector("a")?.textContent, "Claimed", humanColumn[2].querySelector("a")?.textContent]);
  assert.match(humanColumn[2].textContent, /claimed by me/, "a claimed ticket sits under Claimed, after the rest");
  const queued = [...document.querySelectorAll('[aria-labelledby="board-queued"] .issue-card')];
  assert.equal(queued[0].querySelector(".next-up-pill")?.textContent, "NEXT UP");
  assert.equal(queued[1].querySelector(".next-up-pill"), null);

  const doneTitles = () => [...document.querySelectorAll('[aria-labelledby="board-done"] .board-card-title')].map(el => el.textContent);
  assert.deepEqual(doneTitles(), ["Fresh job"], "a job done 72 hours ago is hidden");
  await act(async () => document.querySelector(".board-show-hidden").click());
  assert.deepEqual(doneTitles(), ["Fresh job", "Old job"]);

  await act(async () => queued[1].querySelector(".do-next").click());
  await eventually(() => assert.equal(document.querySelector('[aria-labelledby="board-queued"] .issue-card .board-card-title')?.textContent, "Second"));
  assert.deepEqual(posted, [{ repo: "acme/app", number: 12 }]);
});

test("Bypass block lets a queued issue through while the pull request queue drains, and only then", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  const posted = [];
  let draining = true;
  let backlog = { repo: "acme/app", queued: [{ number: 11, title: "First" }, { number: 12, title: "Second" }], blocked: [], human: [] };
  globalThis.fetch = dom.window.fetch = async (path, options = {}) => {
    const reply = body => ({ ok: true, status: 200, json: async () => body });
    if (path === "/api/v1/backlog/bypass") {
      posted.push(JSON.parse(options.body));
      backlog = { ...backlog, queued: [backlog.queued[0], { ...backlog.queued[1], bypass: true, next: true }] };
    }
    if (path === "/api/v1/fleet/drain") {
      if (options.method === "DELETE") draining = false;
      return reply({ on: draining });
    }
    if (path.startsWith("/api/v1/backlog")) return reply({ backlogs: [backlog], draining });
    return reply({ tickets: [], total: 0 });
  };
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  await act(async () => root.render(React.createElement(JobsPage, { tickets: [], runners: [], loaded: true })));

  const column = () => document.querySelector('[aria-labelledby="board-queued"]');
  const cards = () => [...column().querySelectorAll(".issue-card")];
  const bypass = card => [...card.querySelectorAll("button")].find(button => button.textContent.trim() === "Bypass block");
  await eventually(() => assert.ok(cards().length === 2 && cards().every(bypass), "each queued issue can be let through"));
  assert.match(column().querySelector(".board-stopped").textContent, /drain/i);

  await act(async () => bypass(cards()[1]).click());
  await eventually(() => assert.equal(cards()[0].querySelector(".next-up-pill")?.textContent, "NEXT UP"));
  assert.deepEqual(posted, [{ repo: "acme/app", number: 12 }]);
  assert.equal(cards()[0].querySelector(".board-card-title").textContent, "Second", "what starts next is on top");
  assert.equal(bypass(cards()[0]), undefined, "it is already let through");
  assert.ok(bypass(cards()[1]), "the other still waits");
  assert.ok(cards()[0].querySelector(".do-next"), "its place in the queue is a separate choice");
});

test("a Needs you card whose pull request waits for your ok approves it from the board at the commit shown", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });
  const head = "e0d8c4d3".padEnd(40, "0");
  const posts = [];
  globalThis.fetch = dom.window.fetch = async (path, options = {}) => {
    if (options.method === "POST") {
      posts.push([path, JSON.parse(options.body)]);
      return new Response(JSON.stringify({ queued: true }), { status: 202 });
    }
    if (path === "/api/v1/merge-queue") {
      return new Response(JSON.stringify({ configured: true, view: { next: [], held: [{ n: 4510, head, needs_ok: ["a decision in deploystate.go"] }] } }), { status: 200 });
    }
    return new Response("{}", { status: 404 });
  };
  const held = labels => ({ ...makeTicket(1, { state: "waiting", minutesAgo: 1 }), title: "Held for an ok", pr_number: 4510, pr_state: "open", pr_labels: labels });
  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");

  await act(async () => root.render(React.createElement(JobsPage, { tickets: [held(["queue:done", "needs-martyn"])], runners: [], loaded: true, role: "viewer" })));
  await act(() => new Promise(resolve => setTimeout(resolve, 40)));
  assert.equal(document.querySelector(".board-card-approve"), null, "a viewer is offered no ok");

  await act(async () => root.render(React.createElement(JobsPage, { tickets: [held(["queue:done", "needs-martyn"])], runners: [], loaded: true, role: "admin" })));
  const card = () => document.querySelector('[aria-labelledby="board-needs_you"] .board-card');
  await eventually(() => assert.ok(card().querySelector('button[aria-label="Approve #4510"]')));
  const click = button => act(async () => button.dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));
  await click(card().querySelector('button[aria-label="Approve #4510"]'));
  assert.match(card().querySelector(".board-card-ask").textContent, /deploystate\.go/, "it shows what the ok is for before it is given");
  assert.equal(posts.length, 0, "one click only asks");
  await click(card().querySelector('button[aria-label="Give your ok to #4510 at e0d8c4d3"]'));
  assert.deepEqual(posts, [["/api/v1/merge-queue/4510/ok", { sha: head }]]);
  assert.match(card().querySelector('.board-card-approve[role="status"]').textContent, /Approved at e0d8c4d3/);

  await act(async () => root.render(React.createElement(JobsPage, { tickets: [held(["queue:done", "needs-martyn", "martyn-ok"])], runners: [], loaded: true, role: "admin" })));
  assert.deepEqual([...document.querySelectorAll('[aria-labelledby="board-merge_queue"] .board-card-title')].map(el => el.textContent), ["Held for an ok"], "once the ok lands it waits to merge");
});

test("a proposal is approved or rejected, and a question answered, from its card", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });
  const posts = [];
  globalThis.fetch = dom.window.fetch = async (path, options = {}) => {
    if (options.method !== "POST") return new Response("{}", { status: 404 });
    posts.push([path, JSON.parse(options.body)]);
    return new Response("{}", { status: 200 });
  };
  const failed = (n, ask) => ({ ...makeTicket(n, { state: "failed", minutesAgo: 1 }), doctor: { what: "stopped", for_person: ask.title }, ask });
  const step = failed(1, { id: "a1", kind: "proposal", title: "Ship line 12 before its lab run?", why: "No test can show it.", effect: "The pull request lists it.", commands: ["/factory ship-unproven 12 the lab run follows"], class: "ship-unproven:lab", class_label: "lab runs" });
  const question = failed(2, { id: "q1", kind: "question", title: "Keep the old field?", options: ["Keep it", "Remove it"] });
  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  const render = role => act(async () => root.render(React.createElement(JobsPage, { tickets: [step, question], runners: [], loaded: true, role })));
  const card = n => [...document.querySelectorAll('[aria-labelledby="board-needs_you"] .board-card')].find(el => el.querySelector(".board-card-why").textContent === [step, question][n - 1].ask.title);
  const press = (n, words) => act(async () => [...card(n).querySelectorAll("button")].find(el => el.textContent === words).dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));

  await render("viewer");
  assert.equal(document.querySelector(".board-card-approve"), null, "a viewer is offered no answer");

  await render("admin");
  await press(1, "Approve");
  assert.equal(posts.length, 0, "one press only shows what it does");
  assert.match(card(1).textContent, /\/factory ship-unproven 12 the lab run follows/, "the exact command is on the card");
  await act(async () => card(1).querySelector('input[type="checkbox"]').click());
  await press(1, "Approve and go on");
  assert.deepEqual(posts.pop(), [`/api/v1/tickets/${step.id}/decision`, { ask: "a1", decision: "approve", standing: true }]);
  assert.match(card(1).querySelector('[role="status"]').textContent, /Approved/);

  await press(2, "Remove it");
  assert.equal(posts.length, 0);
  await press(2, "Send and go on");
  assert.deepEqual(posts.pop(), [`/api/v1/tickets/${question.id}/decision`, { ask: "q1", decision: "answer", reason: "Remove it" }]);
});

for (const { name, component, path, what, turnsOff = false } of [
  { name: "Turbo mode", component: "Turbo", path: "/api/v1/fleet/turbo", what: /Sonnet instead of pi.*by martyn/ },
  { name: "Drain PR queue mode", component: "DrainQueue", path: "/api/v1/fleet/drain", what: /starts no new work.*On since .*by martyn/ },
  { name: "Antigravity", component: "Antigravity", path: "/api/v1/fleet/skip-agy", what: /next choice.*Off since .*by martyn/, turnsOff: true },
]) test(`the board switches ${name} on and off, and a viewer only sees it once it is switched`, { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });
  let on = false;
  const switched = [];
  globalThis.fetch = dom.window.fetch = async (url, options = {}) => {
    if (url !== path) return new Response("{}", { status: 404 });
    if (options.method === "PUT" || options.method === "DELETE") {
      switched.push(options.method);
      on = options.method === "PUT";
    }
    return new Response(JSON.stringify({ on, by: "martyn", at: new Date().toISOString() }), { status: 200 });
  };
  const Switch = (await server.ssrLoadModule("/src/fleet-switch.jsx"))[component];
  const toggle = () => document.querySelector('[role="switch"]');
  const click = () => act(async () => toggle().dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));

  await act(async () => root.render(React.createElement(Switch, { key: "viewer", canRun: false })));
  await act(() => new Promise(resolve => setTimeout(resolve, 40)));
  assert.equal(toggle(), null, "a viewer sees no switch nobody has touched");

  await act(async () => root.render(React.createElement(Switch, { key: "admin", canRun: true })));
  await eventually(() => assert.equal(toggle()?.getAttribute("aria-checked"), String(turnsOff)));
  assert.equal(toggle().getAttribute("aria-label"), name);
  assert.equal(toggle().dataset.switched, undefined);
  await click();
  await eventually(() => assert.equal(toggle().getAttribute("aria-checked"), String(!turnsOff)));
  assert.equal(toggle().dataset.switched, "true", "a switched one stands out");
  assert.match(toggle().textContent, turnsOff ? /Off$/ : /On$/);
  assert.match(toggle().title, what);
  await click();
  await eventually(() => assert.equal(toggle().getAttribute("aria-checked"), String(turnsOff)));
  assert.deepEqual(switched, ["PUT", "DELETE"]);

  on = true;
  await act(async () => root.render(React.createElement(Switch, { key: "viewer again", canRun: false })));
  await eventually(() => assert.equal(toggle()?.disabled, true, "a viewer sees it is switched, and can't switch it"));
});
