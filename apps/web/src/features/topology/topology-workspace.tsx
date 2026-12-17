"use client";

import Link from "next/link";
import { useEffect, useMemo, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { HardDrive, HelpCircle, Minus, Monitor, Network, Phone, Plus, Server, Shield, Wifi, X, type AppIcon } from "@/components/icons";
import { PageHeader, Panel, RunStatus, StatStrip, Toggle } from "@/components/tools/probe-ui";
import { formatBits } from "@/features/devices/devices-workspace";
import { apiRequest, ApiError } from "@/lib/api";
import { useLiveInterval } from "@/lib/live";
import type { TopologyLink, TopologyNode, TopologyResponse } from "@/lib/types";
import { cn, formatDateTime } from "@/lib/utils";
import { layoutTopology, NODE_H, NODE_W, type Layout } from "./layout";

const kindInfo: Record<TopologyNode["kind"], { label: string; icon: AppIcon }> = {
  router: { label: "Router", icon: Network },
  switch: { label: "Switch", icon: HardDrive },
  firewall: { label: "Firewall", icon: Shield },
  ap: { label: "Access point", icon: Wifi },
  phone: { label: "Phone", icon: Phone },
  host: { label: "Host", icon: Monitor },
  unknown: { label: "Device", icon: Server },
};

const statusInfo: Record<TopologyNode["status"], { label: string; dot: string }> = {
  up: { label: "Up", dot: "#4ade80" },
  down: { label: "Unreachable", dot: "#ff3d7f" },
  unknown: { label: "Waiting", dot: "#85858e" },
  discovered: { label: "Not monitored", dot: "transparent" },
};

const PAD = 24;
const isEndpoint = (n: TopologyNode) => n.status === "discovered" && (n.kind === "phone" || n.kind === "host");

/** How full a link is, from its busier direction. */
function usage(l: TopologyLink) {
  return l.status === "up" && l.has_rates && l.speed_bps ? (Math.max(l.a_to_b_bps, l.b_to_a_bps) / l.speed_bps) * 100 : null;
}

function linkLook(l: TopologyLink) {
  const use = usage(l);
  if (l.status === "down") return { label: "Down", color: "#ff3d7f", text: "text-[#ff8fb3]" };
  if (l.status === "unknown") return { label: "Unknown", color: "#55555c", text: "text-[var(--lp-subtle)]" };
  if (use != null && use >= 80) return { label: "Busy", color: "#fbbf24", text: "text-[#fcd34d]" };
  return { label: "Up", color: "#8a8a93", text: "text-[#86efac]" };
}

function linkPath(l: TopologyLink, layout: Layout, offset: number) {
  let a = layout.at.get(l.a.node)!;
  let b = layout.at.get(l.b.node)!;
  if (a.y > b.y) [a, b] = [b, a];
  const ax = a.x + NODE_W / 2 + offset;
  const bx = b.x + NODE_W / 2 + offset;
  if (a.y === b.y) {
    // Side by side: dip under both.
    const y = a.y + NODE_H;
    return `M${ax},${y} C${ax},${y + 46} ${bx},${y + 46} ${bx},${y}`;
  }
  const y1 = a.y + NODE_H;
  const bend = Math.max(24, (b.y - y1) / 2);
  return `M${ax},${y1} C${ax},${y1 + bend} ${bx},${b.y - bend} ${bx},${b.y}`;
}

type Selection = { type: "node" | "link"; id: string } | null;

function TopologyMap({ nodes, links, selected, onSelect }: { nodes: TopologyNode[]; links: TopologyLink[]; selected: Selection; onSelect: (s: Selection) => void }) {
  const layout = useMemo(() => layoutTopology(nodes, links), [nodes, links]);
  const box = useRef<HTMLDivElement>(null);
  const [room, setRoom] = useState(0);
  const [zoom, setZoom] = useState<number | null>(null); // null fits the width
  useEffect(() => {
    const el = box.current;
    if (!el) return;
    const ro = new ResizeObserver(() => setRoom(el.clientWidth));
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  const width = layout.width + PAD * 2;
  const height = layout.height + PAD * 2;
  const fit = room ? Math.min(1, Math.max(0.65, room / width)) : 1;
  const scale = zoom ?? fit;
  const step = (by: number) => setZoom(Math.min(1.5, Math.max(0.25, Math.round((scale + by) * 100) / 100)));

  // Cables between the same two devices are drawn next to each other.
  const offsets = useMemo(() => {
    const groups = new Map<string, TopologyLink[]>();
    for (const l of links) {
      const key = [l.a.node, l.b.node].sort().join("|");
      groups.set(key, [...(groups.get(key) ?? []), l]);
    }
    return new Map([...groups.values()].flatMap((g) => g.map((l, i) => [l.id, (i - (g.length - 1) / 2) * 14] as const)));
  }, [links]);

  const touches = (l: TopologyLink) => (selected?.type === "link" ? l.id === selected.id : selected?.type === "node" ? l.a.node === selected.id || l.b.node === selected.id : false);
  const iconButton = "grid h-7 w-7 place-items-center rounded-md text-[var(--lp-muted)] hover:bg-white/[0.06] hover:text-[var(--lp-text)]";

  return (
    <div>
      <div className="ml-auto mr-4 mt-3 flex w-fit items-center rounded-lg border border-[var(--lp-border)] p-0.5">
        <button type="button" className={iconButton} aria-label="Zoom out" onClick={() => step(-0.15)}>
          <Minus className="h-3.5 w-3.5" />
        </button>
        <button type="button" className="h-7 rounded-md px-2 text-xs text-[var(--lp-muted)] hover:bg-white/[0.06] hover:text-[var(--lp-text)]" onClick={() => setZoom(null)} title="Fit to width">
          {Math.round(scale * 100)}%
        </button>
        <button type="button" className={iconButton} aria-label="Zoom in" onClick={() => step(0.15)}>
          <Plus className="h-3.5 w-3.5" />
        </button>
      </div>
      <div ref={box} className="max-h-[640px] min-h-[280px] overflow-auto">
        <div className="mx-auto" style={{ width: width * scale, height: height * scale }}>
          <div className="relative origin-top-left" style={{ width, height, transform: `scale(${scale})` }} onClick={(e) => e.target === e.currentTarget && onSelect(null)}>
            {/* The table below the map lists the same links for keyboards and screen readers. */}
            <svg className="pointer-events-none absolute inset-0" width={width} height={height} aria-hidden="true">
              <g transform={`translate(${PAD},${PAD})`} fill="none">
                {links.map((l) => {
                  const look = linkLook(l);
                  const d = linkPath(l, layout, offsets.get(l.id) ?? 0);
                  const on = touches(l);
                  return (
                    <g key={l.id} opacity={selected && !on ? 0.35 : 1}>
                      <path d={d} stroke={on && look.color === "#8a8a93" ? "#ededed" : look.color} strokeWidth={on ? 2.5 : 1.5} strokeDasharray={l.status === "up" ? undefined : "5 5"} />
                      <path d={d} stroke="transparent" strokeWidth={14} className="pointer-events-auto cursor-pointer" onClick={() => onSelect({ type: "link", id: l.id })} />
                    </g>
                  );
                })}
              </g>
            </svg>
            {layout.unlinkedY ? (
              <p className="absolute text-xs text-[var(--lp-subtle)]" style={{ left: PAD, top: PAD + layout.unlinkedY - 26 }}>
                No links found yet
              </p>
            ) : null}
            {nodes.map((n) => {
              const p = layout.at.get(n.id)!;
              const kind = kindInfo[n.kind];
              const on = selected?.type === "node" && selected.id === n.id;
              return (
                <button
                  key={n.id}
                  type="button"
                  aria-pressed={on}
                  onClick={() => onSelect(on ? null : { type: "node", id: n.id })}
                  style={{ left: PAD + p.x, top: PAD + p.y, width: NODE_W, height: NODE_H }}
                  className={cn(
                    "absolute flex items-center gap-2.5 rounded-lg border bg-[#111111] px-3 text-left transition-colors hover:border-[#555555]",
                    n.status === "discovered" ? "border-dashed border-[var(--lp-border-strong)]" : "border-[var(--lp-border-strong)]",
                    n.status === "down" && "border-[rgba(255,61,127,0.55)]",
                    on && "border-[var(--lp-text)] hover:border-[var(--lp-text)]",
                  )}
                >
                  <kind.icon className="h-4 w-4 shrink-0 text-[var(--lp-muted)]" aria-hidden="true" />
                  <span className="min-w-0 flex-1">
                    <span className="block truncate text-sm">{n.name}</span>
                    <span className="block truncate text-2xs text-[var(--lp-subtle)]">{n.address || kind.label}</span>
                  </span>
                  <span
                    className={cn("h-2 w-2 shrink-0 rounded-full", n.status === "discovered" && "border border-[var(--lp-subtle)]")}
                    style={{ background: statusInfo[n.status].dot }}
                    title={statusInfo[n.status].label}
                  />
                  <span className="sr-only">
                    {kind.label}, {statusInfo[n.status].label}
                  </span>
                </button>
              );
            })}
          </div>
        </div>
      </div>
    </div>
  );
}

function NodeDetail({ node, links, names, onClose }: { node: TopologyNode; links: TopologyLink[]; names: Map<string, string>; onClose: () => void }) {
  const mine = links.filter((l) => l.a.node === node.id || l.b.node === node.id);
  return (
    <div className="grid gap-3 border-t border-[var(--lp-border)] px-4 py-4">
      <div className="flex items-start justify-between gap-3">
        <div className="min-w-0">
          <h3 className="truncate text-base font-medium">{node.name}</h3>
          <p className="mt-0.5 text-xs text-[var(--lp-subtle)]">
            {[kindInfo[node.kind].label, node.address, statusInfo[node.status].label].filter(Boolean).join(" · ")}
          </p>
          {node.descr ? <p className="mt-1 text-xs text-[var(--lp-muted)]">{node.descr}</p> : null}
        </div>
        <div className="flex shrink-0 items-center gap-2">
          <Link href="/devices" className="console-btn console-btn-secondary h-8 px-3 text-xs">
            {node.device_id ? "Open devices" : "Add to devices"}
          </Link>
          <button type="button" className="rounded-md p-1.5 text-[var(--lp-subtle)] hover:text-[var(--lp-text)]" aria-label="Close details" onClick={onClose}>
            <X className="h-4 w-4" />
          </button>
        </div>
      </div>
      <ul className="grid gap-1.5 text-xs">
        {mine.map((l) => {
          const [near, far] = l.a.node === node.id ? [l.a, l.b] : [l.b, l.a];
          const look = linkLook(l);
          return (
            <li key={l.id} className="flex flex-wrap items-baseline gap-x-2">
              <span className="lp-mono">{near.interface || "–"}</span>
              <span className="text-[var(--lp-subtle)]">to</span>
              <span>{names.get(far.node)}</span>
              <span className="lp-mono text-[var(--lp-subtle)]">{far.interface}</span>
              <span className={look.text}>{look.label}</span>
            </li>
          );
        })}
        {mine.length === 0 ? <li className="text-[var(--lp-subtle)]">No links found. Turn on LLDP on this device and the ones beside it.</li> : null}
      </ul>
    </div>
  );
}

function LinksTable({ links, names, selected, onSelect }: { links: TopologyLink[]; names: Map<string, string>; selected: Selection; onSelect: (s: Selection) => void }) {
  const rank = (l: TopologyLink) => (l.status === "down" ? 0 : (usage(l) ?? 0) >= 80 ? 1 : 2);
  const sorted = [...links].sort((a, b) => rank(a) - rank(b) || (usage(b) ?? -1) - (usage(a) ?? -1));
  const end = (e: TopologyLink["a"]) => (
    <>
      {names.get(e.node)} <span className="lp-mono ml-1 text-[var(--lp-subtle)]">{e.interface}</span>
    </>
  );
  return (
    <div className="overflow-x-auto border-t border-[var(--lp-border)]">
      <table className="w-full min-w-[720px] text-xs">
        <thead className="text-left text-2xs text-[var(--lp-subtle)]">
          <tr>
            <th className="px-4 py-2 font-normal">From</th>
            <th className="px-4 py-2 font-normal">To</th>
            <th className="px-4 py-2 font-normal">Status</th>
            <th className="px-4 py-2 text-right font-normal">Traffic out / in</th>
            <th className="px-4 py-2 text-right font-normal">Use</th>
            <th className="px-4 py-2 text-right font-normal">Errors/s</th>
          </tr>
        </thead>
        <tbody>
          {sorted.map((l) => {
            const look = linkLook(l);
            const use = usage(l);
            const on = selected?.type === "link" && selected.id === l.id;
            return (
              <tr key={l.id} className={cn("border-t border-[var(--lp-border)] hover:bg-white/[0.03]", on && "bg-white/[0.05]")}>
                <td className="px-4 py-2">
                  <button type="button" className="text-left hover:underline" aria-pressed={on} onClick={() => onSelect(on ? null : { type: "link", id: l.id })}>
                    {end(l.a)}
                  </button>
                </td>
                <td className="px-4 py-2">{end(l.b)}</td>
                <td className={cn("px-4 py-2", look.text)} title={l.status === "down" ? `Last heard ${formatDateTime(l.seen_at)}` : undefined}>
                  {look.label}
                </td>
                <td className="lp-mono px-4 py-2 text-right">{l.status === "up" && l.has_rates ? `${formatBits(l.a_to_b_bps)} / ${formatBits(l.b_to_a_bps)}` : "–"}</td>
                <td className="lp-mono px-4 py-2 text-right">{use == null ? "–" : `${use.toFixed(use < 1 ? 1 : 0)}%`}</td>
                <td className={cn("lp-mono px-4 py-2 text-right", l.status === "up" && l.errors_ps > 0 && "text-[#ff8fb3]")}>{l.status === "up" && l.has_rates ? l.errors_ps.toFixed(2) : "–"}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

export function TopologyWorkspace() {
  const [selected, setSelected] = useState<Selection>(null);
  const [endpoints, setEndpoints] = useState<boolean | null>(null);
  const interval = useLiveInterval(60_000);
  const map = useQuery({ queryKey: ["topology"], queryFn: () => apiRequest<TopologyResponse>("/api/topology"), refetchInterval: interval });
  const data = map.data;
  const hidden = data?.nodes.filter(isEndpoint).length ?? 0;
  // Phones and PCs crowd a big map, so they start hidden there.
  const showEndpoints = endpoints ?? (data?.nodes.length ?? 0) <= 40;

  const { nodes, links, names } = useMemo(() => {
    const visible = (data?.nodes ?? []).filter((n) => showEndpoints || !isEndpoint(n));
    const ids = new Set(visible.map((n) => n.id));
    return {
      nodes: visible,
      links: (data?.links ?? []).filter((l) => ids.has(l.a.node) && ids.has(l.b.node)),
      names: new Map(visible.map((n) => [n.id, n.name])),
    };
  }, [data, showEndpoints]);

  const monitored = data?.nodes.filter((n) => n.device_id).length ?? 0;
  const unreachable = data?.nodes.filter((n) => n.status === "down").length ?? 0;
  const down = links.filter((l) => l.status === "down").length;
  const busy = links.filter((l) => l.status === "up" && (usage(l) ?? 0) >= 80).length;
  const node = selected?.type === "node" ? nodes.find((n) => n.id === selected.id) : undefined;

  return (
    <div className="grid grid-cols-1 gap-5 [&>*]:min-w-0">
      <PageHeader
        title="Topology"
        description="How your network devices are cabled together, read from LLDP and CDP on the devices themselves. Links show their state and traffic as agents poll."
        status={data?.links.length ? <RunStatus tone={down ? "error" : "done"} label={down ? `${down} ${down === 1 ? "link" : "links"} down` : links.every((l) => l.status === "up") ? "All links up" : "No links down"} /> : null}
      />
      {map.isError ? <p className="text-sm text-[#ff8fb3]">{(map.error as ApiError).message}</p> : null}
      {map.isLoading ? <p className="text-sm text-[var(--lp-subtle)]">Loading…</p> : null}

      {data && monitored === 0 ? (
        <div className="flex flex-col items-center rounded-xl border border-dashed border-[var(--lp-border)] px-6 py-12 text-center">
          <Network className="h-6 w-6 text-[var(--lp-subtle)]" />
          <p className="mt-3 text-base text-[var(--lp-muted)]">No network devices yet</p>
          <p className="mt-1 max-w-md text-sm text-[var(--lp-subtle)]">Add a router or switch with LLDP turned on, and the map draws itself from what it hears on each port.</p>
          <Link href="/devices" className="console-btn console-btn-primary mt-4 h-9 px-4">
            Add a device
          </Link>
        </div>
      ) : data ? (
        <>
          <StatStrip
            items={[
              { label: "Monitored devices", value: String(monitored) },
              { label: "Unreachable", value: String(unreachable), tone: unreachable ? "bad" : undefined },
              { label: "Found, not monitored", value: String(data.nodes.length - monitored) },
              { label: "Links", value: String(links.length) },
              { label: "Links down", value: String(down), tone: down ? "bad" : undefined },
              { label: "Links over 80%", value: String(busy), tone: busy ? "warn" : undefined },
            ]}
          />
          {data.unread || !data.links.length ? (
            <p className="flex items-start gap-2 text-sm text-[var(--lp-subtle)]">
              <HelpCircle className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
              {data.unread
                ? `${data.unread} ${data.unread === 1 ? "device hasn't" : "devices haven't"} reported neighbors yet. It takes a few minutes, and needs agent 0.5.0 or newer.`
                : "The devices answered but hear no neighbors. Turn on LLDP on them (CDP works too on Cisco)."}
            </p>
          ) : null}
          <Panel
            title="Map"
            bodyClassName="p-0"
            aside={hidden ? <Toggle label={`Phones and hosts (${hidden})`} checked={showEndpoints} onChange={(e) => setEndpoints(e.target.checked)} /> : null}
          >
            <TopologyMap nodes={nodes} links={links} selected={selected} onSelect={setSelected} />
            {node ? <NodeDetail node={node} links={links} names={names} onClose={() => setSelected(null)} /> : null}
          </Panel>
          {links.length ? (
            <Panel title="Links" bodyClassName="p-0 pt-3">
              <LinksTable links={links} names={names} selected={selected} onSelect={setSelected} />
            </Panel>
          ) : null}
        </>
      ) : null}
    </div>
  );
}
