"use client";

import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Trash2, Wrench } from "@/components/icons";
import { PageHeader, Panel, RunStatus, Toggle } from "@/components/tools/probe-ui";
import { ConfirmDialog } from "@/components/ui/confirm-dialog";
import { Modal } from "@/components/ui/modal";
import { apiRequest, ApiError } from "@/lib/api";
import type { MaintenanceListResponse, MaintenanceWindow, Monitor } from "@/lib/types";
import { cn, formatDateTime } from "@/lib/utils";

const repeatLabel = { none: "Once", daily: "Every day", weekly: "Every week" } as const;

/** A date as a datetime-local input wants it, in the reader's own time. */
function toLocalInput(d: Date) {
  return new Date(d.getTime() - d.getTimezoneOffset() * 60_000).toISOString().slice(0, 16);
}

function lengthLabel(w: Pick<MaintenanceWindow, "starts_at" | "ends_at">) {
  const min = Math.round((new Date(w.ends_at).getTime() - new Date(w.starts_at).getTime()) / 60_000);
  if (min < 60) return `${min} min`;
  if (min < 48 * 60) return min % 60 ? `${Math.floor(min / 60)} h ${min % 60} min` : `${min / 60} h`;
  return `${Math.round(min / 1440)} days`;
}

type Draft = Pick<MaintenanceWindow, "title" | "starts_at" | "ends_at" | "repeats" | "everything" | "monitor_ids" | "public"> & { id?: number };

function useSave(onDone: () => void) {
  const queryClient = useQueryClient();
  return useMutation({
    // Only what can be set: the server refuses fields it doesn't know.
    mutationFn: ({ id, title, starts_at, ends_at, repeats, everything, monitor_ids, public: isPublic }: Draft) =>
      apiRequest<MaintenanceWindow>("/api/maintenance", {
        method: "POST",
        body: JSON.stringify({ id, title, starts_at, ends_at, repeats, everything, monitor_ids, public: isPublic }),
      }),
    onSuccess: async () => {
      await Promise.all(["maintenance", "monitors", "open-alerts"].map((k) => queryClient.invalidateQueries({ queryKey: [k] })));
      onDone();
    },
  });
}

function WindowForm({ window: editing, monitors, onDone }: { window?: MaintenanceWindow; monitors: Monitor[]; onDone: () => void }) {
  const [title, setTitle] = useState(editing?.title ?? "");
  const [start, setStart] = useState(() => toLocalInput(editing ? new Date(editing.starts_at) : new Date()));
  const [end, setEnd] = useState(() => toLocalInput(editing ? new Date(editing.ends_at) : new Date(Date.now() + 3_600_000)));
  const [repeats, setRepeats] = useState<MaintenanceWindow["repeats"]>(editing?.repeats ?? "none");
  const [everything, setEverything] = useState(editing?.everything ?? false);
  const [picked, setPicked] = useState<number[]>(editing?.monitor_ids ?? []);
  const [isPublic, setPublic] = useState(editing?.public ?? true);
  const save = useSave(onDone);
  const field = "grid gap-1 text-xs text-[var(--lp-subtle)]";
  const input = "h-9 px-2 text-sm";
  const ready = title.trim() && start && end && (everything || picked.length > 0);

  return (
    <Modal
      open
      onClose={onDone}
      title={editing ? "Edit maintenance" : "Plan maintenance"}
      description="Checks keep running, but nobody is alerted and failures don't count towards uptime."
      footer={
        <>
          <button type="button" className="console-btn console-btn-secondary h-9 px-4" onClick={onDone}>
            Cancel
          </button>
          <button type="submit" form="maintenance-form" className="console-btn console-btn-primary h-9 px-4" disabled={!ready || save.isPending}>
            {save.isPending ? "Saving…" : "Save"}
          </button>
        </>
      }
    >
      <form
        id="maintenance-form"
        className="grid gap-4"
        onSubmit={(e) => {
          e.preventDefault();
          save.mutate({
            id: editing?.id,
            title: title.trim(),
            starts_at: new Date(start).toISOString(),
            ends_at: new Date(end).toISOString(),
            repeats,
            everything,
            monitor_ids: everything ? [] : picked,
            public: isPublic,
          });
        }}
      >
        <label className={field}>
          What are you doing?
          <input className={input} required maxLength={120} placeholder="Database upgrade" value={title} onChange={(e) => setTitle(e.target.value)} />
        </label>
        <div className="grid gap-3 sm:grid-cols-2">
          <label className={field}>
            Starts
            <input className={input} type="datetime-local" required value={start} onChange={(e) => setStart(e.target.value)} />
          </label>
          <label className={field}>
            Ends
            <input className={input} type="datetime-local" required min={start} value={end} onChange={(e) => setEnd(e.target.value)} />
          </label>
        </div>
        <label className={field}>
          Repeats
          <select className={input} value={repeats} onChange={(e) => setRepeats(e.target.value as MaintenanceWindow["repeats"])}>
            {Object.entries(repeatLabel).map(([value, label]) => (
              <option key={value} value={value}>
                {label}
              </option>
            ))}
          </select>
        </label>
        <fieldset className="grid gap-2">
          <legend className="mb-1.5 text-xs text-[var(--lp-subtle)]">Covers</legend>
          <label className="flex items-start gap-2 text-sm">
            <input type="radio" name="scope" className="mt-1 accent-[var(--lp-accent)]" checked={!everything} onChange={() => setEverything(false)} />
            Some monitors
          </label>
          <label className="flex items-start gap-2 text-sm">
            <input type="radio" name="scope" className="mt-1 accent-[var(--lp-accent)]" checked={everything} onChange={() => setEverything(true)} />
            <span>
              Everything in the workspace
              <span className="block text-xs text-[var(--lp-subtle)]">Also quiets alert rules, hosts, network devices, and agents</span>
            </span>
          </label>
        </fieldset>
        {everything ? null : monitors.length ? (
          <ul className="max-h-44 overflow-y-auto rounded-lg border border-[var(--lp-border)]">
            {monitors.map((m) => (
              <li key={m.id} className="border-t border-[var(--lp-border)] first:border-t-0">
                <label className="flex cursor-pointer items-center gap-2.5 px-3 py-2 text-sm hover:bg-white/[0.03]">
                  <input
                    type="checkbox"
                    className="accent-[var(--lp-accent)]"
                    checked={picked.includes(m.id)}
                    onChange={() => setPicked((p) => (p.includes(m.id) ? p.filter((id) => id !== m.id) : [...p, m.id]))}
                  />
                  <span className="min-w-0 truncate">{m.name}</span>
                </label>
              </li>
            ))}
          </ul>
        ) : (
          <p className="text-xs text-[var(--lp-subtle)]">There are no monitors yet.</p>
        )}
        <Toggle label="Show on public status pages" description="Visitors see it from a week before, instead of an outage" checked={isPublic} onChange={(e) => setPublic(e.target.checked)} />
        {save.isError ? <p className="text-xs text-[#ff8fb3]">{(save.error as ApiError).message}</p> : null}
      </form>
    </Modal>
  );
}

export function MaintenanceWorkspace() {
  const queryClient = useQueryClient();
  const [form, setForm] = useState<MaintenanceWindow | "new" | null>(null);
  const list = useQuery({ queryKey: ["maintenance"], queryFn: () => apiRequest<MaintenanceListResponse>("/api/maintenance"), refetchInterval: 60_000 });
  const monitors = useQuery({ queryKey: ["monitors"], queryFn: () => apiRequest<Monitor[]>("/api/monitors") });
  const workspace = useQuery({ queryKey: ["workspace-general"], queryFn: () => apiRequest<{ workspace: { role: string } }>("/api/workspace") });
  const role = workspace.data?.workspace.role;
  const canEdit = role != null && role !== "viewer";
  const finish = useSave(() => {});
  const remove = useMutation({
    mutationFn: (id: number) => apiRequest(`/api/maintenance?id=${id}`, { method: "DELETE" }),
    onSuccess: () => Promise.all(["maintenance", "monitors", "open-alerts"].map((k) => queryClient.invalidateQueries({ queryKey: [k] }))),
  });
  const windows = list.data?.windows ?? [];
  const running = windows.filter((w) => w.active).length;
  const names = new Map((monitors.data ?? []).map((m) => [m.id, m.name]));
  const error = list.error ?? finish.error ?? remove.error;

  const covers = (w: MaintenanceWindow) => {
    if (w.everything) return "Everything";
    const known = w.monitor_ids.map((id) => names.get(id)).filter(Boolean);
    if (!known.length) return `${w.monitor_ids.length} monitors`;
    return known.length > 2 ? `${known.slice(0, 2).join(", ")} and ${known.length - 2} more` : known.join(", ");
  };
  const section = (title: string, items: MaintenanceWindow[]) =>
    items.length ? (
      <Panel title={title} bodyClassName="p-0! pt-3!">
        <ul>
          {items.map((w) => (
            <li key={w.id} className="flex flex-wrap items-center gap-x-6 gap-y-3 border-t border-[var(--lp-border)] px-4 py-3.5">
              <div className="min-w-[220px] flex-1">
                <p className="text-sm font-medium">{w.title}</p>
                <p className="mt-0.5 text-xs text-[var(--lp-subtle)]">
                  {covers(w)}
                  {w.public ? " · on status pages" : ""}
                </p>
              </div>
              <div className="min-w-[200px] text-xs text-[var(--lp-muted)]">
                <p className={cn(w.active && "text-[#93c5fd]")}>
                  {w.active ? `Running until ${formatDateTime(w.next_end)}` : formatDateTime(w.next_start ?? w.starts_at)}
                </p>
                <p className="mt-0.5 text-[var(--lp-subtle)]">
                  {repeatLabel[w.repeats]}, {lengthLabel(w)}
                </p>
              </div>
              {canEdit ? (
                <div className="flex items-center gap-2">
                  {w.active && w.repeats === "none" ? (
                    <button
                      type="button"
                      className="console-btn console-btn-secondary h-8 px-3 text-xs"
                      disabled={finish.isPending}
                      onClick={() => finish.mutate({ ...w, ends_at: new Date().toISOString() })}
                    >
                      End now
                    </button>
                  ) : null}
                  {w.next_start ? (
                    <button type="button" className="console-btn console-btn-secondary h-8 px-3 text-xs" onClick={() => setForm(w)}>
                      Edit
                    </button>
                  ) : null}
                  <ConfirmDialog
                    title={`Delete ${w.title}?`}
                    message={w.active ? "It is running now, so alerts start again right away." : "Nothing else changes."}
                    confirmLabel="Delete"
                    busy={remove.isPending}
                    onConfirm={() => remove.mutate(w.id)}
                    trigger={(open) => (
                      <button type="button" aria-label={`Delete ${w.title}`} className="rounded-md p-1.5 text-[var(--lp-subtle)] hover:text-[#ff8fb3]" onClick={open}>
                        <Trash2 className="h-4 w-4" />
                      </button>
                    )}
                  />
                </div>
              ) : null}
            </li>
          ))}
        </ul>
      </Panel>
    ) : null;

  return (
    <div className="grid grid-cols-1 gap-5 [&>*]:min-w-0">
      <PageHeader
        title="Maintenance"
        description="Plan work on your servers so the failures it causes don't alert anyone. If something is still down when the window ends, you hear about it then."
        status={
          canEdit && windows.length ? (
            <button type="button" className="console-btn console-btn-primary h-9 self-start px-4" onClick={() => setForm("new")}>
              Plan maintenance
            </button>
          ) : running ? (
            <RunStatus tone="live" label="Running now" />
          ) : null
        }
      />
      {error ? <p className="text-sm text-[#ff8fb3]">{(error as ApiError).message}</p> : null}
      {list.isLoading ? <p className="text-sm text-[var(--lp-subtle)]">Loading…</p> : null}
      {list.isSuccess && !windows.length ? (
        <div className="flex flex-col items-center rounded-xl border border-dashed border-[var(--lp-border)] px-6 py-12 text-center">
          <Wrench className="h-6 w-6 text-[var(--lp-subtle)]" />
          <p className="mt-3 text-base text-[var(--lp-muted)]">No maintenance planned</p>
          <p className="mt-1 max-w-md text-sm text-[var(--lp-subtle)]">Going to restart a server or run a nightly job? Plan it here and alerts stay quiet while it runs.</p>
          {canEdit ? (
            <button type="button" className="console-btn console-btn-primary mt-4 h-9 px-4" onClick={() => setForm("new")}>
              Plan maintenance
            </button>
          ) : null}
        </div>
      ) : null}
      {section("Running now", windows.filter((w) => w.active))}
      {section("Upcoming", windows.filter((w) => !w.active && w.next_start))}
      {section("Finished", windows.filter((w) => !w.next_start))}
      {form ? <WindowForm window={form === "new" ? undefined : form} monitors={monitors.data ?? []} onDone={() => setForm(null)} /> : null}
    </div>
  );
}
