import React, { useEffect, useRef, useState } from "react";
import { ListEnd, Zap } from "lucide-react";
import { api, SignedOutError } from "./api.js";
import { relativeTime } from "./display.jsx";

const pollMillis = 10000;

// Turbo is turbo mode's switch. While it is on, each step that starts runs on
// Sonnet where it would have run on pi; a step already running carries on.
export function Turbo(props) {
  return <FleetSwitch {...props} path="/api/v1/fleet/turbo" label="Turbo" name="Turbo mode" icon={Zap}
    what="Turbo mode runs each new step on Sonnet instead of pi. Steps already running carry on." />;
}

// DrainQueue is drain PR queue mode's switch. While it is on, dispatch starts
// no new work but what a person lets through ("Bypass block"), so the pull
// requests already open can merge. onSwitched hears a click's result at once.
export function DrainQueue(props) {
  return <FleetSwitch {...props} path="/api/v1/fleet/drain" label="Drain PR queue" name="Drain PR queue mode" icon={ListEnd}
    what="Drain PR queue mode starts no new work: no tickets, gremlins or epic refactors. Jobs already on the board, their fixes and merge conflicts carry on." />;
}

// FleetSwitch is one switch for the whole fleet. A viewer sees it only while
// it is on, and can't switch it.
function FleetSwitch({ path, label, name, icon: Icon, what, canRun, onSwitched, onSignedOut }) {
  const [state, setState] = useState(null);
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
      return api(path)
        .then(got => { if (!stopped && at === switches.current && typeof got?.on === "boolean") setState(got); })
        .catch(failure => { if (!stopped && failure instanceof SignedOutError) signedOut.current?.(); });
    };
    load();
    const timer = setInterval(load, pollMillis);
    return () => { stopped = true; clearInterval(timer); };
  }, [path]);

  async function toggle() {
    switches.current += 1;
    setSending(true);
    setError("");
    try {
      const got = await api(path, { method: state.on ? "DELETE" : "PUT" });
      setState(got);
      onSwitched?.(got.on);
    } catch (failure) {
      if (failure instanceof SignedOutError) return signedOut.current?.();
      setError(failure.message);
    } finally {
      switches.current += 1;
      setSending(false);
    }
  }

  if (!state || (!canRun && !state.on)) return null;
  const since = state.on && state.at ? ` On since ${relativeTime(state.at)}${state.by ? `, by ${state.by}` : ""}.` : "";
  return <>
    {error && <span className="form-error" role="alert">{label} didn't switch: {error}</span>}
    <button type="button" className="fleet-switch" role="switch" aria-checked={state.on} aria-label={name} title={`${what}${since}`} onClick={toggle} disabled={!canRun || sending}>
      <Icon className="size-3.5" aria-hidden="true" />{label}<span className="fleet-switch-state">{state.on ? "On" : "Off"}</span>
    </button>
  </>;
}
