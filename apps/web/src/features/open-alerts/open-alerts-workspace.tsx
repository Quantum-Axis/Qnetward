"use client";

import Link from "next/link";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { CheckCircle2 } from "@/components/icons";
import { PageHeader, Panel, RunStatus } from "@/components/tools/probe-ui";
import { apiRequest, ApiError } from "@/lib/api";
import { useLiveInterval } from "@/lib/live";
import type { OpenAlert, OpenAlertsResponse } from "@/lib/types";
import { formatDateTime } from "@/lib/utils";

const groupLabel: Record<string, string> = { monitors: "Monitor", alert_rules: "Alert rule", hosts: "Host", devices: "Network device", agents: "Probe agent" };

const snoozeOptions = [
  { minutes: 60, label: "1 hour" },
  { minutes: 240, label: "4 hours" },
  { minutes: 1440, label: "1 day" },
  { minutes: 10080, label: "1 week" },
];

/** "12 min", "3 h", or "2 days" since a time. */
function openFor(since: string) {
  const min = Math.max(0, Math.floor((Date.now() - new Date(since).getTime()) / 60_000));
  if (min < 1) return "just now";
  if (min < 60) return `${min} min`;
  if (min < 48 * 60) return `${Math.floor(min / 60)} h`;
  return `${Math.floor(min / 1440)} days`;
}

type Action = { key: string; action: "ack" | "unack" | "snooze" | "wake"; minutes?: number };

function AlertRow({ alert, canAct, busy, onAct }: { alert: OpenAlert; canAct: boolean; busy: boolean; onAct: (a: Action) => void }) {
  return (
    <li className="flex flex-wrap items-center gap-x-6 gap-y-3 border-t border-[var(--lp-border)] px-4 py-3.5">
      <div className="min-w-[240px] flex-1">
        <p className="text-sm font-medium">
          {alert.resolved ? (
            <span className="text-[var(--lp-muted)]">{alert.title}</span>
          ) : (
            <Link href={alert.href} className="hover:underline">
              {alert.title}
            </Link>
          )}
        </p>
        <p className="mt-0.5 text-xs text-[var(--lp-subtle)]">
          {alert.resolved ? "Resolved for now" : `${groupLabel[alert.group] ?? "Alert"} · `}
          {alert.resolved ? null : <span title={formatDateTime(alert.since)}>{openFor(alert.since)}</span>}
        </p>
        {alert.detail ? <p className="mt-1 break-words text-xs text-[var(--lp-muted)]">{alert.detail}</p> : null}
      </div>
      <div className="min-w-[150px] text-xs text-[var(--lp-muted)]">
        {alert.snoozed_until ? <p title={alert.snoozed_by ? `Snoozed by ${alert.snoozed_by}` : undefined}>Snoozed until {formatDateTime(alert.snoozed_until)}</p> : null}
        {alert.acked_at ? (
          <p title={formatDateTime(alert.acked_at)}>
            <span className="text-[var(--lp-text)]">{alert.acked_by || "Someone"}</span> is on it
          </p>
        ) : alert.snoozed_until ? null : (
          <p className="text-[#ff8fb3]">Nobody is on it yet</p>
        )}
      </div>
      {canAct ? (
        <div className="flex items-center gap-2">
          {alert.resolved ? null : alert.acked_at ? (
            <button type="button" className="console-btn console-btn-secondary h-8 px-3 text-xs" disabled={busy} onClick={() => onAct({ key: alert.key, action: "unack" })}>
              Hand back
            </button>
          ) : (
            <button type="button" className="console-btn console-btn-primary h-8 px-3 text-xs" disabled={busy} onClick={() => onAct({ key: alert.key, action: "ack" })}>
              I&apos;m on it
            </button>
          )}
          {alert.snoozed_until ? (
            <button type="button" className="console-btn console-btn-secondary h-8 px-3 text-xs" disabled={busy} onClick={() => onAct({ key: alert.key, action: "wake" })}>
              End snooze
            </button>
          ) : (
            <select
              aria-label={`Snooze ${alert.title}`}
              className="h-8 px-2 text-xs"
              value=""
              disabled={busy}
              onChange={(e) => onAct({ key: alert.key, action: "snooze", minutes: Number(e.target.value) })}
            >
              <option value="" disabled>
                Snooze…
              </option>
              {snoozeOptions.map((o) => (
                <option key={o.minutes} value={o.minutes}>
                  {o.label}
                </option>
              ))}
            </select>
          )}
        </div>
      ) : null}
    </li>
  );
}

export function OpenAlertsWorkspace() {
  const queryClient = useQueryClient();
  const interval = useLiveInterval(30_000);
  const list = useQuery({ queryKey: ["open-alerts"], queryFn: () => apiRequest<OpenAlertsResponse>("/api/alerts/open"), refetchInterval: interval });
  const workspace = useQuery({ queryKey: ["workspace-general"], queryFn: () => apiRequest<{ workspace: { role: string } }>("/api/workspace") });
  const role = workspace.data?.workspace.role;
  const canAct = role != null && role !== "viewer";
  const act = useMutation({
    mutationFn: (a: Action) => apiRequest<OpenAlertsResponse>("/api/alerts/open", { method: "POST", body: JSON.stringify(a) }),
    onSuccess: (data) => queryClient.setQueryData(["open-alerts"], data),
    // It may have cleared up a moment ago.
    onError: () => queryClient.invalidateQueries({ queryKey: ["open-alerts"] }),
  });
  const alerts = list.data?.alerts ?? [];
  const active = alerts.filter((a) => !a.snoozed_until);
  const snoozed = alerts.filter((a) => a.snoozed_until);
  const waiting = active.filter((a) => !a.acked_at).length;
  const row = (a: OpenAlert) => <AlertRow key={a.key} alert={a} canAct={canAct} busy={act.isPending} onAct={(x) => act.mutate(x)} />;

  return (
    <div className="grid grid-cols-1 gap-5 [&>*]:min-w-0">
      <PageHeader
        title="Open alerts"
        description="Everything that is wrong right now. Take one so the team knows who is on it, or snooze it until later."
        status={list.isSuccess ? <RunStatus tone={waiting ? "error" : "done"} label={waiting ? `${waiting} waiting` : active.length ? "All taken" : "All clear"} /> : null}
      />
      {list.isError ? <p className="text-sm text-[#ff8fb3]">{(list.error as ApiError).message}</p> : null}
      {act.isError ? <p className="text-sm text-[#ff8fb3]">{(act.error as ApiError).message}</p> : null}
      {list.isLoading ? <p className="text-sm text-[var(--lp-subtle)]">Loading…</p> : null}
      {list.isSuccess && active.length === 0 ? (
        <div className="flex flex-col items-center rounded-xl border border-dashed border-[var(--lp-border)] px-6 py-12 text-center">
          <CheckCircle2 className="h-6 w-6 text-[#86efac]" />
          <p className="mt-3 text-base text-[var(--lp-muted)]">Nothing needs attention</p>
          <p className="mt-1 max-w-md text-sm text-[var(--lp-subtle)]">Monitors, alert rules, hosts, network devices, and agents show up here when something goes wrong.</p>
        </div>
      ) : null}
      {active.length ? (
        <Panel title="Needs attention" bodyClassName="p-0! pt-3!">
          <ul>{active.map(row)}</ul>
        </Panel>
      ) : null}
      {snoozed.length ? (
        <Panel title="Snoozed" bodyClassName="p-0! pt-3!">
          <ul>{snoozed.map(row)}</ul>
          <p className="border-t border-[var(--lp-border)] px-4 py-3 text-xs text-[var(--lp-subtle)]">When a snooze ends, you&apos;re told whether it&apos;s still open or cleared up meanwhile.</p>
        </Panel>
      ) : null}
    </div>
  );
}
