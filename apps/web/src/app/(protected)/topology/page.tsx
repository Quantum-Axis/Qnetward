import type { Metadata } from "next";
import { TopologyWorkspace } from "@/features/topology/topology-workspace";

export const metadata: Metadata = { title: "Topology" };

export default function TopologyPage() {
  return <TopologyWorkspace />;
}
