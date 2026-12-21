import React, { useEffect, useRef, useState } from "react";
import { Zap } from "lucide-react";
import { api, SignedOutError } from "./api.js";
import { relativeTime } from "./display.jsx";

const pollMillis = 10000;

// Turbo is turbo mode's switch. While it is on, each step that starts runs on
// Sonnet where it would have run on pi; a step already running carries on. A
// viewer sees it only while it is on, and can't switch it.
export function Turbo({ canRun, onSignedOut }) {
  const [turbo, setTurbo] = useState(null);
  const [sending, setSending] = useState(false);
  const [error, setError] = useState("");
  // switches counts the clicks, so a poll that left before one can't undo it.
  const switches = useRef(0);
  const signedOut = useRef(onSignedOut);
  signedOut.current = onSignedOut;

  useEffect(() => {
    let stopped = false;
    const load = () => {
      const at = switches.current;
      return api("/api/v1/fleet/turbo")
        .then(got => { if (!stopped && at === switches.current && typeof got?.on === "boolean") setTurbo(got); })
        .catch(failure => { if (!stopped && failure instanceof SignedOutError) signedOut.current?.(); });
    };
    load();
    const timer = setInterval(load, pollMillis);
    return () => { stopped = true; clearInterval(timer); };
  }, []);

  async function toggle() {
    switches.current += 1;
    setSending(true);
    setError("");
    try {
      setTurbo(await api("/api/v1/fleet/turbo", { method: turbo.on ? "DELETE" : "PUT" }));
    } catch (failure) {
      if (failure instanceof SignedOutError) return signedOut.current?.();
      setError(failure.message);
    } finally {
      switches.current += 1;
      setSending(false);
    }
  }

  if (!turbo || (!canRun && !turbo.on)) return null;
  const since = turbo.on && turbo.at ? ` On since ${relativeTime(turbo.at)}${turbo.by ? `, by ${turbo.by}` : ""}.` : "";
  const what = `Turbo mode runs each new step on Sonnet instead of pi. Steps already running carry on.${since}`;
  return <>
    {error && <span className="form-error" role="alert">Turbo didn't switch: {error}</span>}
    <button type="button" className="turbo-switch" role="switch" aria-checked={turbo.on} aria-label="Turbo mode" title={what} onClick={toggle} disabled={!canRun || sending}>
      <Zap className="size-3.5" aria-hidden="true" />Turbo<span className="turbo-state">{turbo.on ? "On" : "Off"}</span>
    </button>
  </>;
}
