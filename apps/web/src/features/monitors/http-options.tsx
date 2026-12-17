"use client";

import { useState } from "react";
import { ChevronDown, Plus, X } from "@/components/icons";
import { Field } from "@/components/tools/probe-ui";
import type { HTTPCheck, HTTPOptions } from "@/lib/types";
import { cn } from "@/lib/utils";

const methods = ["GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"];

const operators: { value: NonNullable<HTTPCheck["op"]>; label: string }[] = [
  { value: "equals", label: "is" },
  { value: "not_equals", label: "is not" },
  { value: "contains", label: "contains" },
  { value: "greater", label: "is more than" },
  { value: "less", label: "is less than" },
  { value: "exists", label: "is there" },
];

/** What the form edits: every field filled in, and which header values are already saved. */
export type HTTPDraft = { method: string; headers: { name: string; value: string; saved: boolean }[]; body: string; checks: HTTPCheck[] };

export function httpDraft(o?: HTTPOptions | null): HTTPDraft {
  return {
    method: o?.method || "GET",
    headers: (o?.headers ?? []).map((h) => ({ name: h.name, value: "", saved: true })),
    body: o?.body ?? "",
    checks: o?.checks ?? [],
  };
}

const hasBody = (method: string) => method !== "GET" && method !== "HEAD";

/** The settings as the API takes them. A saved header goes back without its value, which keeps it. */
export function httpOptions(d: HTTPDraft): HTTPOptions {
  return {
    method: d.method,
    headers: d.headers.filter((h) => h.name.trim()).map((h) => ({ name: h.name.trim(), ...(h.value ? { value: h.value } : {}) })),
    body: hasBody(d.method) ? d.body : "",
    checks: d.method === "HEAD" ? [] : d.checks,
  };
}

function RemoveButton({ label, onClick }: { label: string; onClick: () => void }) {
  return (
    <button type="button" aria-label={label} className="console-btn h-9 w-8 shrink-0 px-0 text-[var(--lp-subtle)] hover:text-[#ff8fb3]" onClick={onClick}>
      <X className="h-3.5 w-3.5" />
    </button>
  );
}

function AddButton({ children, onClick }: { children: React.ReactNode; onClick: () => void }) {
  return (
    <button type="button" className="inline-flex items-center gap-1 justify-self-start text-xs text-[var(--lp-muted)] hover:text-[var(--lp-text)]" onClick={onClick}>
      <Plus className="h-3.5 w-3.5" /> {children}
    </button>
  );
}

const replace = <T,>(list: T[], i: number, change: Partial<T>) => list.map((item, at) => (at === i ? { ...item, ...change } : item));
const without = <T,>(list: T[], i: number) => list.filter((_, at) => at !== i);

/** Method, headers, body, and response checks, folded away until someone needs them. */
export function HTTPOptionsFields({ value, onChange }: { value: HTTPDraft; onChange: (next: HTTPDraft) => void }) {
  const set = value.headers.length + value.checks.length + (value.method === "GET" ? 0 : 1);
  const [open, setOpen] = useState(set > 0);
  return (
    <div className="rounded-lg border border-[var(--lp-border-strong)]">
      <button type="button" aria-expanded={open} className="flex h-10 w-full items-center gap-2 px-3 text-left text-sm" onClick={() => setOpen((v) => !v)}>
        <span className="flex-1">Request and response checks</span>
        <span className="text-xs text-[var(--lp-subtle)]">{set ? `${set} set` : "Optional"}</span>
        <ChevronDown className={cn("h-4 w-4 text-[var(--lp-subtle)] transition-transform", open && "rotate-180")} />
      </button>
      {open ? (
        <div className="grid gap-4 border-t border-[var(--lp-border)] p-3 [&>*]:min-w-0">
          <Field label="Method">
            <select className="h-9 w-full px-2 text-sm" value={value.method} onChange={(e) => onChange({ ...value, method: e.target.value })}>
              {methods.map((m) => (
                <option key={m}>{m}</option>
              ))}
            </select>
          </Field>

          {value.method === "HEAD" ? null : (
            <div className="grid gap-2 [&>*]:min-w-0">
              <span className="text-xs text-[var(--lp-muted)]">The response must match</span>
              {value.checks.map((c, i) => {
                const change = (next: Partial<HTTPCheck>) => onChange({ ...value, checks: replace(value.checks, i, next) });
                return (
                  <div key={i} className="grid gap-1.5 rounded-lg border border-[var(--lp-border)] p-2 [&>*]:min-w-0">
                    <div className="flex gap-1.5">
                      <select
                        aria-label="Kind of check"
                        className="h-9 min-w-0 flex-1 px-2 text-sm"
                        value={c.kind}
                        onChange={(e) => {
                          const kind = e.target.value as HTTPCheck["kind"];
                          change(kind === "json" ? { kind, op: c.op ?? "equals", path: c.path ?? "" } : { kind, op: undefined, path: undefined });
                        }}
                      >
                        <option value="contains">Contains the text</option>
                        <option value="not_contains">Doesn&apos;t contain the text</option>
                        <option value="json">JSON value</option>
                      </select>
                      <RemoveButton label="Remove check" onClick={() => onChange({ ...value, checks: without(value.checks, i) })} />
                    </div>
                    {c.kind === "json" ? (
                      <>
                        <input type="text" aria-label="JSON path" className="lp-mono h-9 w-full px-2.5 text-sm" placeholder="data.status" value={c.path ?? ""} onChange={(e) => change({ path: e.target.value })} />
                        <div className="flex gap-1.5">
                          <select aria-label="Comparison" className="h-9 px-2 text-sm" value={c.op} onChange={(e) => change({ op: e.target.value as HTTPCheck["op"] })}>
                            {operators.map((o) => (
                              <option key={o.value} value={o.value}>
                                {o.label}
                              </option>
                            ))}
                          </select>
                          {c.op === "exists" ? null : (
                            <input type="text" aria-label="Expected value" className="h-9 min-w-0 flex-1 px-2.5 text-sm" placeholder="ok" value={c.value ?? ""} onChange={(e) => change({ value: e.target.value })} />
                          )}
                        </div>
                      </>
                    ) : (
                      <input type="text" aria-label="Text to look for" className="h-9 w-full px-2.5 text-sm" placeholder="Add to cart" value={c.value ?? ""} onChange={(e) => change({ value: e.target.value })} />
                    )}
                  </div>
                );
              })}
              {value.checks.length < 10 ? <AddButton onClick={() => onChange({ ...value, checks: [...value.checks, { kind: "contains", value: "" }] })}>Add a check</AddButton> : null}
            </div>
          )}

          <div className="grid gap-2 [&>*]:min-w-0">
            <span className="text-xs text-[var(--lp-muted)]">Headers</span>
            {value.headers.map((h, i) => {
              const change = (next: Partial<HTTPDraft["headers"][number]>) => onChange({ ...value, headers: replace(value.headers, i, next) });
              return (
                <div key={i} className="flex gap-1.5">
                  <input type="text" aria-label="Header name" className="h-9 min-w-0 flex-1 px-2.5 text-sm" placeholder="Authorization" value={h.name} readOnly={h.saved} onChange={(e) => change({ name: e.target.value })} />
                  <input
                    aria-label={`Value of ${h.name || "the header"}`}
                    type="password"
                    autoComplete="new-password"
                    className="h-9 min-w-0 flex-1 px-2.5 text-sm"
                    placeholder={h.saved ? "Saved" : "Bearer …"}
                    value={h.value}
                    onChange={(e) => change({ value: e.target.value })}
                  />
                  <RemoveButton label={`Remove ${h.name || "header"}`} onClick={() => onChange({ ...value, headers: without(value.headers, i) })} />
                </div>
              );
            })}
            {value.headers.length < 20 ? <AddButton onClick={() => onChange({ ...value, headers: [...value.headers, { name: "", value: "", saved: false }] })}>Add a header</AddButton> : null}
            <p className="text-xs text-[var(--lp-subtle)]">Values are encrypted and never shown again.</p>
          </div>

          {hasBody(value.method) ? (
            <Field label="Body" hint="Everyone in the workspace can read it, so put secrets in headers. A request that fails is sent up to 3 times.">
              <textarea className="lp-mono min-h-24 w-full px-2.5 py-2 text-xs" placeholder={'{ "query": "{ health }" }'} value={value.body} onChange={(e) => onChange({ ...value, body: e.target.value })} />
            </Field>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
