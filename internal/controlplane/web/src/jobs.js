// The UI speaks in job states, distinguishing waiting gates and pr_ready ("Needs you" or "Waiting for CI") from green Done.
export const stateLabels = {
  queued: "Queued",
  running: "Running",
  waiting: "Waiting",
  waiting_for_ci: "Waiting for CI",
  waiting_for_credit: "Waiting for credit",
  waiting_for_tests: "Waiting for tests",
  needs_you: "Needs you",
  sent_back: "Sent back",
  in_merge_queue: "Waiting to merge",
  done: "Done",
  failed: "Failed",
  cancelled: "Cancelled",
};

// isWaitingForCI reports whether a pr_ready ticket is waiting on CI checks to
// auto-merge rather than held for human review. A JSON-encoded ship.Watch with
// an empty or absent hold means Machinist will merge once checks pass.
export function isWaitingForCI(ticket) {
  const watch = shippingOf(ticket);
  return Boolean(watch) && !watch.hold;
}

// shippingHold is why Machinist's own merge gate held a pr_ready job's pull
// request for a person, or "" when it didn't.
export function shippingHold(ticket) {
  const hold = shippingOf(ticket)?.hold;
  return typeof hold === "string" ? hold : "";
}

function shippingOf(ticket) {
  if (ticket?.state !== "pr_ready" || typeof ticket.shipping !== "string" || !ticket.shipping) return null;
  try {
    const parsed = JSON.parse(ticket.shipping);
    return parsed && typeof parsed === "object" && !Array.isArray(parsed) ? parsed : null;
  } catch {
    return null;
  }
}

// parkedOn is what a parked job waits for, "credit" (a model's) or "tests"
// (that run elsewhere), and the step it resumes from; null when it isn't
// parked. Machinist resumes it by itself, so it needs no one.
export function parkedOn(ticket) {
  const [, on, step] = (ticket?.state === "waiting" && /^(credit|tests):(.+)$/.exec(ticket.gate?.step || "")) || [];
  return step ? { on, step } : null;
}

// jobState maps a ticket to its UI state. A working job is running once a
// runner holds it, and queued until then. A waiting job is paused at a human
// approval gate, or waiting_for_credit or waiting_for_tests when parked. A pr_ready job waiting on CI checks to auto-merge shows as
// waiting_for_ci. One whose pull request carries merge-queue labels shows where
// those put it: sent_back or in_merge_queue (Waiting to merge). Only one held
// for a person shows as needs_you rather than green done. The merge queue's
// view, when given, counts an ok the queue holds (see queueOk).
export function jobState(ticket, running = false, queue = null) {
  switch (ticket?.state) {
    case "working": return running ? "running" : "queued";
    case "waiting": {
      const parked = parkedOn(ticket);
      return parked ? `waiting_for_${parked.on}` : "waiting";
    }
    case "pr_ready": {
      if (isWaitingForCI(ticket)) return "waiting_for_ci";
      const column = prColumn(ticket, queue);
      return column === "merge_queue" ? "in_merge_queue" : column;
    }
    case "done": return "done";
    case "cancelled": return "cancelled";
    default: return "failed";
  }
}

export function isFinished(state) {
  return ["needs_you", "sent_back", "in_merge_queue", "done", "failed", "cancelled"].includes(state);
}

const prStateLabels = { open: "Open", merged: "Merged", closed: "Closed" };

// prState is what Machinist last read about the job's pull request on GitHub:
// Open, Merged or Closed. A job from before Machinist tracked it says nothing.
export function prState(ticket) {
  return ticket?.pr_number ? prStateLabels[ticket.pr_state] || "" : "";
}

// prSummary is the pull request's number and state, such as "#12 · Merged".
export function prSummary(ticket) {
  if (!ticket?.pr_number) return "";
  const state = prState(ticket);
  return state ? `#${ticket.pr_number} · ${state}` : `#${ticket.pr_number}`;
}

// noPullRequest is what a job without a pull request shows in its place. One
// still going may open one yet; one that ended never will.
export function noPullRequest(state) {
  return isFinished(state) ? "None" : "None yet";
}

export function prLink(ticket) {
  return ticket?.pr_number ? `https://github.com/${ticket.repo}/pull/${ticket.pr_number}` : "";
}

// The jobs a runner holds now.
export function runningTickets(runners = []) {
  return new Set(runningJobs(runners).keys());
}

// What each running job is doing, by its job ID: the step it is on, when that
// step started, and the last action its agent named.
export function runningJobs(runners = []) {
  return new Map(runners.flatMap(runner => (runner.jobs || []).map(job => [job.ticket_id, job])));
}

// The newest job first, as the run API lists them.
export function newestFirst(tickets = []) {
  return [...tickets].sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at) || (a.id < b.id ? 1 : -1));
}

export function formatDuration(milliseconds) {
  if (!Number.isFinite(milliseconds) || milliseconds < 0) return "";
  const seconds = Math.floor(milliseconds / 1000);
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m ${seconds % 60}s`;
  return `${Math.floor(minutes / 60)}h ${minutes % 60}m`;
}

// The board's columns, left to right in the order work flows. Sent back sits
// before Running because its jobs are on their way back into a runner, ahead
// of anything else queued. Queued jobs run oldest first, so the next to run is
// on top. Running and ended jobs show the latest first. Done holds at most
// boardDoneLimit ended jobs so long history stays in the paginated List view.
export const boardDoneLimit = 20;
export const listPageSize = 50;

export const boardColumns = [
  { key: "blocked", label: "Blocked" },
  { key: "human", label: "Needs a human" },
  { key: "queued", label: "Queued" },
  { key: "sent_back", label: "Sent back" },
  { key: "running", label: "Running" },
  { key: "needs_you", label: "Needs you" },
  { key: "merge_queue", label: "Waiting to merge" },
  { key: "done", label: "Done" },
];

// The merge queue's labels for a pull request it has handed back: red in its
// batch, conflicting with main, or having its conflict resolved.
const sentBackLabels = ["queue:failed", "queue:conflict", "queue:resolving"];

const labelsOf = ticket => (Array.isArray(ticket?.pr_labels) ? ticket.pr_labels : []);

// unansweredAsk is a needs-<name> label that no <name>-ok label answers.
const unansweredAsk = labels => labels.find(name => /^needs-./.test(name) && !labels.includes(`${name.slice("needs-".length)}-ok`)) || "";

// isSentBack reports whether the merge queue has handed the job's open pull
// request back to be fixed. That holds while the labels say so, whatever the
// job is doing: its fix run is queued or running, or the factory is resolving
// a conflict.
export function isSentBack(ticket) {
  if (!ticket?.pr_number || ticket.pr_state === "merged" || ticket.pr_state === "closed") return false;
  return labelsOf(ticket).some(name => sentBackLabels.includes(name));
}

// prColumn says where a finished job's pull request stands, from the labels a
// merge queue puts on it: sent back (see sentBackLabels), held for a person
// (needs-<name>), or waiting to merge. Sent back comes first: the factory fixes
// it before anyone's ok can count. A needs- label that the person's <name>-ok
// label answers holds nothing. A pull request outside the merge queue, such as
// a factory fix or retro, waits to merge too, since the scheduled review merges
// or closes those, unless Machinist's own merge gate held it for a person.
// An ok the merge queue holds for the head answers a needs- label too, since
// an ok given through the queue (the board's Approve) adds no label.
export function prColumn(ticket, queue = null) {
  if (!ticket?.pr_number) return "needs_you";
  const labels = labelsOf(ticket);
  if (labels.some(name => sentBackLabels.includes(name))) return "sent_back";
  if (unansweredAsk(labels) && !queueOk(ticket, queue)) return "needs_you";
  if (!labels.some(name => name.startsWith("queue:")) && shippingHold(ticket)) return "needs_you";
  return "merge_queue";
}

// failedColumn says where a failed job goes. One whose doctor proposed a step
// needs you, to approve or reject it. One whose pull request the merge
// queue still has, and hasn't sent back, stands where the pull request does:
// what the job failed on no longer holds it up. One marked for a person
// (ask-person) needs you. One with an open pull request, or a question the
// doctor asked that nobody has gone through yet, is sent back: the factory's
// sweep answers it and reruns it, or marks it for a person. One with nothing
// left to do is done.
export function failedColumn(ticket, queue = null) {
  if (ticket.pr_state === "merged" || ticket.pr_state === "closed") return "done";
  if (jobAsk(ticket)?.kind === "proposal") return "needs_you";
  const labels = labelsOf(ticket);
  if (ticket.pr_number && labels.includes("queue:done") && !labels.includes("queue:hold") && !isSentBack(ticket)) return prColumn(ticket, queue);
  if (personAsk(ticket)) return "needs_you";
  return ticket.pr_number || ticket.doctor?.needs_you === true ? "sent_back" : "done";
}

// personAsk is the question a failed job was marked with for a person, or "".
export function personAsk(ticket) {
  const ask = ticket?.state === "failed" ? ticket.doctor?.for_person : "";
  return typeof ask === "string" ? ask.trim() : "";
}

// jobAsk is what a failed job asks a person, for the card that answers it, or
// null: a proposal to approve or reject, or a question.
export function jobAsk(ticket) {
  const ask = ticket?.state === "failed" ? ticket.ask : null;
  return ask && typeof ask.id === "string" && typeof ask.title === "string" && ask.title ? ask : null;
}

const decisionLabels = { approved: "Approved:", rejected: "Rejected:", answered: "Answered:", overruled: "Overruled by the doctor:" };

// decisionLabel names what was decided, and says when an earlier answer
// decided it.
export function decisionLabel(decision) {
  return decision?.under_id ? "Approved as before:" : decisionLabels[decision?.decision] || "Decided:";
}

// queueLabel is the pull request's merge-queue label that placed its card: why
// it was sent back, whose ok it waits for, or where it sits in the queue.
export function queueLabel(ticket) {
  const labels = labelsOf(ticket);
  return labels.find(name => sentBackLabels.includes(name)) || unansweredAsk(labels) || labels.find(name => name.startsWith("queue:")) || "";
}

// queueAsk is the merge queue's entry for a job's pull request when it waits
// for the person's ok and nothing else, so a card can offer the ok: its head
// commit (the ok is given at exactly that commit) and what it needs a person
// for. It is null when the queue isn't asking, or the pull request isn't in it.
export function queueAsk(ticket, queue) {
  if (!ticket?.pr_number || isSentBack(ticket) || prColumn(ticket, queue) !== "needs_you") return null;
  const pr = queueEntry(ticket, queue);
  const asks = Array.isArray(pr?.needs_ok) ? pr.needs_ok.filter(one => typeof one === "string" && one.trim()) : [];
  if (!asks.length || typeof pr.head !== "string" || !/^[0-9a-f]{40}$/.test(pr.head)) return null;
  return { n: Number(pr.n), head: pr.head, asks };
}

// queueEntry is the merge queue's entry for the job's pull request, from any
// of its lists, or null.
function queueEntry(ticket, queue) {
  if (!ticket?.pr_number || !queue || typeof queue !== "object") return null;
  for (const list of ["next", "held", "waiting", "queue"]) {
    const found = (Array.isArray(queue[list]) ? queue[list] : []).find(one => Number(one?.n) === Number(ticket.pr_number));
    if (found) return found;
  }
  return null;
}

// queueOk reports whether the merge queue holds an ok for the pull request's
// head and asks nothing more of anyone.
export function queueOk(ticket, queue) {
  const pr = queueEntry(ticket, queue);
  if (!pr || (Array.isArray(pr.needs_ok) && pr.needs_ok.some(one => typeof one === "string" && one.trim()))) return false;
  return Boolean(pr.approval && typeof pr.approval === "object" && pr.approval.sha && pr.approval.sha === pr.head);
}

// capMeter reads dispatch's count of jobs in flight: how many are live
// against the cap, and how many wait on the merge queue or a person.
export function capMeter(backlogs = []) {
  for (const one of Array.isArray(backlogs) ? backlogs : []) {
    const f = one?.in_flight;
    if (f && Number.isFinite(f.live) && Number.isFinite(f.cap)) {
      return { live: f.live, cap: f.cap, mergeQueue: f.merge_queue || 0, waiting: f.waiting_on_a_person || 0 };
    }
  }
  return null;
}

// dispatchStopped is why the last dispatch started nothing, such as a red main
// or drain PR queue mode, or "" when nothing stopped it.
export function dispatchStopped(backlogs = []) {
  const one = (Array.isArray(backlogs) ? backlogs : []).find(one => typeof one?.stopped === "string" && one.stopped);
  return one ? one.stopped : "";
}

// Done hides what ended more than doneHideAfter ago, unless asked to show it.
export const doneHideAfter = 48 * 60 * 60 * 1000;

export function boardOf(tickets = [], running = new Set(), { doneLimit = boardDoneLimit, now = Date.now(), showHidden = false, queue = null } = {}) {
  const columns = Object.fromEntries(boardColumns.map(column => [column.key, []]));
  for (const ticket of tickets) {
    const state = jobState(ticket, running.has(ticket.id), queue);
    const bucket = state === "failed"
      ? failedColumn(ticket, queue)
      : isSentBack(ticket) && state !== "done" && state !== "cancelled"
      ? "sent_back"
      : state === "waiting_for_ci"
      ? "running"
      : state === "waiting_for_credit" || state === "waiting_for_tests"
      ? "queued"
      : state === "waiting"
        // A gate with a pull request (waiting on the merge queue's batch,
        // say) goes where its labels put it; one without needs a person.
        ? (ticket.pr_number ? prColumn(ticket, queue) : "needs_you")
        : state === "needs_you" || state === "sent_back" || state === "in_merge_queue"
        ? prColumn(ticket, queue)
        : state === "queued" || state === "running"
          ? state
          : "done";
    columns[bucket].push({ ticket, state });
  }
  const at = (job, field) => Date.parse(job.ticket[field]) || 0;
  columns.queued.sort((a, b) => at(a, "created_at") - at(b, "created_at"));
  columns.running.sort((a, b) => at(b, "updated_at") - at(a, "updated_at"));
  columns.needs_you.sort((a, b) => at(b, "updated_at") - at(a, "updated_at"));
  // A sent-back job whose fix is running comes first, then the rest oldest
  // first, the order the runners take them back in.
  columns.sent_back.sort((a, b) => Number(b.state === "running") - Number(a.state === "running") || at(a, "updated_at") - at(b, "updated_at"));
  columns.merge_queue.sort((a, b) => at(b, "updated_at") - at(a, "updated_at"));
  columns.done.sort((a, b) => at(b, "updated_at") - at(a, "updated_at"));
  const doneTotal = columns.done.length;
  if (doneLimit > 0 && columns.done.length > doneLimit) {
    columns.done = columns.done.slice(0, doneLimit);
  }
  const recent = columns.done.filter(job => now - at(job, "updated_at") <= doneHideAfter);
  const doneHidden = columns.done.length - recent.length;
  if (!showHidden) columns.done = recent;
  return { ...columns, doneTotal, doneHidden };
}

// backlogLink is an issue's page on GitHub. Only a GitHub link is followed, so
// stored text can never become script.
export function backlogLink(repo, item) {
  const url = typeof item?.url === "string" ? item.url : "";
  if (/^https:\/\/github\.com\//i.test(url)) return url;
  return repo && item?.number ? `https://github.com/${repo}/issues/${item.number}` : "";
}

// backlogOf flattens the backlogs the factory reported into the board's three
// columns: queued issues in the order they will be taken, the next up first,
// blocked ones (they clear by themselves) and those that need a human, with why. Each card carries its repository.
export function backlogOf(backlogs = []) {
  const queued = [];
  const blocked = [];
  const human = [];
  for (const one of Array.isArray(backlogs) ? backlogs : []) {
    const repo = one?.repo || "";
    for (const item of one?.queued || []) if (item?.number) queued.push({ ...item, repo });
    for (const item of one?.blocked || []) if (item?.number) blocked.push({ ...item, repo });
    for (const item of one?.human || []) if (item?.number) human.push({ ...item, repo });
  }
  queued.sort((a, b) => Number(Boolean(b.next)) - Number(Boolean(a.next)));
  const byIssue = (a, b) => a.repo.localeCompare(b.repo) || a.number - b.number;
  blocked.sort(byIssue);
  human.sort(byIssue);
  return { queued, blocked, human };
}

// The backlog is GitHub issues, so it shows only with no state filter and
// with no source filter or the GitHub one.
export function showsBacklog({ source = "", quick = "" } = {}) {
  return !quick && (!source || source === "github");
}

// failureReason is why a failed job stopped: the last thing Machinist said on it.
export function failureReason(entries = []) {
  return entries.findLast(entry => entry.kind === "message")?.body || "";
}

// linkParts splits text into plain runs and web links, so the links can be
// clicked. A full stop, comma or bracket at a link's end is left as text.
const linkPattern = /https?:\/\/[^\s<>"]+/g;
export function linkParts(text = "") {
  const parts = [];
  let at = 0;
  for (const match of text.matchAll(linkPattern)) {
    const href = match[0].replace(/[.,;:!?)\]}'"]+$/, "");
    if (match.index > at) parts.push({ text: text.slice(at, match.index) });
    parts.push({ href });
    at = match.index + href.length;
  }
  if (at < text.length) parts.push({ text: text.slice(at) });
  return parts;
}

// Where a job came from, as the API names it: the web app, the run API, a
// schedule, or a tracker such as Linear. A tracker added later shows its own
// name until it gets a label here.
export const sourceLabels = {
  web: "Web",
  api: "API",
  schedule: "Schedule",
  trigger: "Trigger",
  linear: "Linear",
  jira: "Jira",
  github: "GitHub",
  slack: "Slack",
};

const sourceOrder = Object.keys(sourceLabels);

export function sourceLabel(source) {
  if (!source) return "Unknown";
  return sourceLabels[source] || source.charAt(0).toUpperCase() + source.slice(1);
}

// sourceLink is the original issue or message, if the job has one. Only a web
// link is followed, so stored text can never become script.
export function sourceLink(ticket) {
  const link = ticket?.source_url || "";
  return /^https?:\/\//i.test(link) ? link : "";
}

// issueRef is the number of the issue a job was made from, such as "#3911" or
// Linear's "ENG-158". Jobs from a tracker often carry it only in their link.
// A job with no issue, such as a scheduled one, has none.
export function issueRef(ticket) {
  if (ticket?.issue_number) return `#${ticket.issue_number}`;
  const link = sourceLink(ticket);
  const github = link.match(/^https?:\/\/github\.com\/[^/]+\/[^/]+\/issues\/(\d+)(?:[/?#]|$)/i);
  if (github) return `#${github[1]}`;
  return link.match(/^https?:\/\/linear\.app\/[^/]+\/issue\/([A-Z][A-Z0-9]*-\d+)(?:[/?#]|$)/i)?.[1].toUpperCase() || "";
}

// sourceLinkText names where a job's original lives, for its link: "Open in
// Linear", "Open in GitHub", or the site's own name.
const siteNames = { "linear.app": "Linear", "github.com": "GitHub", "atlassian.net": "Jira", "slack.com": "Slack" };
export function sourceLinkText(link) {
  let host;
  try { host = new URL(link).hostname.replace(/^www\./, ""); } catch { return "Open the original"; }
  const site = Object.keys(siteNames).find(name => host === name || host.endsWith(`.${name}`));
  return `Open in ${site ? siteNames[site] : host}`;
}

// orderSources deduplicates source names and keeps known ones first in a fixed
// order, so the filter's options do not move about as jobs arrive.
export function orderSources(sources = []) {
  const found = new Set(sources.filter(Boolean));
  const rank = source => sourceOrder.includes(source) ? sourceOrder.indexOf(source) : sourceOrder.length;
  return [...found].sort((a, b) => rank(a) - rank(b) || a.localeCompare(b));
}

// sourcesOf lists the sources the jobs came from, known ones first in a fixed
// order, so the filter's options do not move about as jobs arrive.
export function sourcesOf(tickets = []) {
  return orderSources(tickets.map(ticket => ticket.source));
}

// The quick filters above the jobs. "Needs a person" covers jobs waiting at a
// human approval gate as well as jobs whose pull request waits for review.
export const quickFilters = [
  { key: "running", label: "Running" },
  { key: "done", label: "Done" },
  { key: "failed", label: "Failed" },
  { key: "needs_person", label: "Needs a person" },
  { key: "cancelled", label: "Cancelled" },
];

const quickFilterStates = {
  running: "running",
  done: "done,pr_ready",
  failed: "failed",
  needs_person: "pr_ready,waiting",
  cancelled: "cancelled",
};

// ticketsPath builds the /api/v1/tickets query for either the capped Board
// view or a paginated List page.
export function ticketsPath({ view = "board", source = "", quick = "", page = 0, pageSize = listPageSize, doneLimit = boardDoneLimit, hideQuiet = false } = {}) {
  const params = new URLSearchParams();
  if (source) params.set("source", source);
  if (hideQuiet) params.set("hide_quiet", "1");
  if (quick && quickFilterStates[quick]) params.set("state", quickFilterStates[quick]);
  if (view === "board") {
    params.set("view", "board");
    params.set("done_limit", String(doneLimit));
  } else {
    params.set("limit", String(pageSize));
    params.set("offset", String(Math.max(0, page) * pageSize));
  }
  return `/api/v1/tickets?${params.toString()}`;
}

// paginationOf computes 1-based page numbers, item bounds, and button states
// for a paginated list response.
export function paginationOf({ total = 0, offset = 0, count = 0, pageSize = listPageSize, hasMore } = {}) {
  const safeSize = Math.max(1, pageSize);
  const safeOffset = Math.max(0, offset);
  const totalPages = Math.max(1, Math.ceil(total / safeSize));
  const page = Math.min(totalPages, Math.floor(safeOffset / safeSize) + 1);
  const start = count === 0 ? 0 : safeOffset + 1;
  const end = safeOffset + count;
  const hasPrev = safeOffset > 0;
  const hasNext = typeof hasMore === "boolean" ? hasMore : end < total;
  return { page, totalPages, start, end, total, hasPrev, hasNext };
}

export function matchesQuick(ticket, running, quick) {
  if (!quick) return true;
  if (quick === "needs_person") return ticket.state === "pr_ready" || (ticket.state === "waiting" && !parkedOn(ticket));
  if (quick === "done") return ticket.state === "done" || ticket.state === "pr_ready";
  return jobState(ticket, running) === quick;
}

// filterJobs keeps the jobs from one source, in one quick filter. Either may be
// empty, which keeps every job.
export function filterJobs(tickets = [], { source = "", quick = "" } = {}, running = new Set()) {
  return tickets.filter(ticket => (!source || ticket.source === source) && matchesQuick(ticket, running.has(ticket.id), quick));
}

// quickCounts counts the jobs in each quick filter, within a source.
export function quickCounts(tickets = [], source = "", running = new Set()) {
  const counts = Object.fromEntries(quickFilters.map(({ key }) => [key, 0]));
  for (const ticket of filterJobs(tickets, { source }, running)) {
    for (const { key } of quickFilters) if (matchesQuick(ticket, running.has(ticket.id), key)) counts[key]++;
  }
  return counts;
}

// prChip is what a job's pull request chip shows: its number, its state on
// GitHub, and where it links. A job without a pull request has none.
export function prChip(ticket) {
  if (!ticket?.pr_number) return null;
  const state = prStateLabels[ticket.pr_state] ? ticket.pr_state : "";
  return { number: ticket.pr_number, state, label: prState(ticket), href: prLink(ticket) };
}

const mergeGateRiskLabels = {
  low: "Low",
  medium: "Medium",
  high: "High",
};

const mergeGateDecisionLabels = {
  approve: "Approved",
  human_review: "Human review",
};

// mergeGateRisk returns the normalized risk level and display label when the
// ticket carries a known merge-gate risk ("low", "medium", or "high").
export function mergeGateRisk(ticket) {
  const level = typeof ticket?.merge_gate_risk === "string" ? ticket.merge_gate_risk.trim().toLowerCase() : "";
  if (!mergeGateRiskLabels[level]) return null;
  return { level, label: mergeGateRiskLabels[level] };
}

// mergeGateDecision returns the normalized decision value and display label
// when the ticket carries a known merge-gate decision ("approve" or "human_review").
export function mergeGateDecision(ticket) {
  const value = typeof ticket?.merge_gate_decision === "string" ? ticket.merge_gate_decision.trim().toLowerCase() : "";
  if (!mergeGateDecisionLabels[value]) return null;
  return { value, label: mergeGateDecisionLabels[value] };
}

// mergeGate returns the structured merge-gate verdict on a ticket, or null when
// no merge-gate fields are present.
export function mergeGate(ticket) {
  const decision = mergeGateDecision(ticket);
  const risk = mergeGateRisk(ticket);
  const reason = typeof ticket?.merge_gate_reason === "string" ? ticket.merge_gate_reason.trim() : "";
  if (!decision && !risk && !reason) return null;
  return { decision, risk, reason };
}

// lastDispatch is the newest run of the automation that reports the backlog:
// when, whether it is running, failed or fine, and its job. Before any run
// has, it falls back to when the backlog was written. Null before either.
export function lastDispatch(backlogs = []) {
  let newest = null;
  for (const one of Array.isArray(backlogs) ? backlogs : []) {
    const run = one?.last_run;
    const at = run?.updated_at || one?.generated_at;
    if (!Number.isFinite(Date.parse(at))) continue;
    if (newest && Date.parse(newest.at) >= Date.parse(at)) continue;
    const state = !run ? "done" : run.state === "working" ? "running" : run.state === "failed" || run.state === "cancelled" ? "failed" : "done";
    newest = { at, state, id: run?.id || "" };
  }
  return newest;
}

// runningByHarness counts the agents running now on each harness, across
// every runner, busiest first: [{ harness, count }]. It counts the harness a
// step actually chose, so a fallback counts as what it ran on.
export function runningByHarness(runners = []) {
  const counts = new Map();
  for (const runner of runners || []) {
    for (const job of runner?.jobs || []) {
      const harness = job?.running_agent?.harness;
      if (harness) counts.set(harness, (counts.get(harness) || 0) + 1);
    }
  }
  return [...counts].map(([harness, count]) => ({ harness, count })).sort((a, b) => b.count - a.count || a.harness.localeCompare(b.harness));
}

// creditOf reads what the runners said about their harnesses' credit: each
// harness out of credit with the latest time it comes back on any runner
// (soonest back first), and the reduced slots when a runner is down to them.
export function creditOf(runners = [], now = Date.now()) {
  const out = new Map();
  let reduced = 0;
  for (const runner of runners || []) {
    for (const [harness, until] of Object.entries(runner?.out || {})) {
      const at = Date.parse(until);
      if (!harness || !Number.isFinite(at) || at <= now) continue;
      out.set(harness, Math.max(out.get(harness) || 0, at));
    }
    if (Number.isInteger(runner?.reduced) && runner.reduced > 0) reduced += runner.reduced;
  }
  return {
    out: [...out].map(([harness, until]) => ({ harness, until })).sort((a, b) => a.until - b.until || a.harness.localeCompare(b.harness)),
    reduced,
  };
}

const doctorActions = {
  retry: "Retry",
  factory_bug: "Factory fix",
  file_forge_issue: "Filed an issue",
  relabel_queue_done: "Back to the merge queue",
  ask: "Your call",
  propose: "Your call",
  overrule: "Overruled a check",
  none: "Nothing to do",
};

// whyNeedsYou is the "Why this needs you" panel for a job: what its doctor
// (the pipeline's on_failure hook) said about its latest failure, or, for a
// pull request the merge queue holds for a person, what the queue asks.
// Null when there is nothing to say.
export function whyNeedsYou(ticket, queue = null) {
  const doctor = ticket?.doctor && typeof ticket.doctor === "object" ? ticket.doctor : null;
  if (doctor) {
    const action = doctor.action && typeof doctor.action === "object" ? doctor.action : {};
    const text = value => (typeof value === "string" ? value.trim() : "");
    return {
      what: text(doctor.what),
      needsYou: doctor.needs_you === true,
      why: text(doctor.why) || text(action.why),
      action: doctorActions[action.kind] || text(action.kind),
      ask: text(doctor.for_person) || text(action.question),
      outcome: text(doctor.outcome),
      model: text(doctor.model),
      fallback: doctor.fallback === true,
    };
  }
  if (!ticket?.pr_number || jobState(ticket) !== "needs_you") return null;
  const prs = queue ? [...(queue.next || []), ...(queue.held || [])] : [];
  const pr = prs.find(one => Number(one?.n) === Number(ticket.pr_number));
  const asks = Array.isArray(pr?.needs_ok) ? pr.needs_ok.filter(one => typeof one === "string" && one.trim()) : [];
  if (asks.length) {
    return { what: "The merge queue holds this pull request for your ok.", needsYou: true, why: asks.join("; "), action: "Your call", ask: "", outcome: "", model: "", fallback: false };
  }
  return null;
}
