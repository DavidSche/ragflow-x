import type { ResourceProps } from "ra-core";
import { ShieldCheck } from "lucide-react";
import { useTranslate } from "ra-core";
import { EgressClassPanel } from "./EgressClassPanel";
import { SensitivityRoutingPolicyList } from "./SensitivityRoutingPolicyList";

export function SensitivityRoutingPage() {
  const t = useTranslate();
  return (
    <div className="space-y-3" data-testid="sensitivity-routing-page">
      <div>
        <h1 className="text-lg font-semibold">{t("sensitivityRouting.title")}</h1>
        <p className="text-sm text-muted-foreground">{t("sensitivityRouting.subtitle")}</p>
      </div>
      <SensitivityRoutingPolicyList />
      <EgressClassPanel />
    </div>
  );
}

export const sensitivityRouting: ResourceProps = {
  name: "sensitivity-routing",
  list: SensitivityRoutingPage,
  options: { label: "sensitivityRouting.title" },
  icon: ShieldCheck,
};
