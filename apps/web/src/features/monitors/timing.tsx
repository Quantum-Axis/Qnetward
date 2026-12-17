"use client";

import type { CheckTiming, MonitorCheck } from "@/lib/types";

// Fixed order and colors: the order the stages happen in.
const stages: { key: keyof CheckTiming; label: string; short: string; color: string; help: string }[] = [
  { key: "dns_ms", label: "DNS lookup", short: "DNS", color: "#338ced", help: "Finding the address behind the name" },
  { key: "connect_ms", label: "Connect", short: "connecting", color: "#e76624", help: "Opening the connection; grows with distance and packet loss" },
  { key: "tls_ms", label: "TLS handshake", short: "TLS", color: "#00a888", help: "Agreeing on encryption" },
  { key: "wait_ms", label: "Server", short: "the server", color: "#d28e05", help: "From the request until the first byte of the answer" },
  { key: "download_ms", label: "Download", short: "the download", color: "#e24d8b", help: "Reading the rest of the answer" },
];

function median(values: number[]) {
  if (!values.length) return 0;
  const sorted = [...values].sort((a, b) => a - b);
  const mid = Math.floor(sorted.length / 2);
  return sorted.length % 2 ? sorted[mid] : (sorted[mid - 1] + sorted[mid]) / 2;
}

const ms = (v: number) => (v > 0 && v < 1 ? "<1 ms" : `${v < 10 && v > 0 ? v.toFixed(1) : Math.round(v)} ms`);

function timed(checks: MonitorCheck[]) {
  const all = checks.filter((c): c is MonitorCheck & { timing: CheckTiming } => Boolean(c.timing));
  const last = all.at(-1);
  if (!last) return null;
  const before = all.slice(0, -1).filter((c) => c.ok);
  const now = last.timing;
  const total = stages.reduce((sum, s) => sum + now[s.key], 0);
  const usual = Object.fromEntries(stages.map((s) => [s.key, median(before.map((c) => c.timing[s.key]))])) as CheckTiming;
  return { now, total, usual, compared: before.length >= 5 };
}

/** What most of the last response time was spent on, for one line of text. */
export function slowestStage(checks: MonitorCheck[]) {
  const t = timed(checks);
  if (!t || t.total <= 0) return null;
  const top = stages.reduce((a, b) => (t.now[b.key] > t.now[a.key] ? b : a));
  return t.now[top.key] / t.total >= 0.5 ? `mostly ${top.short}` : null;
}

/** The last check's response time split into its stages, beside what each usually takes. */
export function TimingBreakdown({ checks }: { checks: MonitorCheck[] }) {
  const t = timed(checks);
  if (!t) return <p className="mt-3 text-xs text-[var(--lp-subtle)]">The next check shows where the time goes.</p>;
  const { now, total, usual, compared } = t;
  // The stage that grew the most, when it grew enough to matter.
  const grown = compared
    ? stages.filter((s) => now[s.key] > usual[s.key] * 2 && now[s.key] - usual[s.key] > 50).sort((a, b) => now[b.key] - usual[b.key] - (now[a.key] - usual[a.key]))[0]
    : undefined;
  return (
    <div className="mt-3 rounded-lg border border-[var(--lp-border)] bg-white/[0.015] px-3 py-3">
      <div className="flex h-2.5 gap-[2px] overflow-hidden rounded-[4px]" role="img" aria-label={`Last check: ${stages.map((s) => `${s.label} ${ms(now[s.key])}`).join(", ")}`}>
        {stages.map((s) =>
          now[s.key] > 0 ? (
            <span key={s.key} title={`${s.label}: ${ms(now[s.key])}`} className="h-full min-w-[2px] hover:opacity-80" style={{ background: s.color, flexGrow: now[s.key], flexBasis: 0 }} />
          ) : null,
        )}
      </div>
      <table className="mt-3 w-full text-xs">
        <thead>
          <tr className="text-left text-[var(--lp-subtle)]">
            <th className="pb-1 font-normal">Stage</th>
            <th className="pb-1 text-right font-normal">Last check</th>
            <th className="pb-1 text-right font-normal">Usually</th>
          </tr>
        </thead>
        <tbody>
          {stages.map((s) => (
            <tr key={s.key} title={s.help}>
              <td className="py-0.5">
                <span className="mr-2 inline-block h-2 w-2 rounded-[2px]" style={{ background: s.color }} aria-hidden="true" />
                {s.label}
              </td>
              <td className="lp-mono py-0.5 text-right">{ms(now[s.key])}</td>
              <td className="lp-mono py-0.5 text-right text-[var(--lp-subtle)]">{compared ? ms(usual[s.key]) : "—"}</td>
            </tr>
          ))}
          <tr className="text-[var(--lp-muted)]">
            <td className="pt-1">Total</td>
            <td className="lp-mono pt-1 text-right">{ms(total)}</td>
            <td className="lp-mono pt-1 text-right text-[var(--lp-subtle)]">{compared ? ms(stages.reduce((sum, s) => sum + usual[s.key], 0)) : "—"}</td>
          </tr>
        </tbody>
      </table>
      {grown ? (
        <p className="mt-2 text-xs text-[#fcd34d]">
          {grown.label} took {ms(now[grown.key])}, up from the usual {ms(usual[grown.key])}. {grown.help}.
        </p>
      ) : null}
    </div>
  );
}
