import { describe, expect, it } from "vitest";
import { layoutTopology, NODE_H, NODE_W } from "@/features/topology/layout";
import type { TopologyLink, TopologyNode } from "@/lib/types";

const node = (id: string, kind: TopologyNode["kind"] = "switch"): TopologyNode => ({ id, name: id, kind, status: "up" });
const link = (a: string, b: string): TopologyLink => ({
  id: `${a}-${b}`, a: { node: a }, b: { node: b }, status: "up", protocol: "lldp", speed_bps: 0, a_to_b_bps: 0, b_to_a_bps: 0, errors_ps: 0, has_rates: false, seen_at: "",
});

function overlaps(at: Map<string, { x: number; y: number }>) {
  const all = [...at.values()];
  return all.some((p, i) => all.some((q, j) => j > i && Math.abs(p.x - q.x) < NODE_W && Math.abs(p.y - q.y) < NODE_H));
}

describe("layoutTopology", () => {
  it("puts the device joining the most others on top, not the one with the most phones", () => {
    const phones = Array.from({ length: 11 }, (_, i) => node(`phone-${i}`, "phone"));
    const nodes = [node("core"), node("a"), node("b"), node("c"), ...phones];
    const links = [link("a", "core"), link("core", "b"), link("core", "c"), link("a", "b"), ...phones.map((p) => link("b", p.id))];
    const { at, width, height } = layoutTopology(nodes, links);
    expect(at.size).toBe(nodes.length);
    expect(at.get("core")!.y).toBe(0);
    expect(at.get("b")!.y).toBeGreaterThan(0);
    expect(overlaps(at)).toBe(false);
    for (const p of at.values()) {
      expect(p.x).toBeGreaterThanOrEqual(0);
      expect(p.x + NODE_W).toBeLessThanOrEqual(width + 0.01);
      expect(p.y + NODE_H).toBeLessThanOrEqual(height);
    }
  });

  it("keeps separate networks apart and lists unlinked devices underneath", () => {
    const { at, unlinkedY } = layoutTopology([node("a"), node("b"), node("c"), node("d"), node("solo")], [link("a", "b"), link("c", "d")]);
    expect(overlaps(at)).toBe(false);
    expect(at.get("solo")!.y).toBe(unlinkedY);
    expect(unlinkedY!).toBeGreaterThan(at.get("b")!.y);
  });

  it("handles nothing, loops, and links to nodes that are hidden", () => {
    expect(layoutTopology([], [])).toMatchObject({ width: 0, height: 0, unlinkedY: null });
    const { at } = layoutTopology([node("a"), node("b"), node("c")], [link("a", "b"), link("b", "c"), link("c", "a"), link("a", "gone"), link("a", "a")]);
    expect(at.size).toBe(3);
    expect(overlaps(at)).toBe(false);
  });
});
