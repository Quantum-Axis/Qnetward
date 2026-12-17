import type { TopologyLink, TopologyNode } from "@/lib/types";

/**
 * Places the map as a tree: the busiest router or switch on top, what hangs
 * off it below, and extra links drawn across. Groups that aren't connected to
 * each other sit side by side, and machines with no links go in rows underneath.
 */

export const NODE_W = 176;
export const NODE_H = 56;
const GAP_X = 28;
const GAP_Y = 84;
const ROW_GAP = 18;
/** More end machines than this under one switch wrap into a block. */
const LEAVES_PER_ROW = 4;

export type Placed = { x: number; y: number };
export type Layout = { at: Map<string, Placed>; width: number; height: number; unlinkedY: number | null };

const ROOT_RANK: Record<TopologyNode["kind"], number> = { firewall: 3, router: 3, switch: 2, unknown: 1, ap: 0, phone: 0, host: 0 };

export function layoutTopology(nodes: TopologyNode[], links: TopologyLink[]): Layout {
  const byId = new Map(nodes.map((n) => [n.id, n]));
  const next = new Map<string, Set<string>>(nodes.map((n) => [n.id, new Set<string>()]));
  for (const l of links) {
    if (l.a.node === l.b.node || !byId.has(l.a.node) || !byId.has(l.b.node)) continue;
    next.get(l.a.node)!.add(l.b.node);
    next.get(l.b.node)!.add(l.a.node);
  }
  const degree = (id: string) => next.get(id)!.size;
  const byName = (a: string, b: string) => byId.get(a)!.name.localeCompare(byId.get(b)!.name, undefined, { numeric: true }) || a.localeCompare(b);
  // Roots first: the device that joins the most others, not counting phones
  // and PCs, then the more central kind, then a stable order.
  const hub = new Map(nodes.map((n) => [n.id, [...next.get(n.id)!].filter((id) => degree(id) > 1 || ROOT_RANK[byId.get(id)!.kind] > 0).length]));
  const order = nodes
    .map((n) => n.id)
    .sort((a, b) => hub.get(b)! - hub.get(a)! || ROOT_RANK[byId.get(b)!.kind] - ROOT_RANK[byId.get(a)!.kind] || degree(b) - degree(a) || byName(a, b));

  const at = new Map<string, Placed>();
  const seen = new Set<string>();
  let x = 0;
  let bottom = 0;

  for (const root of order) {
    if (seen.has(root) || degree(root) === 0) continue;
    const children = new Map<string, string[]>();
    const queue = [root];
    seen.add(root);
    for (let i = 0; i < queue.length; i++) {
      const kids = [...next.get(queue[i])!].filter((id) => !seen.has(id)).sort(byName);
      kids.forEach((id) => seen.add(id));
      children.set(queue[i], kids);
      queue.push(...kids);
    }
    // Children come after parents in the queue, so widths build up from the end.
    const width = new Map<string, number>();
    const split = (id: string) => {
      const kids = children.get(id)!;
      return { branches: kids.filter((k) => children.get(k)!.length), leaves: kids.filter((k) => !children.get(k)!.length) };
    };
    const columns = (n: number) => (n <= LEAVES_PER_ROW ? n : Math.max(LEAVES_PER_ROW, Math.ceil(Math.sqrt(n))));
    const blockWidth = (n: number) => columns(n) * (NODE_W + GAP_X) - GAP_X;
    for (const id of [...queue].reverse()) {
      const { branches, leaves } = split(id);
      const parts = branches.map((b) => width.get(b)!);
      if (leaves.length) parts.push(blockWidth(leaves.length));
      width.set(id, Math.max(NODE_W, parts.reduce((s, w) => s + w + GAP_X, -GAP_X)));
    }
    const place = [{ id: root, left: x, top: 0 }];
    for (let i = 0; i < place.length; i++) {
      const { id, left, top } = place[i];
      const w = width.get(id)!;
      at.set(id, { x: left + (w - NODE_W) / 2, y: top });
      bottom = Math.max(bottom, top + NODE_H);
      const { branches, leaves } = split(id);
      const inner = branches.reduce((s, b) => s + width.get(b)! + GAP_X, leaves.length ? blockWidth(leaves.length) + GAP_X : 0) - GAP_X;
      let cx = left + (w - inner) / 2;
      const cy = top + NODE_H + GAP_Y;
      for (const b of branches) {
        place.push({ id: b, left: cx, top: cy });
        cx += width.get(b)! + GAP_X;
      }
      const cols = columns(leaves.length);
      leaves.forEach((leaf, n) => {
        const y = cy + Math.floor(n / cols) * (NODE_H + ROW_GAP);
        at.set(leaf, { x: cx + (n % cols) * (NODE_W + GAP_X), y });
        bottom = Math.max(bottom, y + NODE_H);
      });
    }
    x += width.get(root)! + GAP_X * 2;
  }

  let total = Math.max(0, x - GAP_X * 2);
  const alone = order.filter((id) => degree(id) === 0).sort(byName);
  let unlinkedY: number | null = null;
  if (alone.length) {
    const cols = Math.max(LEAVES_PER_ROW, Math.floor((total + GAP_X) / (NODE_W + GAP_X)));
    // Room for a heading when there is a map above.
    unlinkedY = bottom ? bottom + 64 : 0;
    alone.forEach((id, n) => {
      const y = unlinkedY! + Math.floor(n / cols) * (NODE_H + ROW_GAP);
      at.set(id, { x: (n % cols) * (NODE_W + GAP_X), y });
      bottom = Math.max(bottom, y + NODE_H);
    });
    total = Math.max(total, Math.min(alone.length, cols) * (NODE_W + GAP_X) - GAP_X);
  }
  return { at, width: total, height: bottom, unlinkedY };
}
