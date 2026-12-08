// ForgeStruck: helpers for the Merge queue page, kept apart from React so the
// tests can run them.

export const forgePR = n => `https://github.com/ForgeTechUK/Forge/pull/${n}`;

// batchLine says what is in CI, after the batch's own link.
export function batchLine(inCI, now = Date.now()) {
  if (!inCI) return "Nothing in CI.";
  const minutes = Math.max(0, Math.round((now - Date.parse(inCI.started)) / 60000));
  const count = (inCI.prs || []).length;
  return `in CI for ${minutes} min, carrying ${count} pull request${count === 1 ? "" : "s"}.`;
}

// batchItems are the cards of the batch in CI: the feed's, or bare numbers
// from an older feed.
export function batchItems(inCI) {
  if (!inCI) return [];
  if (inCI.items?.length) return inCI.items;
  return (inCI.prs || []).map(n => ({ n, title: "" }));
}

// historyStatus is what a card in an ended batch says about itself.
export function historyStatus(batch) {
  return batch.outcome === "merged" ? "Merged" : `In batch ${batch.n}: ${batch.outcome}`;
}

// took is how long an ended batch ran, in minutes.
export function took(batch) {
  const ms = Date.parse(batch.ended) - Date.parse(batch.started);
  if (!(ms >= 0)) return "";
  const m = Math.round(ms / 60000);
  return m >= 60 ? `${Math.floor(m / 60)} h ${m % 60} min` : `${m} min`;
}

// canOK says whether Martyn's ok would count for a pull request: it waits
// for it at its current head.
export function canOK(pr) {
  return Boolean(pr?.head && pr.needs_ok?.length);
}

// queueSummary is the page's subtitle.
export function queueSummary(view) {
  if (!view) return "";
  const next = view.next?.length || 0;
  const held = view.held?.length || 0;
  const merged = (view.history || []).filter(b => b.outcome === "merged").length;
  return `${next} waiting, ${held} held back, ${merged} of the last ${(view.history || []).length} batches merged`;
}
