import React, { useCallback, useEffect, useState } from "react";
import { Check, LoaderCircle, Star } from "lucide-react";
import { api, SignedOutError } from "./api.js";
import { batchItems, batchLine, canOK, forgePR, historyStatus, queueSummary, took } from "./merge-queue.js";
import { relativeTime } from "./display.jsx";
import { Button } from "@/components/ui/button";
import { ErrorBanner } from "@/components/ui/error-banner";

const refreshMillis = 15000;

function PRLink({ n }) {
  return <a href={forgePR(n)} target="_blank" rel="noreferrer">#{n}</a>;
}

// Actions are the buttons on one pull request: priority on or off, and
// Martyn's ok when it would count. They go through this server, which adds
// the merge queue's action token; the queue applies them on its next pass.
function Actions({ pr, canAct, onDone, onSignedOut }) {
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [sent, setSent] = useState("");
  if (!canAct) return null;
  async function act(kind, body = {}) {
    setBusy(kind);
    setError("");
    try {
      await api(`/api/v1/merge-queue/${pr.n}/${kind}`, { method: "POST", body });
      setSent(kind);
      onDone?.();
    } catch (failure) {
      if (failure instanceof SignedOutError) return onSignedOut?.();
      setError(failure.message);
    } finally {
      setBusy("");
    }
  }
  return <span className="runner-actions">
    {error && <span className="form-error" role="alert">{error}</span>}
    {sent && <span className="ticket-meta"><Check className="size-3.5" aria-hidden="true" /> Sent; applies on the queue's next pass</span>}
    {pr.priority
      ? <Button variant="ghost" size="sm" onClick={() => act("unpriority")} disabled={Boolean(busy)} aria-label={`Clear priority on #${pr.n}`}>{busy === "unpriority" ? <LoaderCircle className="size-3.5 state-working" aria-hidden="true" /> : <Star className="size-3.5" aria-hidden="true" />}Clear priority</Button>
      : <Button variant="outline" size="sm" onClick={() => act("priority")} disabled={Boolean(busy)} aria-label={`Prioritise #${pr.n}`}>{busy === "priority" ? <LoaderCircle className="size-3.5 state-working" aria-hidden="true" /> : <Star className="size-3.5" aria-hidden="true" />}Prioritise</Button>}
    {canOK(pr) && <Button variant="outline" size="sm" onClick={() => act("ok", { sha: pr.head })} disabled={Boolean(busy)} aria-label={`Give Martyn's ok to #${pr.n} at ${pr.head.slice(0, 8)}`}>{busy === "ok" ? <LoaderCircle className="size-3.5 state-working" aria-hidden="true" /> : <Check className="size-3.5" aria-hidden="true" />}Give my ok</Button>}
  </span>;
}

function PRRow({ pr, status, canAct, onDone, onSignedOut }) {
  return <li className="runner-row mq-row">
    <span className="runner-name">
      <strong><PRLink n={pr.n} /></strong>
      {pr.priority && <span className="pill pill-warning">Priority</span>}
      <span>{pr.title}</span>
    </span>
    <span className="ticket-meta">{status}</span>
    {pr.preflight && <span className="ticket-meta">Preflight {pr.run_url ? <a href={pr.run_url} target="_blank" rel="noreferrer">{pr.preflight}</a> : pr.preflight}</span>}
    {pr.labels?.length > 0 && <span className="ticket-meta">{pr.labels.join(" ")}</span>}
    {pr.needs_ok?.length > 0 && <span className="ticket-meta">Needs your ok: {pr.needs_ok.join("; ")}</span>}
    <Actions pr={pr} canAct={canAct} onDone={onDone} onSignedOut={onSignedOut} />
  </li>;
}

export function MergeQueuePage({ role = "admin", onSignedOut }) {
  const [state, setState] = useState({ loaded: false, configured: true, view: null, error: "" });
  const load = useCallback(async () => {
    try {
      const got = await api("/api/v1/merge-queue");
      setState({ loaded: true, configured: got.configured, view: got.view || null, error: "" });
    } catch (failure) {
      if (failure instanceof SignedOutError) return onSignedOut?.();
      setState(previous => ({ ...previous, loaded: true, error: failure.message }));
    }
  }, [onSignedOut]);
  useEffect(() => {
    load();
    const timer = setInterval(load, refreshMillis);
    return () => clearInterval(timer);
  }, [load]);
  const { loaded, configured, view, error } = state;
  const canAct = role === "admin";
  return <div className="page runners-page">
    <header className="page-head runners-head">
      <div className="page-head-main">
        <h1>Merge queue</h1>
        <p className="page-sub">{view ? `${queueSummary(view)}. Updated ${relativeTime(view.updated)}.` : " "}</p>
      </div>
    </header>
    {error && <ErrorBanner message={error} onRetry={load} />}
    {loaded && !configured && <p className="page-note">No merge queue service is set. Set MACHINIST_MERGE_QUEUE_URL on the control plane.</p>}
    {!loaded && <p className="page-note" role="status">Loading the merge queue…</p>}
    {view && <>
      <section className="panel" aria-labelledby="mq-ci">
        <h2 id="mq-ci" className="chart-title">In CI</h2>
        {view.in_ci
          ? <>
            <p><a href={forgePR(view.in_ci.pr)} target="_blank" rel="noreferrer"><strong>Batch {view.in_ci.n}, #{view.in_ci.pr}</strong></a> {batchLine(view.in_ci)}</p>
            <ul className="list">{batchItems(view.in_ci).map(pr => <PRRow key={pr.n} pr={pr} status="In this batch" canAct={false} />)}</ul>
          </>
          : <p className="page-note">{batchLine(null)}</p>}
        {view.halves?.length > 0 && <p className="ticket-meta">Halves of a red batch, run first: {view.halves.map(h => h.map(n => `#${n}`).join(", ")).join("; ")}</p>}
      </section>
      <section className="panel" aria-labelledby="mq-next">
        <h2 id="mq-next" className="chart-title">Next, in order</h2>
        {view.next.length === 0 ? <p className="page-note">Nothing waiting.</p>
          : <ul className="list">{view.next.map(pr => <PRRow key={pr.n} pr={pr} status={pr.in_next ? "In the next batch" : pr.why} canAct={canAct} onDone={load} onSignedOut={onSignedOut} />)}</ul>}
      </section>
      <section className="panel" aria-labelledby="mq-held">
        <h2 id="mq-held" className="chart-title">Held back</h2>
        {view.held.length === 0 ? <p className="page-note">Nothing held back.</p>
          : <ul className="list">{view.held.map(pr => <PRRow key={pr.n} pr={pr} status={pr.why} canAct={canAct} onDone={load} onSignedOut={onSignedOut} />)}</ul>}
      </section>
      <section className="panel" aria-labelledby="mq-history">
        <h2 id="mq-history" className="chart-title">Latest batches</h2>
        {view.history.length === 0 ? <p className="page-note">None recorded yet.</p>
          : <ul className="list">{view.history.map(b => <li key={b.n}>
            <p className="runner-row mq-row">
              <span className="runner-name"><a href={forgePR(b.pr)} target="_blank" rel="noreferrer"><strong>Batch {b.n}, #{b.pr}</strong></a></span>
              <span className={b.outcome === "merged" ? "pill pill-success" : "pill pill-warning"}>{b.outcome}</span>
              <span className="ticket-meta">Ended {relativeTime(b.ended)}{took(b) && `, took ${took(b)}`}</span>
            </p>
            <ul className="list">{batchItems(b).map(pr => <PRRow key={pr.n} pr={pr} status={historyStatus(b)} canAct={false} />)}</ul>
          </li>)}</ul>}
      </section>
    </>}
  </div>;
}
