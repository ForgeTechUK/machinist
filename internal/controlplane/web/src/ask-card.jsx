import React, { useState } from "react";
import { Check, LoaderCircle, MessageSquareReply, X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { api, SignedOutError } from "./api.js";
import { decisionLabel } from "./jobs.js";
import { jobHref } from "./routes.js";
import { relativeTime } from "./display.jsx";

const sentWords = {
  approve: "Approved. The job goes on from here.",
  answer: "Answered. The job goes on with your answer.",
  reject: "Rejected. The job stays as it is.",
};

// AskCard answers what a failed job asks, from its card or its page. The first
// press opens what it would do, and only the second sends it, so nothing is
// approved by a stray tap or unread. The control plane refuses an answer to an
// ask that has changed since it was shown.
export function AskCard({ ticketID, ask, onDone, onSignedOut }) {
  const [step, setStep] = useState("");
  const [text, setText] = useState("");
  const [standing, setStanding] = useState(false);
  const [busy, setBusy] = useState(false);
  const [sent, setSent] = useState("");
  const [error, setError] = useState("");
  const proposal = ask.kind === "proposal";

  function open(next, words = "") {
    setStep(next);
    setText(words);
    setStanding(false);
    setError("");
  }

  async function send(event) {
    event.preventDefault();
    setBusy(true);
    setError("");
    try {
      const reason = text.trim();
      await api(`/api/v1/tickets/${encodeURIComponent(ticketID)}/decision`, {
        method: "POST",
        body: { ask: ask.id, decision: step, ...(reason && { reason }), ...(step === "approve" && standing && { standing }) },
      });
      setSent(step);
      onDone?.();
    } catch (failure) {
      if (failure instanceof SignedOutError) return onSignedOut?.();
      setError(failure.message);
    } finally {
      setBusy(false);
    }
  }

  if (sent) return <p className="board-card-approve" role="status"><Check className="size-3.5" aria-hidden="true" />{sentWords[sent]}</p>;
  if (!step) {
    return <div className="board-card-approve">
      <div className="board-card-approve-buttons">
        {proposal
          ? <>
            <Button size="sm" onClick={() => open("approve")} aria-label={`Approve: ${ask.title}`}><Check className="size-3.5" aria-hidden="true" />Approve</Button>
            <Button variant="outline" size="sm" onClick={() => open("reject")} aria-label={`Reject: ${ask.title}`}><X className="size-3.5" aria-hidden="true" />Reject</Button>
          </>
          : (ask.options || []).map(option => <Button key={option} variant="outline" size="sm" className="ask-option" onClick={() => open("answer", option)}>{option}</Button>)}
        <Button variant="ghost" size="sm" onClick={() => open("answer")} aria-label={`Answer in words: ${ask.title}`}><MessageSquareReply className="size-3.5" aria-hidden="true" />{proposal || ask.options?.length ? "Something else" : "Answer"}</Button>
      </div>
    </div>;
  }
  const words = {
    approve: { send: "Approve and go on", field: "Add a note (optional)" },
    reject: { send: "Reject", field: "Why not? (optional)" },
    answer: { send: "Send and go on", field: "Your answer" },
  }[step];
  return <form className="board-card-approve" onSubmit={send} aria-label={ask.title}>
    {step === "approve" && <>
      {ask.why && <p className="board-card-ask">{ask.why}</p>}
      {ask.effect && <p className="board-card-ask"><strong>What it does: </strong>{ask.effect}</p>}
      {ask.commands?.length > 0 && <ul className="ask-commands" aria-label="What you approve, exactly">{ask.commands.map(command => <li key={command}><code>{command}</code></li>)}</ul>}
      {ask.class && <label className="ask-standing"><input type="checkbox" checked={standing} onChange={event => setStanding(event.target.checked)} disabled={busy} />Do the same next time for {ask.class_label}</label>}
    </>}
    {step === "reject" && <p className="board-card-ask">Nothing runs. The job stays failed, with your reason on it.</p>}
    <textarea className="field-control ask-text" rows={2} value={text} onChange={event => setText(event.target.value)} placeholder={words.field} aria-label={words.field} disabled={busy} autoFocus={step === "answer"} />
    {error && <p className="form-error" role="alert">{error}</p>}
    <div className="board-card-approve-buttons">
      <Button type="submit" size="sm" disabled={busy || (step === "answer" && !text.trim())}>{busy && <LoaderCircle className="size-3.5 state-working" aria-hidden="true" />}{words.send}</Button>
      <Button variant="ghost" size="sm" onClick={() => open("")} disabled={busy}>Back</Button>
    </div>
  </form>;
}

// DecisionList shows answers already given: who gave each, when, and what it
// let happen. One that stands for later jobs can be stopped here.
export function DecisionList({ decisions, showJob = false, canStop = false, onStopped, onSignedOut }) {
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  async function stop(id) {
    setBusy(id);
    setError("");
    try {
      await api(`/api/v1/decisions/${encodeURIComponent(id)}/standing`, { method: "DELETE" });
      await onStopped?.(id);
    } catch (failure) {
      if (failure instanceof SignedOutError) return onSignedOut?.();
      setError(failure.message);
    } finally {
      setBusy("");
    }
  }
  return <>
    {error && <p className="form-error" role="alert">{error}</p>}
    <ul className="decision-list">
      {decisions.map(one => <li key={one.id} data-decision={one.decision}>
        <div className="decision-main">
          <p><strong>{decisionLabel(one)}</strong> {one.title}</p>
          {one.reason && <p className="ticket-meta">{one.reason}</p>}
          {one.commands?.length > 0 && <ul className="ask-commands">{one.commands.map(command => <li key={command}><code>{command}</code></li>)}</ul>}
          <p className="ticket-meta">{one.by}, <time dateTime={one.at}>{relativeTime(one.at)}</time>{showJob && <> on <a href={jobHref(one.ticket_id)}>this job</a> in {one.repo}</>}{one.standing && <>. Holds for {one.class_label} from now on.</>}</p>
        </div>
        {one.standing && canStop && <Button variant="outline" size="sm" onClick={() => stop(one.id)} disabled={Boolean(busy)} aria-label={`Ask me again about ${one.class_label}`}>{busy === one.id && <LoaderCircle className="size-3.5 state-working" aria-hidden="true" />}Ask me again</Button>}
      </li>)}
    </ul>
  </>;
}
