import React, { useCallback, useEffect, useState } from "react";
import { LoaderCircle, RefreshCw } from "lucide-react";
import { api, SignedOutError } from "./api.js";
import { reportFailure, reportLine, reportSrc } from "./reports.js";
import { Button } from "@/components/ui/button";
import { ErrorBanner } from "@/components/ui/error-banner";

const refreshMillis = 15000;

// ReportPage shows one of the control plane's reports (server.reports): the
// page its command last built, framed, with when it was built and a button to
// build it again now.
export function ReportPage({ name, role = "admin", onSignedOut, onChange }) {
  const [state, setState] = useState({ loaded: false, report: null, error: "" });
  const [asking, setAsking] = useState(false);
  const load = useCallback(async () => {
    try {
      const got = await api("/api/v1/reports");
      const report = got.reports.find(r => r.name === name) || null;
      setState({ loaded: true, report, error: "" });
      onChange?.(got.reports);
    } catch (failure) {
      if (failure instanceof SignedOutError) return onSignedOut?.();
      setState(previous => ({ ...previous, loaded: true, error: failure.message }));
    }
  }, [name, onSignedOut, onChange]);
  useEffect(() => {
    load();
    const timer = setInterval(load, refreshMillis);
    return () => clearInterval(timer);
  }, [load]);

  async function rebuild() {
    setAsking(true);
    try {
      const report = await api(`/api/v1/reports/${encodeURIComponent(name)}/refresh`, { method: "POST" });
      setState(previous => ({ ...previous, report, error: "" }));
    } catch (failure) {
      if (failure instanceof SignedOutError) return onSignedOut?.();
      setState(previous => ({ ...previous, error: failure.message }));
    } finally {
      setAsking(false);
    }
  }

  const { loaded, report, error } = state;
  const failed = reportFailure(report);
  const busy = asking || report?.running;
  return <div className="page report-page">
    <header className="page-head runners-head">
      <div className="page-head-main">
        <h1>{report?.title || "Report"}</h1>
        <p className="page-sub">{report ? reportLine(report) : " "}</p>
      </div>
      {report && role !== "viewer" && <div className="page-actions">
        <Button variant="outline" size="sm" onClick={rebuild} disabled={Boolean(busy)} aria-busy={busy || undefined}>
          {busy ? <LoaderCircle className="size-3.5 state-working" aria-hidden="true" /> : <RefreshCw className="size-3.5" aria-hidden="true" />}
          {busy ? "Building" : "Rebuild now"}
        </Button>
      </div>}
    </header>
    {error && <ErrorBanner message={error} onRetry={load} />}
    {failed && <p className="page-warning" role="status">{failed}</p>}
    {!loaded && <p className="page-note" role="status">Loading…</p>}
    {loaded && !report && !error && <p className="page-note">There is no report called {name}. Reports are set in server.reports in the control plane's config.</p>}
    {report && !report.ready && !failed && <p className="page-note" role="status">The first build is on its way. This page shows it as soon as it lands.</p>}
    {report?.ready && <iframe className="report-frame" title={report.title} src={reportSrc(report)} />}
  </div>;
}
