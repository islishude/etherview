import { Search } from "lucide-react";
import { UIIcon } from "./UIIcon";
import { Label } from "@/components/ui/label";
import { Input } from "@/components/ui/input";
import { Button } from "@/components/ui/button";
import { lazyRouteComponent } from "@/lazyRouteComponent";
import { AppNavigation } from "./AppNavigation";
import {
  createContext,
  type ReactNode,
  type SubmitEvent,
  Suspense,
  useEffect,
  useRef,
  useState,
} from "react";
import { Link, Outlet, useNavigate, useLocation } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { usePublicConfig } from "@/api/publicConfig";
import { brand } from "virtual:etherview-branding";
import { useTheme } from "@/theme/ThemeProvider";
import { AppFrame, ShellIcon } from "./DesignPrimitives";
import { WalletMenu } from "./WalletMenu";
import { AddressNamesProvider } from "@/ens/AddressNamesProvider";

const BrowsingRefreshProvider = lazyRouteComponent(
  () => import("@/api/browsingRefresh"),
  "BrowsingRefreshProvider",
);

export const HomeSearch = createContext<ReactNode>(null);

export function AppShell() {
  const { i18n, t } = useTranslation();
  const { theme, toggleTheme, followsSystem, followSystem } = useTheme();
  const navigate = useNavigate();
  const location = useLocation();
  const [query, setQuery] = useState("");
  const [searchError, setSearchError] = useState("");
  const publicConfig = usePublicConfig();
  const searchRevision = useRef(0);
  useEffect(
    () => () => {
      searchRevision.current += 1;
    },
    [location.href],
  );

  const submitSearch = async (event: SubmitEvent<HTMLFormElement>) => {
    event.preventDefault();
    const revision = ++searchRevision.current;
    let normalized = query.trim();
    if (!normalized) return;
    if (normalized.includes(".")) {
      try {
        const { normalize } = await import("@/ens/normalizeName");
        if (revision !== searchRevision.current) return;
        normalized = normalize(normalized);
      } catch {
        if (revision !== searchRevision.current) return;
        setSearchError(t("actions.invalidENSName"));
        return;
      }
    }
    setSearchError("");
    setQuery(normalized);
    void navigate({ to: "/search", search: { q: normalized } });
  };

  const toggleLanguage = () => {
    const next = i18n.resolvedLanguage?.startsWith("zh") ? "en" : "zh";
    void i18n.changeLanguage(next);
  };

  const home = location.pathname === "/";
  const search = (
    <form className="global-search" role="search" onSubmit={submitSearch}>
      <Label className="sr-only" htmlFor="global-search-input">
        {t("actions.search")}
      </Label>
      {home && <UIIcon icon={Search} size={20} />}
      <Input
        className="border-0 bg-transparent px-0 focus-visible:outline-none"
        id="global-search-input"
        aria-describedby={searchError ? "global-search-error" : undefined}
        aria-invalid={Boolean(searchError)}
        onChange={(event) => {
          searchRevision.current += 1;
          setQuery(event.target.value);
          setSearchError("");
        }}
        placeholder={t(home ? "actions.searchPlaceholder" : "actions.quickSearch")}
        type="search"
        value={query}
      />
      <Button size={home ? "lg" : "icon-sm"} type="submit" aria-label={t("actions.search")}>
        {home ? t("actions.search") : <UIIcon icon={Search} />}
      </Button>
      {searchError ? (
        <small className="global-search-error" id="global-search-error" role="alert">
          {searchError}
        </small>
      ) : null}
    </form>
  );

  return (
    <AddressNamesProvider>
      <AppFrame className="app-frame">
        <a className="skip-link" href="#main-content">
          {t("skip")}
        </a>
        <header className="site-header">
          <div className="header-primary shell-width">
            <Link className="brand" to="/" aria-label={t("app.home")}>
              <img alt="" aria-hidden="true" className="brand-mark" src={brand.logo} />
              <span>
                <strong>{brand.name}</strong>
                <small>{publicConfig.data?.chain_name ?? t("app.tagline")}</small>
              </span>
            </Link>

            <AppNavigation />
            {!home && search}

            <div className="header-controls">
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label={t("actions.toggleTheme")}
                aria-pressed={theme === "dark"}
                className="control icon-control aria-pressed:bg-ui-brand-soft aria-pressed:text-ui-brand"
                onClick={toggleTheme}
                type="button"
              >
                <ShellIcon name={theme === "dark" ? "moon" : "sun"} />
              </Button>
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label={t("actions.followSystemTheme")}
                title={t("actions.followSystemTheme")}
                aria-pressed={followsSystem}
                className="control icon-control aria-pressed:bg-ui-brand-soft aria-pressed:text-ui-brand"
                onClick={followSystem}
                type="button"
              >
                <ShellIcon name="monitor" />
              </Button>
              <Button
                variant="ghost"
                aria-label={t("actions.toggleLanguage")}
                className="control language-control max-md:px-2"
                onClick={toggleLanguage}
                type="button"
              >
                {i18n.resolvedLanguage?.startsWith("zh") ? "EN" : "中文"}
              </Button>
              <WalletMenu />
            </div>
          </div>
        </header>

        <main id="main-content" className="shell-width site-main" tabIndex={-1}>
          <Suspense fallback={null}>
            <BrowsingRefreshProvider
              location={`${location.pathname}${location.searchStr}${location.hash}`}
            >
              <HomeSearch.Provider value={home ? search : null}>
                <Outlet />
              </HomeSearch.Provider>
            </BrowsingRefreshProvider>
          </Suspense>
        </main>

        <footer className="site-footer">
          <div className="shell-width footer-inner">
            <span className="footer-brand">{brand.name}</span>
            <span>{t("footer.description")}</span>
          </div>
        </footer>
      </AppFrame>
    </AddressNamesProvider>
  );
}
