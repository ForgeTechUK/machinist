import React, { useEffect, useState } from "react";
import { Check, LoaderCircle } from "lucide-react";
import { Button } from "@/components/ui/button";
import { api, SignedOutError } from "./api.js";

// useMergeQueue reads the merge queue's view while a page shows a pull
// request held for someone's ok: the board places a card by the ok the queue
// holds, and a card can offer the ok. Without a merge queue service it stays
// null, and the labels alone decide.
export function useMergeQueue(enabled) {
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

// Approve gives the person's ok to a pull request the merge queue holds for
// it, from the card. It asks once more, showing what the queue wants a person
// for and the commit the ok is given at. The queue refuses an ok for any other
// head, so a push after the board loaded is never approved unseen.
export function Approve({ ask, onDone, onSignedOut }) {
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

