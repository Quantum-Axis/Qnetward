import type { Metadata } from "next";
import { OpenAlertsWorkspace } from "@/features/open-alerts/open-alerts-workspace";

export const metadata: Metadata = { title: "Open alerts" };

export default function OpenAlertsPage() {
  return <OpenAlertsWorkspace />;
}
