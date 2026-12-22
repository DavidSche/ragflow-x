import { History, ShieldAlert } from "lucide-react";
import { LinkBase, Translate, useAuthenticated } from "ra-core";
import { Button } from "@/components/ui/button";
import { Loading } from "@/components/admin/loading";

/**
 * Shown at /access-denied when a route's resource requires a permission the
 * signed-in account does not hold. ra-core routes there from useRequireAccess,
 * but its default component renders nothing — leaving an empty shell that looks
 * like a broken page instead of a deliberate refusal.
 */
export const AccessDenied = () => {
  const { isPending } = useAuthenticated();
  if (isPending) {
    return <Loading />;
  }
  return (
    <div className="flex min-h-[50vh] flex-1 flex-col items-center justify-center gap-2 text-center">
      <ShieldAlert className="h-16 w-16 text-muted-foreground" />
      <h1 className="text-2xl font-semibold">
        <Translate i18nKey="ra.page.access_denied" />
      </h1>
      <p className="max-w-xl text-muted-foreground">
        <Translate i18nKey="ra.message.access_denied" />
      </p>
      <div className="mt-3 flex items-center gap-2">
        <Button className="cursor-pointer" onClick={goBack}>
          <History />
          <Translate i18nKey="ra.action.back" />
        </Button>
        <Button variant="outline" className="cursor-pointer" asChild>
          <LinkBase to="/">
            <Translate i18nKey="ra.page.dashboard" />
          </LinkBase>
        </Button>
      </div>
    </div>
  );
};

function goBack() {
  window.history.go(-1);
}
