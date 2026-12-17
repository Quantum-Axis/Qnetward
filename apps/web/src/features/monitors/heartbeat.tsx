"use client";

import { useState } from "react";
import { Check, Copy } from "@/components/icons";
import { Field } from "@/components/tools/probe-ui";

const units = [
  { seconds: 60, label: "minutes" },
  { seconds: 3600, label: "hours" },
  { seconds: 86400, label: "days" },
];

const largestUnit = (seconds: number) => [...units].reverse().find((u) => seconds >= u.seconds && seconds % u.seconds === 0);

/** "day", "6 hours", "90 minutes": a period as it reads after "every". */
export function periodLabel(seconds: number) {
  const unit = largestUnit(seconds);
  if (!unit) return `${seconds} seconds`;
  const n = seconds / unit.seconds;
  return n === 1 ? unit.label.slice(0, -1) : `${n} ${unit.label}`;
}

/** The same as a length of time: "1 day". */
export function spanLabel(seconds: number) {
  const label = periodLabel(seconds);
  return /^\d/.test(label) ? label : `1 ${label}`;
}

/** How long a job ran. */
export function runLabel(ms: number) {
  if (ms < 1000) return `${Math.round(ms)} ms`;
  const s = Math.round(ms / 1000);
  if (s < 60) return `${s} s`;
  if (s < 3600) return `${Math.floor(s / 60)} min ${s % 60} s`;
  return `${Math.floor(s / 3600)} h ${Math.floor((s % 3600) / 60)} min`;
}

export function PeriodInput({ label, seconds, onChange, allowZero }: { label: string; seconds: number; onChange: (seconds: number) => void; allowZero?: boolean }) {
  const [unit, setUnit] = useState(() => largestUnit(seconds)?.seconds ?? 60);
  const amount = Math.round(seconds / unit);
  return (
    <Field label={label}>
      <span className="flex gap-1.5">
        <input
          aria-label={label}
          type="number"
          min={allowZero ? 0 : 1}
          className="h-9 min-w-0 flex-1 px-2.5"
          value={amount || (allowZero ? 0 : "")}
          onChange={(e) => onChange((Number(e.target.value) || 0) * unit)}
        />
        <select
          aria-label={`${label}, unit`}
          className="h-9 px-2 text-sm"
          value={unit}
          onChange={(e) => {
            setUnit(Number(e.target.value));
            onChange(amount * Number(e.target.value));
          }}
        >
          {units.map((u) => (
            <option key={u.seconds} value={u.seconds}>
              {u.label}
            </option>
          ))}
        </select>
      </span>
    </Field>
  );
}

function CopyLine({ text, label }: { text: string; label: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <div className="flex items-start gap-2 rounded-md border border-[var(--lp-border)] bg-black/40 px-2.5 py-2">
      <code className="lp-mono min-w-0 flex-1 break-all text-xs text-[var(--lp-text)]">{text}</code>
      <button
        type="button"
        aria-label={`Copy ${label}`}
        className="shrink-0 text-[var(--lp-subtle)] hover:text-[var(--lp-text)]"
        onClick={() =>
          void navigator.clipboard.writeText(text).then(() => {
            setCopied(true);
            setTimeout(() => setCopied(false), 1500);
          })
        }
      >
        {copied ? <Check className="h-3.5 w-3.5 text-[#86efac]" /> : <Copy className="h-3.5 w-3.5" />}
      </button>
    </div>
  );
}

/** The address a job calls, ready to paste into a crontab. */
export function HeartbeatSetup({ url }: { url: string }) {
  // This site passes the call on, so its own address always works.
  const full = window.location.origin + url.slice(url.indexOf("/api/heartbeat/"));
  return (
    <div className="mt-3 grid gap-2 rounded-lg border border-[var(--lp-border)] bg-white/[0.015] p-3 text-xs text-[var(--lp-muted)] [&>*]:min-w-0">
      <p>Call this when the job finishes:</p>
      <CopyLine text={full} label="address" />
      <p>In a crontab, this also reports a job that failed:</p>
      <CopyLine text={`0 3 * * * /path/to/backup.sh; curl -fsS -m 10 --retry 5 ${full}/$?`} label="crontab line" />
      <p className="text-[var(--lp-subtle)]">
        Call <span className="lp-mono">/start</span> first to see how long it runs. Keep the address private: anyone who has it can report for this job.
      </p>
    </div>
  );
}
