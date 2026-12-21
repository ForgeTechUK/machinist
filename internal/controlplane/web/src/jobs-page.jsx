import React, { useCallback, useEffect, useRef, useState } from "react";
import { Check, ChevronLeft, ChevronRight, CirclePause, LoaderCircle, Columns3, List, Lock, Plus, RefreshCw, Rows3, UserRound } from "lucide-react";
import { Button } from "@/components/ui/button";
import { ErrorBanner } from "@/components/ui/error-banner";
import { Select } from "@/components/ui/select";
import { AgentBadges } from "./agent-badge.jsx";
import { HarnessMark } from "./harness-mark.jsx";
import { api, SignedOutError } from "./api.js";
import { State, relativeTime, useNow } from "./display.jsx";
import {
  backlogLink, backlogOf, capMeter, lastDispatch, queueLabel, runningByHarness, creditOf, boardColumns, boardDoneLimit, boardOf, filterJobs, formatDuration, jobState, listPageSize,
  mergeGateRisk, newestFirst, orderSources, paginationOf, queueAsk, quickCounts, quickFilters, runningJobs,
  showsBacklog, sourceLabel, sourcesOf, ticketsPath,
} from "./jobs.js";
import { PRChip } from "./pr-chip.jsx";
import { RiskBadge } from "./risk-badge.jsx";
import { jobHref } from "./routes.js";
import { Source } from "./source-mark.jsx";
import { createStatusLoader } from "./status-loader.js";

const viewKey = "machinist-jobs-view";
const hiddenKey = "machinist-jobs-show-hidden";
const quietKey = "machinist-jobs-show-quiet";
const pollMillis = 2000;
const backlogPollMillis = 15000;

function savedFlag(key) {
  try {
    return localStorage.getItem(key) === "1";
  } catch { return false; }
}

function saveFlag(key, on) {
  try { localStorage.setItem(key, on ? "1" : "0"); } catch { /* The choice lasts for this visit. */ }
}

function savedView() {
  try {
    return localStorage.getItem(viewKey) === "list" ? "list" : "board";
  } catch { return "board"; }
}

function JobRow({ ticket, running }) {
  return <tr>
    <td className="job-title"><a href={jobHref(ticket.id)}>{ticket.title || ticket.id}</a></td>
    <td className="job-detail job-source"><Source source={ticket.source} /></td>
    <td className="job-detail">{ticket.repo}</td>
    <td className="job-detail job-preset">{ticket.pipeline || ticket.preset || ticket.agent}</td>
    <td className="job-pr"><PRChip ticket={ticket} /></td>
    <td className="job-risk"><RiskBadge ticket={ticket} /></td>
    <td><State value={jobState(ticket, running)} /></td>
    <td className="job-updated"><time dateTime={ticket.updated_at}>{relativeTime(ticket.updated_at)}</time></td>
  </tr>;
}

function JobList({ jobs, running, pagination, onPrev, onNext }) {
  const showPagination = pagination && (pagination.totalPages > 1 || pagination.hasPrev || pagination.hasNext);
  return <>
    <div className="list-card"><table className="jobs">
      <thead><tr><th scope="col">Job</th><th scope="col" className="job-detail job-source">Source</th><th scope="col" className="job-detail">Repository</th><th scope="col" className="job-detail job-preset">Pipeline</th><th scope="col" className="job-pr">PR</th><th scope="col" className="job-risk">Risk</th><th scope="col">Status</th><th scope="col" className="job-updated">Updated</th></tr></thead>
      <tbody>{jobs.map(ticket => <JobRow key={ticket.id} ticket={ticket} running={running.has(ticket.id)} />)}</tbody>
    </table></div>
    {showPagination && <nav className="pagination" aria-label="Jobs pages">
      <span className="pagination-summary">Showing {pagination.start}–{pagination.end} of {pagination.total}</span>
      <div className="pagination-controls">
        <Button type="button" variant="outline" size="sm" disabled={!pagination.hasPrev} onClick={onPrev}>
          <ChevronLeft className="size-4" aria-hidden="true" />
          Previous
        </Button>
        <span className="pagination-page">Page {pagination.page} of {pagination.totalPages}</span>
        <Button type="button" variant="outline" size="sm" disabled={!pagination.hasNext} onClick={onNext}>
          Next
          <ChevronRight className="size-4" aria-hidden="true" />
        </Button>
      </div>
    </nav>}
  </>;
}

// NowDoing is the step a running job is on, how long it has been on it, and
// the last thing its agent did.
function NowDoing({ job, now }) {
  const since = Date.parse(job.step_started_at || job.started_at);
  return <div className="board-card-now">
    {job.step && <span className="board-card-step">{job.step}{Number.isFinite(since) && <> · {formatDuration(now - since)}</>}</span>}
    <AgentBadges agents={job.running_agent ? [job.running_agent] : job.agents} />
    {job.action && <span className="board-card-action" title={job.action}>{job.action}</span>}
  </div>;
}

function GateBadge({ ticket }) {
  const gate = ticket?.gate;
  const title = gate?.message
    ? (gate.step ? `Gate (${gate.step}): ${gate.message}` : `Gate: ${gate.message}`)
    : (gate?.step ? `Gate: ${gate.step}` : "Waiting for gate approval");
  return <span className="gate-badge" title={title}>
    <CirclePause className="size-3" aria-hidden="true" />
    <span>Gate</span>
  </span>;
}

// Approve gives the person's ok to a pull request the merge queue holds for
// it, from the card. It asks once more, showing what the queue wants a person
// for and the commit the ok is given at. The queue refuses an ok for any other
// head, so a push after the board loaded is never approved unseen.
function Approve({ ask, onDone, onSignedOut }) {
  const [step, setStep] = useState("idle");
  const [error, setError] = useState("");
  const short = ask.head.slice(0, 8);
  async function approve() {
    setStep("sending");
    setError("");
    try {
      await api(`/api/v1/merge-queue/${ask.n}/ok`, { method: "POST", body: { sha: ask.head } });
      setStep("sent");
      onDone?.();
    } catch (failure) {
      if (failure instanceof SignedOutError) return onSignedOut?.();
      setError(failure.message);
      setStep("confirm");
    }
  }
  if (step === "sent") return <p className="board-card-approve" role="status"><Check className="size-3.5" aria-hidden="true" />Approved at {short}. It moves to Waiting to merge on the queue's next pass.</p>;
  if (step === "idle") {
    return <div className="board-card-approve">
      <Button variant="outline" size="sm" onClick={() => setStep("confirm")} aria-label={`Approve #${ask.n}`}><Check className="size-3.5" aria-hidden="true" />Approve</Button>
    </div>;
  }
  return <div className="board-card-approve" role="group" aria-label={`Approve #${ask.n}`}>
    <p className="board-card-ask">Needs your ok: {ask.asks.join("; ")}</p>
    {error && <p className="form-error" role="alert">{error}</p>}
    <div className="board-card-approve-buttons">
      <Button size="sm" onClick={approve} disabled={step === "sending"} aria-label={`Give your ok to #${ask.n} at ${short}`}>{step === "sending" ? <LoaderCircle className="size-3.5 state-working" aria-hidden="true" /> : <Check className="size-3.5" aria-hidden="true" />}Ok at {short}</Button>
      <Button variant="ghost" size="sm" onClick={() => { setStep("idle"); setError(""); }} disabled={step === "sending"}>Not now</Button>
    </div>
  </div>;
}

function JobCard({ ticket, state, showState, progress, now, ask, onApproved, onSignedOut }) {
  const isGate = state === "waiting";
  const pipelineName = ticket.pipeline || ticket.preset || ticket.agent;
  const hasPipeline = Boolean(pipelineName);
  const hasFooter = showState || isGate || hasPipeline || Boolean(ticket.pr_number) || Boolean(mergeGateRisk(ticket)) || Boolean(queueLabel(ticket));
  return <li className="board-card" data-state={state}>
    <div className="board-card-top">
      <span className="board-card-repo"><Source source={ticket.source} compact /><span>{ticket.repo}</span></span>
      <time dateTime={ticket.updated_at}>{relativeTime(ticket.updated_at)}</time>
    </div>
    <a className="board-card-title" href={jobHref(ticket.id)}>{ticket.title || ticket.id}</a>
    {state === "running" && progress && (progress.step || progress.action) && <NowDoing job={progress} now={now} />}
    {typeof ticket.doctor?.what === "string" && ticket.doctor.what && <p className="board-card-why" title="What the doctor found">{ticket.doctor.what}</p>}
    {hasFooter && <div className="board-card-foot">
      {showState && <State value={state} />}
      {isGate && <GateBadge ticket={ticket} />}
      {hasPipeline && <span className="preset-badge" title={`Pipeline: ${pipelineName}`}>{pipelineName}</span>}
      <PRChip ticket={ticket} />
      {queueLabel(ticket) && <span className="preset-badge queue-badge" title="Merge queue label">{queueLabel(ticket)}</span>}
      <RiskBadge ticket={ticket} />
    </div>}
    {ask && <Approve ask={ask} onDone={onApproved} onSignedOut={onSignedOut} />}
  </li>;
}

// isStale says a claimed ticket may have been left behind: dispatch's reason
// starts "stale claim?" when it has no pull request, or one idle for 48 hours.
// The rest are being built elsewhere, by a Claude thread.
function isStale(item) {
  return typeof item?.reason === "string" && item.reason.startsWith("stale claim?");
}

// IssueCard is a GitHub issue the factory has not started: queued, with a
// NEXT UP pill when the next dispatch takes it, or blocked, with why.
function IssueCard({ item, blocked, human, canRun, onDoNext, pending }) {
  const href = backlogLink(item.repo, item);
  const blockers = Array.isArray(item.blocked_by) ? item.blocked_by.filter(n => Number.isInteger(n) && n > 0) : [];
  const first = !blocked && item.priority && item.next;
  return <li className="board-card issue-card" data-state={human ? "human" : blocked ? "blocked" : "backlog"} data-next={item.next || undefined}>
    <div className="board-card-top">
      <span className="board-card-repo"><Source source="github" compact /><span>{item.repo} #{item.number}</span></span>
      {!blocked && item.next && <span className="next-up-pill">NEXT UP</span>}
      {blocked && (human ? <UserRound className="size-3 issue-lock" aria-label="Needs a human" /> : <Lock className="size-3 issue-lock" aria-label="Blocked" />)}
    </div>
    {href
      ? <a className="board-card-title" href={href} target="_blank" rel="noreferrer">{item.title || `#${item.number}`}</a>
      : <span className="board-card-title">{item.title || `#${item.number}`}</span>}
    {blocked && (item.reason || blockers.length > 0) && <div className="issue-reason">
      {blockers.length > 0 && <span className="issue-blockers">Blocked by {blockers.map((n, i) => <React.Fragment key={n}>{i > 0 && ", "}<a href={`https://github.com/${item.repo}/issues/${n}`} target="_blank" rel="noreferrer">#{n}</a></React.Fragment>)}</span>}
      {item.reason && <span className="issue-why" title={item.reason}>{item.reason}</span>}
    </div>}
    {(item.epic || (!blocked && canRun && !first)) && <div className="board-card-foot">
      {item.epic ? <span className="preset-badge" title={item.epic_title ? `Epic #${item.epic}: ${item.epic_title}` : `Epic #${item.epic}`}>epic #{item.epic}</span> : null}
      {!blocked && canRun && !first && <button type="button" className="do-next" disabled={pending} onClick={() => onDoNext(item)}>{pending ? "Moving…" : "Do this next"}</button>}
    </div>}
  </li>;
}

// JobBoard shows the same jobs as columns, so what is waiting and what is
// running can be read at a glance. Blocked and the foot of Queued are GitHub
// issues not started yet. Done is capped to the 20 most recent jobs, and
// hides what ended more than 48 hours ago unless asked to show it.
// useMergeQueue reads the merge queue's view while the board shows a pull
// request held for someone's ok, so those cards can offer it. Without a merge
// queue service, or for a viewer, it stays null and no card offers anything.
function useMergeQueue(enabled) {
  const [queue, setQueue] = useState(null);
  const [nonce, setNonce] = useState(0);
  useEffect(() => {
    if (!enabled) return undefined;
    let stopped = false;
    const load = () => api("/api/v1/merge-queue").then(got => { if (!stopped) setQueue(got?.configured ? got.view : null); }).catch(() => {});
    load();
    const timer = setInterval(load, 30000);
    return () => { stopped = true; clearInterval(timer); };
  }, [enabled, nonce]);
  return [queue, () => setNonce(value => value + 1)];
}

function JobBoard({ tickets, running, progress, doneTotal, onViewList, backlog, backlogs, canRun, canApprove, onSignedOut, onDoNext, pendingNext, showHidden, onShowHidden }) {
  const ticking = useNow(running.size > 0);
  const now = Math.max(ticking, Date.now());
  const board = boardOf(tickets, running, { doneLimit: boardDoneLimit, now, showHidden });
  const totalDone = typeof doneTotal === "number" ? Math.max(doneTotal, board.done.length + board.doneHidden) : board.doneTotal;
  const cappedDone = totalDone > board.done.length + (showHidden ? 0 : board.doneHidden);
  const issues = backlog || { queued: [], blocked: [], human: [] };
  const issueKey = item => `${item.repo}#${item.number}`;
  const meter = capMeter(backlogs);
  const [queue, reloadQueue] = useMergeQueue(canApprove && board.needs_you.some(job => job.ticket.pr_number));
  return <div className="board-wrap">
    {meter && <p className="cap-meter" role="status">
      <strong>{meter.live} live / {meter.cap}</strong>
      {` · ${meter.mergeQueue} in the merge queue · ${meter.waiting} waiting on a person`}
    </p>}
    <div className="board">
    {boardColumns.map(column => {
      const cards = board[column.key] || [];
      const issueCards = column.key === "blocked" ? issues.blocked : column.key === "human" ? issues.human || [] : column.key === "queued" ? issues.queued : [];
      const count = column.key === "done" ? (showHidden || board.doneHidden === 0 ? totalDone : board.done.length) : cards.length + issueCards.length;
      return <section key={column.key} className="board-column" aria-labelledby={`board-${column.key}`}>
        <h2 id={`board-${column.key}`} className="board-column-head"><span className="board-column-name"><span className="board-dot" data-column={column.key} aria-hidden="true" />{column.label}</span><span className="board-count">{count}</span></h2>
        {cards.length + issueCards.length
          ? <ul className="board-cards">
            {cards.map(job => <JobCard key={job.ticket.id} {...job} showState={column.key === "done" || column.key === "sent_back" || job.state === "waiting_for_ci" || job.state === "waiting_for_credit"} progress={progress.get(job.ticket.id)} now={now} ask={column.key === "needs_you" && canApprove ? queueAsk(job.ticket, queue) : null} onApproved={reloadQueue} onSignedOut={onSignedOut} />)}
            {(column.key === "human" ? issueCards.filter(item => !item.claimed) : issueCards).map(item => <IssueCard key={issueKey(item)} item={item} blocked={column.key === "blocked" || column.key === "human"} human={column.key === "human"} canRun={canRun} onDoNext={onDoNext} pending={pendingNext === issueKey(item)} />)}
            {column.key === "human" && [["Stale claim?", item => item.claimed && isStale(item)], ["Elsewhere", item => item.claimed && !isStale(item)]].map(([label, match]) => issueCards.some(match) && <React.Fragment key={label}>
              <li className="board-subhead" aria-hidden="true">{label}</li>
              {issueCards.filter(match).map(item => <IssueCard key={issueKey(item)} item={item} blocked human canRun={canRun} onDoNext={onDoNext} pending={false} />)}
            </React.Fragment>)}
          </ul>
          : <p className="board-empty">None</p>}
        {column.key === "done" && (cappedDone || board.doneHidden > 0) && <div className="board-column-foot">
          {board.doneHidden > 0
            ? <button type="button" className="board-view-all board-show-hidden" aria-pressed={showHidden} onClick={() => onShowHidden(!showHidden)}>{showHidden ? `Hide ${board.doneHidden} older than 48h` : `Show ${board.doneHidden} hidden`}</button>
            : <span className="board-column-summary">Showing {cards.length} of {totalDone}</span>}
          {cappedDone && <button type="button" className="board-view-all" onClick={onViewList}>View all in List</button>}
        </div>}
      </section>;
    })}
    </div>
  </div>;
}

// JobFilters are the quick filters by state and the filter by source. Each
// quick filter counts the jobs it would show.
function JobFilters({ counts, sources, source, quick, onSource, onQuick, children }) {
  const options = orderSources(source ? [...sources, source] : sources);
  return <div className="job-filters">
    <div className="quick-filters" role="group" aria-label="Show jobs that are">
      <button type="button" className="filter-chip" aria-pressed={!quick} onClick={() => onQuick("")}>All</button>
      {quickFilters.map(({ key, label }) => <button key={key} type="button" className="filter-chip" data-filter={key} aria-pressed={quick === key} onClick={() => onQuick(quick === key ? "" : key)}>
        {label}<span className="filter-chip-count">{counts[key] ?? 0}</span>
      </button>)}
    </div>
    {children}
    <Select className="source-filter" value={source} onChange={onSource} aria-label="Source">
      <option value="">All sources</option>
      {options.map(name => <option key={name} value={name}>{sourceLabel(name)}</option>)}
    </Select>
  </div>;
}

const boardSkeletonCards = [
  [["96px", "80%"]],
  [["94px", "70%"]],
  [["86px", "78%"]],
  [["90px", "76%"]],
  [["92px", "86%"], ["108px", "72%"]],
  [["84px", "82%"], ["96px", "68%"]],
  [["100px", "78%"]],
  [["88px", "84%"], ["104px", "74%"], ["92px", "66%"]],
];

const listSkeletonRows = [
  ["42%", "64px", "108px", "68px"],
  ["34%", "58px", "124px", "76px"],
  ["48%", "70px", "96px", "64px"],
  ["38%", "60px", "116px", "72px"],
  ["44%", "66px", "104px", "68px"],
  ["36%", "56px", "118px", "70px"],
];

function JobsSkeleton({ view }) {
  return <div className="page-skeleton jobs-skeleton" data-view={view} role="status" aria-busy="true">
    <span className="sr-only">Loading jobs</span>
    <div className="job-filters" aria-hidden="true">
      <div className="quick-filters">
        {["46px", "88px", "96px", "72px", "76px", "120px"].map((width, index) => (
          <span key={index} className="skeleton skeleton-chip" style={{ width }} />
        ))}
      </div>
      <span className="skeleton skeleton-source-filter" />
    </div>
    {view === "board"
      ? <div className="board" aria-hidden="true">
        {boardColumns.map((column, colIndex) => <div key={column.key} className="board-column">
          <div className="board-column-head">
            <span className="board-column-name"><span className="board-dot" data-column={column.key} />{column.label}</span>
            <span className="skeleton skeleton-dot" />
          </div>
          <div className="board-cards">
            {boardSkeletonCards[colIndex].map(([repoWidth, titleWidth], cardIndex) => <div key={cardIndex} className="skeleton-board-card">
              <div className="board-card-top">
                <span className="skeleton skeleton-meta" style={{ width: repoWidth }} />
                <span className="skeleton skeleton-meta" style={{ width: "34px" }} />
              </div>
              <span className="skeleton skeleton-title" style={{ width: titleWidth }} />
              <div className="board-card-foot">
                <span className="skeleton skeleton-pill" style={{ width: "60px" }} />
                {cardIndex === 0 && <span className="skeleton skeleton-pill" style={{ width: "54px" }} />}
              </div>
            </div>)}
          </div>
        </div>)}
      </div>
      : <div className="list-card" aria-hidden="true">
        <div className="skeleton-table-head">
          <span className="skeleton skeleton-label skeleton-grow" style={{ maxWidth: "64px" }} />
          <span className="skeleton skeleton-label skeleton-hide-narrow" style={{ width: "56px" }} />
          <span className="skeleton skeleton-label skeleton-hide-narrow" style={{ width: "78px" }} />
          <span className="skeleton skeleton-label skeleton-hide-mobile" style={{ width: "56px" }} />
          <span className="skeleton skeleton-label" style={{ width: "68px" }} />
          <span className="skeleton skeleton-label" style={{ width: "52px" }} />
        </div>
        {listSkeletonRows.map(([titleWidth, sourceWidth, repoWidth, presetWidth], index) => <div key={index} className="skeleton-table-row">
          <span className="skeleton skeleton-title skeleton-grow" style={{ maxWidth: titleWidth }} />
          <span className="skeleton skeleton-meta skeleton-hide-narrow" style={{ width: sourceWidth }} />
          <span className="skeleton skeleton-meta skeleton-hide-narrow" style={{ width: repoWidth }} />
          <span className="skeleton skeleton-meta skeleton-hide-narrow" style={{ width: presetWidth }} />
          <span className="skeleton skeleton-pill skeleton-hide-mobile" style={{ width: "66px" }} />
          <span className="skeleton skeleton-pill" />
          <span className="skeleton skeleton-meta" style={{ width: "44px" }} />
        </div>)}
      </div>}
  </div>;
}

function JobsEmpty({ canRun }) {
  return <section className="panel empty-panel jobs-empty" aria-labelledby="jobs-empty-title">
    <div className="empty-panel-head">
      <Rows3 className="size-5" aria-hidden="true" />
      <h2 id="jobs-empty-title" className="chart-title">No jobs yet</h2>
    </div>
    <p className="page-note">
      {canRun
        ? <>Start a one-off job from a prompt, set up recurring runs on <a href="#/automations">Automations</a>, or trigger jobs via the API with <code>POST /machinist/run</code>.</>
        : <>Jobs started from the web app, <a href="#/automations">Automations</a>, trackers, or <code>POST /machinist/run</code> will appear here.</>}
    </p>
    {canRun && <div className="empty-panel-actions">
      <Button asChild>
        <a href="#/new">
          <Plus className="size-4" aria-hidden="true" />
          New job
        </a>
      </Button>
      <Button asChild variant="outline">
        <a href="#/automations">Automations</a>
      </Button>
    </div>}
  </section>;
}

export function JobsPage({ tickets, runners = [], loaded, error, role = "admin", onSignedOut, onRetry, pageSize = listPageSize, backlogs }) {
  const controlled = tickets !== undefined;
  const [view, setView] = useState(savedView);
  const [showHidden, setShowHidden] = useState(() => savedFlag(hiddenKey));
  const [showQuiet, setShowQuiet] = useState(() => savedFlag(quietKey));
  const [fetchedBacklogs, setFetchedBacklogs] = useState([]);
  const [pendingNext, setPendingNext] = useState("");
  const [nextError, setNextError] = useState("");
  const [source, setSource] = useState("");
  const [quick, setQuick] = useState("");
  const [page, setPage] = useState(0);
  const [fetched, setFetched] = useState({ queryKey: "", view: null, tickets: [], total: 0, offset: 0, hasMore: false, doneTotal: null, counts: null, sources: null, quiet: [] });
  const [quietNames, setQuietNames] = useState([]);
  const [fetchedLoaded, setFetchedLoaded] = useState(false);
  const [fetchedError, setFetchedError] = useState("");
  const [refreshing, setRefreshing] = useState(false);
  const [retrying, setRetrying] = useState(false);
  const onSignedOutRef = useRef(onSignedOut);
  onSignedOutRef.current = onSignedOut;
  const loaderRef = useRef(null);
  const fetchedLoadedRef = useRef(false);
  const viewCacheRef = useRef(new Map());

  const queryKey = `${view}|${source}|${quick}|${page}|${pageSize}|${showQuiet ? "quiet" : ""}`;

  const retryFetch = useCallback(async () => {
    if (!loaderRef.current) return;
    setRetrying(true);
    try {
      await loaderRef.current.refresh();
    } finally {
      setRetrying(false);
    }
  }, []);

  useEffect(() => {
    if (controlled) return undefined;
    let stopped = false;
    let timer;
    let initialDone = false;
    const path = ticketsPath({ view, source, quick, page, pageSize, doneLimit: boardDoneLimit, hideQuiet: !showQuiet });
    const cached = viewCacheRef.current.get(queryKey);
    if (cached) setFetched(cached);
    if (fetchedLoadedRef.current) setRefreshing(true);
    const loader = createStatusLoader({
      request: () => api(path),
      apply: result => {
        if (!initialDone) {
          initialDone = true;
          setRefreshing(false);
        }
        if (result.kind === "success") {
          const data = result.status || {};
          const list = Array.isArray(data.tickets) ? data.tickets : [];
          const total = typeof data.total === "number" ? data.total : list.length;
          const offset = typeof data.offset === "number" ? data.offset : (view === "list" ? page * pageSize : 0);
          if (view === "list" && page > 0 && list.length === 0 && total > 0) {
            setPage(Math.max(0, Math.ceil(total / pageSize) - 1));
            return;
          }
          const snapshot = {
            queryKey,
            view,
            tickets: list,
            total,
            offset,
            hasMore: typeof data.has_more === "boolean" ? data.has_more : offset + list.length < total,
            doneTotal: typeof data.done_total === "number" ? data.done_total : null,
            counts: data.counts || null,
            sources: Array.isArray(data.sources) ? data.sources : null,
            quiet: Array.isArray(data.quiet) ? data.quiet : [],
          };
          viewCacheRef.current.set(queryKey, snapshot);
          fetchedLoadedRef.current = true;
          setFetched(snapshot);
          if (snapshot.quiet.length) setQuietNames(snapshot.quiet);
          setFetchedError("");
          setFetchedLoaded(true);
        } else if (result.message === new SignedOutError().message) {
          onSignedOutRef.current?.();
        } else {
          setFetchedError(result.message);
        }
      },
    });
    loaderRef.current = loader;
    const load = async () => {
      await loader.refresh();
      if (!stopped) timer = window.setTimeout(load, pollMillis);
    };
    load();
    return () => { stopped = true; loaderRef.current = null; loader.cancel(); window.clearTimeout(timer); };
  }, [controlled, queryKey, view, source, quick, page, pageSize, showQuiet]);

  useEffect(() => {
    if (backlogs !== undefined) return undefined;
    let stopped = false;
    let timer;
    const load = async () => {
      try {
        const data = await api("/api/v1/backlog");
        if (!stopped) setFetchedBacklogs(Array.isArray(data?.backlogs) ? data.backlogs : []);
      } catch (failure) {
        if (failure instanceof SignedOutError) onSignedOutRef.current?.();
      }
      if (!stopped) timer = window.setTimeout(load, backlogPollMillis);
    };
    load();
    return () => { stopped = true; window.clearTimeout(timer); };
  }, [backlogs]);

  async function doNext(item) {
    const key = `${item.repo}#${item.number}`;
    setPendingNext(key);
    setNextError("");
    try {
      const data = await api("/api/v1/backlog/next", { method: "POST", body: { repo: item.repo, number: item.number } });
      if (Array.isArray(data?.backlogs)) setFetchedBacklogs(data.backlogs);
    } catch (failure) {
      if (failure instanceof SignedOutError) onSignedOutRef.current?.();
      else setNextError(failure.message);
    } finally {
      setPendingNext("");
    }
  }

  function toggleHidden(next) {
    setShowHidden(next);
    saveFlag(hiddenKey, next);
  }

  function toggleQuiet() {
    setShowQuiet(!showQuiet);
    saveFlag(quietKey, !showQuiet);
    setPage(0);
  }

  const backlog = showsBacklog({ source, quick }) ? backlogOf(backlogs !== undefined ? backlogs : fetchedBacklogs) : { queued: [], blocked: [], human: [] };
  const backlogCount = backlog.queued.length + backlog.blocked.length + backlog.human.length;
  const dispatched = lastDispatch(backlogs !== undefined ? backlogs : fetchedBacklogs);

  const progress = runningJobs(runners);
  const running = new Set(progress.keys());
  const perHarness = runningByHarness(runners);
  const credit = creditOf(runners);

  function choose(next) {
    setView(next);
    setPage(0);
    try { localStorage.setItem(viewKey, next); } catch { /* The choice lasts for this visit. */ }
    if (typeof document !== "undefined") document.documentElement.scrollTop = 0;
  }

  function changeSource(next) {
    setSource(next);
    setPage(0);
  }

  function changeQuick(next) {
    setQuick(next);
    setPage(0);
  }

  function goToPage(next) {
    const maxPage = Math.max(0, pagination.totalPages - 1);
    setPage(Math.min(maxPage, Math.max(0, next)));
    if (typeof document !== "undefined") document.documentElement.scrollTop = 0;
  }

  const isLoaded = controlled ? loaded : fetchedLoaded;
  const pageError = controlled ? error : fetchedError;
  const activeFetched = controlled
    ? null
    : (fetched.queryKey === queryKey ? fetched : (viewCacheRef.current.get(queryKey) || fetched));
  const showRefreshing = !controlled && isLoaded && refreshing;

  let counts;
  let sources;
  let boardTickets;
  let boardDoneTotal;
  let listJobs;
  let pagination;
  let hasAnyJobs;

  if (controlled) {
    const all = tickets;
    counts = quickCounts(all, source, running);
    sources = sourcesOf(all);
    const shown = filterJobs(all, { source, quick }, running);
    boardTickets = shown;
    boardDoneTotal = undefined;
    const ordered = newestFirst(shown);
    const total = ordered.length;
    const maxPage = Math.max(0, Math.ceil(total / pageSize) - 1);
    const currentPage = Math.min(page, maxPage);
    const offset = currentPage * pageSize;
    listJobs = ordered.slice(offset, offset + pageSize);
    pagination = paginationOf({ total, offset, count: listJobs.length, pageSize });
    hasAnyJobs = all.length > 0;
  } else {
    const activeList = activeFetched.tickets;
    counts = activeFetched.counts || quickCounts(activeList, source, running);
    sources = activeFetched.sources || sourcesOf(activeList);
    boardTickets = activeList;
    boardDoneTotal = activeFetched.view === "board" ? activeFetched.doneTotal : undefined;
    const orderedList = newestFirst(activeList);
    listJobs = activeFetched.view === "list" ? orderedList : orderedList.slice(0, pageSize);
    pagination = paginationOf({
      total: activeFetched.total,
      offset: activeFetched.view === "list" ? activeFetched.offset : 0,
      count: listJobs.length,
      pageSize,
      hasMore: activeFetched.view === "list" ? activeFetched.hasMore : activeFetched.total > listJobs.length,
    });
    const totalFromCounts = activeFetched.counts
      ? Object.values(activeFetched.counts).reduce((sum, n) => sum + (n || 0), 0)
      : 0;
    hasAnyJobs = Boolean(source || quick) || activeFetched.total > 0 || activeList.length > 0 || totalFromCounts > 0 || sources.length > 0;
  }

  const canRun = role !== "viewer";
  if (backlogCount > 0) hasAnyJobs = true;
  const shownCount = view === "board" ? boardTickets.length + backlogCount : listJobs.length;
  const coldLoading = !isLoaded && !pageError;

  return <div className="page jobs-page">
    <header className="page-head">
      <div className="page-head-title">
        <h1>Jobs</h1>
        {credit.out.length > 0 && <span className="credit-out" aria-label="Harnesses out of credit">
          {credit.out.map(({ harness, until }) => <span key={harness} className="credit-out-pill" data-harness={harness} title={`${harness} is out of credit; steps run on their next choice until it resets`}><HarnessMark harness={harness} className="agent-badge-mark" />{harness} out until {new Date(until).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}</span>)}
          {credit.reduced > 0 && <span className="credit-out-pill credit-reduced" title="Every paid harness is out, so the runners take less work until one comes back">{credit.reduced} slot{credit.reduced === 1 ? "" : "s"} only</span>}
        </span>}
        {perHarness.length > 0 && <span className="running-harnesses" aria-label="Agents running now, by harness">
          {perHarness.map(({ harness, count }) => <span key={harness} className="running-harness" data-harness={harness} title={`${count} ${harness} agent${count === 1 ? "" : "s"} running`}><HarnessMark harness={harness} className="agent-badge-mark" />{harness}<b>{count}</b></span>)}
        </span>}
        {showRefreshing && <span className="page-refresh" role="status" aria-label="Refreshing Jobs" title="Refreshing"><RefreshCw className="size-3.5 state-working" aria-hidden="true" /></span>}
      </div>
      <div className="page-actions">
        <div className="range" role="group" aria-label="Show jobs as">
          <button type="button" aria-pressed={view === "board"} onClick={() => choose("board")}><Columns3 className="size-3.5" aria-hidden="true" />Board</button>
          <button type="button" aria-pressed={view === "list"} onClick={() => choose("list")}><List className="size-3.5" aria-hidden="true" />List</button>
        </div>
        {canRun && <Button asChild><a href="#/new" title="New job (n)"><Plus className="size-4" aria-hidden="true" />New job</a></Button>}
      </div>
    </header>
    {pageError && <ErrorBanner message={pageError} onRetry={controlled ? onRetry : retryFetch} retrying={retrying} />}
    {nextError && <ErrorBanner message={`Do this next failed: ${nextError}`} />}
    {coldLoading && <JobsSkeleton view={view} />}
    {isLoaded && !hasAnyJobs && !pageError && <JobsEmpty canRun={canRun} />}
    {hasAnyJobs && <JobFilters counts={counts} sources={sources} source={source} quick={quick} onSource={changeSource} onQuick={changeQuick}>
      <div className="board-toggles">
        {dispatched && <a className="last-dispatch" data-state={dispatched.state} href={dispatched.id ? jobHref(dispatched.id) : undefined} title={dispatched.at}>
          {dispatched.state === "running" ? "Dispatching now" : <>Last dispatch{dispatched.state === "failed" && <span className="last-dispatch-failed">Failed</span>} <time dateTime={dispatched.at}>{relativeTime(dispatched.at)}</time></>}
        </a>}
        {!controlled && quietNames.length > 0 && <button type="button" className="filter-chip quiet-toggle" aria-pressed={showQuiet} onClick={toggleQuiet} title={`Jobs from ${quietNames.join(", ")}`}>Show {quietNames.join(", ")} jobs</button>}
      </div>
    </JobFilters>}
    {isLoaded && <div className="page-updating" data-refreshing={showRefreshing || undefined}>
      {hasAnyJobs && shownCount === 0 && <p className="empty">No jobs match these filters. <button type="button" className="link-button" onClick={() => { changeSource(""); changeQuick(""); }}>Show all jobs</button></p>}
      {shownCount > 0 && (view === "board"
        ? <JobBoard tickets={boardTickets} running={running} progress={progress} doneTotal={boardDoneTotal} onViewList={() => choose("list")} backlog={backlog} backlogs={backlogs !== undefined ? backlogs : fetchedBacklogs} canRun={canRun} canApprove={role === "admin"} onSignedOut={onSignedOut} onDoNext={doNext} pendingNext={pendingNext} showHidden={showHidden} onShowHidden={toggleHidden} />
        : <JobList jobs={listJobs} running={running} pagination={pagination} onPrev={() => goToPage(page - 1)} onNext={() => goToPage(page + 1)} />)}
    </div>}
  </div>;
}
