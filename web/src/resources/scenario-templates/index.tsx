import type { ResourceProps } from "ra-core";
import { LayoutTemplate } from "lucide-react";
import { ScenarioTemplateWizard } from "./ScenarioTemplateWizard";

export const scenarioTemplates: ResourceProps = {
  name: "scenario-templates",
  list: ScenarioTemplateWizard,
  icon: LayoutTemplate,
};
