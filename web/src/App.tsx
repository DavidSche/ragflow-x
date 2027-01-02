import { CustomRoutes, Resource } from "ra-core";
import { Route } from "react-router-dom";
import { Admin } from "@/components/admin";
import { authProvider } from "./authProvider";
import { dataProvider } from "./dataProvider";
import { i18nProvider } from "./i18nProvider";
import { LoginPage } from "./login/LoginPage";
import { Layout } from "./layouts/Layout";
import { Dashboard } from "./dashboard/Dashboard";
import { tenants } from "./resources/tenants";
import { datasets } from "./resources/datasets";
import { users } from "./resources/users";
import { modelProviders } from "./resources/model-providers";
import { sensitivityRouting } from "./resources/sensitivity-routing";
import { apiKeys } from "./resources/api-keys";
import { connectors } from "./resources/connectors";
import { tasks } from "./resources/tasks";
import { usage } from "./resources/usage";
import { teams } from "./resources/teams";
import { projects } from "./resources/projects";
import { audit } from "./resources/audit";
import { alerts, alertDeliveries } from "./resources/alerts";
import { notifications } from "./resources/notifications";
import { approvals, approvalPolicies } from "./resources/approvals";
import { roles } from "./resources/roles";
import { branding } from "./resources/branding";
import { chats } from "./resources/chats";
import { searchApps } from "./resources/search-apps";
import { scenarioTemplates } from "./resources/scenario-templates";
import { trialRuns } from "./resources/trial-runs";
import { knowledgeOps } from "./resources/knowledge-ops";
import { knowledgeTags } from "./resources/knowledge-tags";
import { conversationOps } from "./resources/conversation-ops";
import { knowledgeFreshness } from "./resources/knowledge-freshness";
import { logicalDocuments } from "./resources/logical-documents";
import { assetGovernance } from "./resources/asset-governance";
import { releaseGovernance } from "./resources/release-governance";
import { assistantReleases } from "./resources/assistant-releases";
import { memories } from "./resources/memories";
import { agents } from "./resources/agents";
import { enterpriseConnections } from "./resources/enterprise-connections";
import { conversationCenter } from "./resources/conversation-center";
import { reportCenter } from "./resources/report-center";
import { system } from "./resources/system";
import { WorkbenchRedirect } from "./routes/WorkbenchRedirect";

export default function App() {
  return (
    <Admin
      dataProvider={dataProvider}
      authProvider={authProvider}
      i18nProvider={i18nProvider}
      loginPage={LoginPage}
      layout={Layout}
      dashboard={Dashboard}
      requireAuth
      title="RAGFlow-X"
    >
      {(permissions) => {
        const { approvalsEnabled = false } = (permissions ?? {}) as { approvalsEnabled?: boolean };
        return (
          <>
            <Resource {...tenants} />
            <Resource {...datasets} />
            <Resource {...users} />
            <Resource {...modelProviders} />
            <Resource {...sensitivityRouting} />
            <Resource {...apiKeys} />
            <Resource {...connectors} />
            <Resource {...tasks} />
            <Resource {...usage} />
            <Resource {...teams} />
            <Resource {...projects} />
            <Resource {...audit} />
            <Resource {...alerts} />
            <Resource {...alertDeliveries} />
            <Resource {...notifications} />
            {approvalsEnabled && <Resource {...approvals} />}
            {approvalsEnabled && <Resource {...approvalPolicies} />}
            <Resource {...roles} />
            <Resource {...branding} />
            <Resource {...chats} />
            <Resource {...searchApps} />
            <Resource {...scenarioTemplates} />
            <Resource {...trialRuns} />
            <Resource {...knowledgeOps} />
            <Resource {...knowledgeTags} />
            <Resource {...conversationOps} />
            <Resource {...knowledgeFreshness} />
            <Resource {...logicalDocuments} />
            <Resource {...assetGovernance} />
            <Resource {...releaseGovernance} />
            <Resource {...assistantReleases} />
            <Resource {...memories} />
            <Resource {...agents} />
            <Resource {...enterpriseConnections} />
            <Resource {...system} />
            <CustomRoutes noLayout>
              <Route path="/workbench" element={<WorkbenchRedirect />} />
            </CustomRoutes>
            <Resource {...conversationCenter} />
            <Resource {...reportCenter} />
          </>
        );
      }}
    </Admin>
  );
}

