import React, { useEffect, useState } from "react";
import { Ban, Check, CircleAlert, CirclePause, Clock3, LoaderCircle, X } from "lucide-react";
import { cn } from "@/lib/utils";
import { stateLabels } from "./jobs.js";
export { relativeTime } from "./time.js";

const glyphs = {
  queued: [Clock3, ""],
  running: [LoaderCircle, "pill-info"],
  waiting: [CirclePause, "pill-warning"],
  waiting_for_ci: [LoaderCircle, "pill-info"],
  waiting_for_credit: [Clock3, "pill-info"],
  waiting_for_tests: [Clock3, "pill-info"],
  needs_you: [CircleAlert, "pill-warning"],
  sent_back: [CircleAlert, "pill-danger"],
  in_merge_queue: [Clock3, "pill-info"],
  done: [Check, "pill-success"],
  failed: [X, "pill-danger"],
  cancelled: [Ban, ""],
};

export function State({ value }) {
  const [Icon, tone] = glyphs[value] || glyphs.cancelled;
  return <span className={cn("pill", tone)}>
    <Icon className={cn("size-3.5", (value === "running" || value === "waiting_for_ci") && "state-working")} aria-hidden="true" />
    <span>{stateLabels[value] || value}</span>
  </span>;
}

// useNow is the time, updated every second while active, so an elapsed time
// counts up on screen.
export function useNow(active) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!active) return undefined;
    setNow(Date.now());
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [active]);
  return now;
}

