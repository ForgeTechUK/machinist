import { relativeTime } from "./time.js";

// everyLine is how often a report is rebuilt, in words.
export function everyLine(seconds) {
  if (!seconds) return "";
  const minutes = Math.round(seconds / 60);
  if (minutes < 60) return `every ${minutes} minute${minutes === 1 ? "" : "s"}`;
  const hours = Math.round(minutes / 60);
  return `every ${hours} hour${hours === 1 ? "" : "s"}`;
}

// reportLine is the line under a report's title: when the page was last
// built, whether it is being built now, and how often.
export function reportLine(report, now = Date.now()) {
  if (!report) return "";
  const every = everyLine(report.every_seconds);
  const parts = [];
  if (report.running) parts.push(report.ready ? "Rebuilding now" : "Building for the first time");
  else if (report.updated_at) parts.push(`Updated ${relativeTime(report.updated_at, now)}`);
  else parts.push("Not built yet");
  if (every) parts.push(report.after_merge ? `rebuilt after each merge and ${every}` : `rebuilt ${every}`);
  let line = `${parts.join(", ")}.`;
  if (report.queued_for && !report.running) line += ` A batch merged: rebuilding ${untilLine(report.queued_for, now)}.`;
  return line;
}

function untilLine(value, now) {
  const seconds = Math.round((Date.parse(value) - now) / 1000);
  if (!Number.isFinite(seconds) || seconds <= 30) return "shortly";
  const minutes = Math.ceil(seconds / 60);
  return `in ${minutes} minute${minutes === 1 ? "" : "s"}`;
}

// reportFailure says why the last build failed, or "" when it didn't. The
// page keeps showing the last good build.
export function reportFailure(report) {
  if (!report || report.ok || !report.error || report.running) return "";
  const first = report.error.split("\n").find(line => line.trim()) || report.error;
  const when = report.finished_at ? ` ${relativeTime(report.finished_at)}` : "";
  return `The last build failed${when}: ${first.trim()}${report.ready ? " Showing the last good one." : ""}`;
}

// reportSrc is the framed page's address. It changes when a new build lands,
// so the frame reloads then and not on every poll.
export function reportSrc(report) {
  const base = `/reports/${encodeURIComponent(report.name)}/`;
  return report.updated_at ? `${base}?v=${encodeURIComponent(report.updated_at)}` : base;
}
