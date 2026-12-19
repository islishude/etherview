import { Button } from "@/components/ui/button";
import { Link } from "@tanstack/react-router";
import { ShellIcon } from "./DesignPrimitives";
import { useTranslation } from "react-i18next";
import { usePublicConfig } from "@/api/publicConfig";
import { NavigationDisclosure, useNavigationDisclosure } from "./NavigationDisclosure";

export function AppNavigation() {
  const { t } = useTranslation();
  const config = usePublicConfig();
  const disclosure = useNavigationDisclosure();
  return (
    <div className="navigation-bar" {...disclosure.container}>
      <nav className="site-nav" aria-label={t("nav.primary")}>
        <Button
          variant="ghost"
          className="control max-[850px]:px-2 min-[1024px]:hidden"
          aria-label={t("nav.explore")}
          type="button"
          aria-controls="explorer-navigation-links"
          {...disclosure.trigger}
        >
          <ShellIcon name={disclosure.open ? "close" : "menu"} />
          <span className="max-[850px]:hidden">{t("nav.explore")}</span>
        </Button>
        <div
          className="navigation-links"
          id="explorer-navigation-links"
          data-expanded={disclosure.open}
        >
          <Link activeProps={{ className: "active" }} activeOptions={{ exact: true }} to="/">
            {t("nav.home")}
          </Link>
          <Link activeProps={{ className: "active" }} to="/blocks">
            {t("nav.blocks")}
          </Link>
          <Link activeProps={{ className: "active" }} to="/transactions">
            {t("nav.transactions")}
          </Link>
          <Link activeProps={{ className: "active" }} to="/tokens">
            {t("nav.tokens")}
          </Link>
          <NavigationDisclosure label={t("nav.more")}>
            <Link activeProps={{ className: "active" }} to="/charts">
              {t("nav.charts")}
            </Link>

            <Link activeProps={{ className: "active" }} to="/verify">
              {t("page.verify")}
            </Link>
            {config.data?.features.user_operations === true && (
              <Link activeProps={{ className: "active" }} to="/user-operations">
                {t("nav.userOperations")}
              </Link>
            )}
            <Link activeProps={{ className: "active" }} to="/pending">
              {t("nav.pending")}
            </Link>
          </NavigationDisclosure>
        </div>
      </nav>
    </div>
  );
}
