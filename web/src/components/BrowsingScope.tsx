import { createContext, useContext, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import type { ApiMeta } from "@/api/types";
import { Badge } from "./ui/badge";

type Status = ApiMeta["browsing"];
const BrowsingContext = createContext<Status>(undefined);

export function BrowsingScope({
  status,
  count,
  children,
}: {
  status?: Status;
  count: number | undefined;
  children: ReactNode;
}) {
  const { t } = useTranslation();
  return (
    <BrowsingContext.Provider value={status}>
      {status?.state === "partial" && Boolean(count) && (
        <Badge variant="secondary" role="status">
          {t("state.browsingPartial")}
        </Badge>
      )}
      {children}
    </BrowsingContext.Provider>
  );
}

export function BrowsingEmpty({ children }: { children: ReactNode }) {
  const status = useContext(BrowsingContext);
  const { t } = useTranslation();
  if (status?.state === "partial") return <>{t("state.browsingPartialEmpty")}</>;
  if (status?.state === "pending") return <>{t("state.browsingPending")}</>;
  return <>{children}</>;
}
