import type { Metadata } from "next";
import { MaintenanceWorkspace } from "@/features/maintenance/maintenance-workspace";

export const metadata: Metadata = { title: "Maintenance" };

export default function MaintenancePage() {
  return <MaintenanceWorkspace />;
}
