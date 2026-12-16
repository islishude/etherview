import { useId, useRef, useState } from "react";
import { Link } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";
import { isAddress } from "viem";
import { ChevronDown, ChevronRight, Info, TriangleAlert } from "lucide-react";
import { useAddressDeFiPositions } from "@/api/hooks";
import { Alert } from "@/components/ui/alert";
import { useCursorHistory } from "@/api/pagination";
import type {
  DeFiFilter,
  DeFiPositionsPage,
  DeFiDeploymentStatus,
  DeFiProtocol,
  DeFiSummary,
} from "@/api/heyapi/types.gen";
import { Card } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { NativeSelect } from "@/components/ui/native-select";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { UIIcon } from "@/components/UIIcon";
import { QueryNotice } from "@/components/QueryNotice";
import { formatInteger, formatTimestamp } from "@/components/format";
import { CORE_PAGE_SIZE, CursorPagination } from "./pages";
import { Positions } from "./defi/Positions";
import { protocols } from "./defi/brands";
import "./AddressDeFi.css";
import "@/i18n/resources/defi";

const categories = ["all", "liquidity", "lending", "staking", "withdrawal"] as const;
const alerts = ["out_of_range", "claimable", "unresolved"] as const;
type Selection = DeFiFilter | "all";

export function AddressDeFi({ address }: { address: string }) {
  const { t, i18n } = useTranslation();
  const locale = i18n.resolvedLanguage ?? "en";
  const panelId = useId();
  const [protocol, setProtocol] = useState<DeFiProtocol | "">("");
  const [filter, setFilter] = useState<Selection>("all");
  const pager = useCursorHistory(`address-defi:${address}:${protocol}:${filter}`);
  const results = useRef<HTMLDivElement>(null);
  const { query, withdrawn } = useAddressDeFiPositions(
    address,
    pager.request,
    protocol || undefined,
    filter === "all" ? undefined : filter,
    isAddress(address),
    CORE_PAGE_SIZE,
  );
  function selectAttention(selection: Selection) {
    setFilter(selection);
    results.current?.focus();
  }
  const data = query.error || withdrawn ? undefined : query.data?.data;
  const configured = data?.deployments.filter((d) => d.state !== "not_configured") ?? [];
  const complete = configured.length > 0 && configured.every((d) => d.state === "complete");
  const paged = pager.hasPrevious || Boolean(query.data?.meta.next_cursor);
  const attention = alerts.find((a) => a === filter);
  return (
    <section className="address-defi" aria-label={t("defi.title")}>
      <div className="defi-title">
        <h2>{t("defi.title")}</h2>
        <span title={t("defi.scope")}>
          <UIIcon icon={Info} />
          {t("defi.direct")}
        </span>
      </div>
      {data && (
        <>
          {!complete && (
            <Alert variant="warning" className="defi-coverage-note" role="status">
              {configured.length === 0 ? t("defi.states.not_configured") : t("defi.incomplete")}
              {data.summary.positions === "0" &&
                configured
                  .filter((d) => d.state !== "complete")
                  .map((d) => (
                    <span key={d.deployment}>
                      {protocols[d.protocol].name} · {d.deployment} · {t(`defi.states.${d.state}`)}
                    </span>
                  ))}
            </Alert>
          )}
          {(complete || data.summary.positions !== "0") && (
            <Overview
              summary={data.summary}
              locale={locale}
              active={filter}
              select={selectAttention}
            />
          )}
        </>
      )}
      <div className="defi-toolbar">
        <Tabs
          value={attention ? "" : filter}
          onValueChange={(value) => setFilter(value as Selection)}
        >
          <TabsList aria-label={t("defi.category")}>
            {categories.map((c) => (
              <TabsTrigger key={c} value={c} aria-controls={panelId}>
                {t(`defi.filters.${c}`)}
              </TabsTrigger>
            ))}
          </TabsList>
        </Tabs>
        <NativeSelect
          id="defi-protocol"
          aria-label={t("defi.protocol")}
          value={protocol}
          onChange={(event) => setProtocol(event.target.value as DeFiProtocol | "")}
        >
          <option value="">{t("defi.all")}</option>
          {Object.entries(protocols).map(([id, entry]) => (
            <option key={id} value={id}>
              {entry.name}
            </option>
          ))}
        </NativeSelect>
      </div>
      {attention && (
        <Button variant="outline" size="sm" onClick={() => selectAttention("all")}>
          {t(`defi.filters.${attention}`)} · {t("defi.clear")}
        </Button>
      )}
      <div
        className="defi-results"
        tabIndex={-1}
        ref={results}
        role="tabpanel"
        id={panelId}
        aria-label={t(`defi.filters.${filter}`)}
      >
        <QueryNotice loading={query.isLoading} error={query.error} onReset={pager.reset} />
        {withdrawn && <p role="status">{t("state.cursorInvalidDetail")}</p>}
        {data && (
          <>
            <Groups
              key={[address, filter, protocol, pager.page].join(":")}
              data={data}
              locale={locale}
              paged={paged}
            />
            {!data.positions.length && complete && (
              <p role="status">{t(filter === "all" ? "defi.empty" : "defi.noMatch")}</p>
            )}
            {paged && (
              <CursorPagination
                itemCount={data.positions.length}
                busy={query.isFetching}
                onReset={pager.reset}
                hasNext={Boolean(query.data?.meta.next_cursor)}
                hasPrevious={pager.hasPrevious}
                label={t("defi.pagination")}
                onNext={() => pager.next(query.data?.meta.next_cursor)}
                onPrevious={pager.previous}
                page={pager.page}
              />
            )}
            <Card asChild>
              <details className="defi-coverage">
                <summary>
                  {t("defi.coverage")}
                  <UIIcon icon={ChevronDown} />
                </summary>
                <p>{t("defi.scope")}</p>
                {data.deployments.map((d) => (
                  <div className="defi-source" key={d.protocol + ":" + d.deployment}>
                    <span>
                      {protocols[d.protocol].name} · {d.deployment}
                    </span>
                    <span>{t(`defi.states.${d.state}`)}</span>
                    <Snapshot deployment={d} locale={locale} />
                    {d.updated_at && (
                      <time dateTime={d.updated_at}>{formatTimestamp(d.updated_at, locale)}</time>
                    )}
                  </div>
                ))}
              </details>
            </Card>
          </>
        )}
      </div>
    </section>
  );
}

function Overview({
  summary,
  locale,
  active,
  select,
}: {
  summary: DeFiSummary;
  locale: string;
  active: Selection;
  select: (filter: Selection) => void;
}) {
  const { t } = useTranslation();
  const notices = alerts.filter((a) => summary[a] !== "0");
  const values = {
    protocols: summary.protocols,
    positions: summary.positions,
    liquidity: summary.liquidity,
    lending: summary.lending,
    staked: BigInt(summary.staking) + BigInt(summary.withdrawal),
  };
  return (
    <>
      <Card asChild>
        <dl className="defi-overview">
          {Object.entries(values).map(([key, value]) => (
            <div key={key}>
              <dt>{t(`defi.totals.${key}`)}</dt>
              <dd>{formatInteger(value, locale)}</dd>
            </div>
          ))}
        </dl>
      </Card>
      {!!notices.length && (
        <Alert variant="warning" className="defi-attention py-2">
          <strong>
            <UIIcon icon={TriangleAlert} size={20} />
            {t("defi.attention")}
          </strong>
          {notices.map((a) => (
            <Button
              key={a}
              size="sm"
              variant="ghost"
              aria-pressed={active === a}
              onClick={() => select(active === a ? "all" : a)}
            >
              {t(`defi.alerts.${a}`, { total: formatInteger(summary[a], locale) })}
              <UIIcon icon={ChevronRight} size={14} />
            </Button>
          ))}
        </Alert>
      )}
    </>
  );
}

function Snapshot({ deployment: d, locale }: { deployment: DeFiDeploymentStatus; locale: string }) {
  const { t } = useTranslation();
  if (!d.block_number) return null;
  const label = t("defi.snapshot", { block: formatInteger(d.block_number, locale) });
  return d.block_hash ? (
    <Link to="/block/$blockID" params={{ blockID: d.block_hash }}>
      {label}
    </Link>
  ) : (
    <span>{label}</span>
  );
}

function Groups({
  data,
  locale,
  paged,
}: {
  data: DeFiPositionsPage;
  locale: string;
  paged: boolean;
}) {
  const { t } = useTranslation();
  const [collapsed, setCollapsed] = useState<string[]>([]);
  // Keep keyset order when a deployment may span adjacent pages.
  const order: DeFiProtocol[] = [
    "uniswap-v3",
    "uniswap-v4",
    "aave-v3",
    "lido",
    "uniswap-v2",
    "curve",
  ];
  const groups = data.deployments
    .map((d) => ({
      deployment: d,
      positions: data.positions.filter(
        (p) => p.protocol === d.protocol && p.deployment === d.deployment,
      ),
    }))
    .filter(({ positions }) => positions.length);
  groups.sort((a, b) =>
    paged
      ? data.positions.indexOf(a.positions[0]!) - data.positions.indexOf(b.positions[0]!)
      : order.indexOf(a.deployment.protocol) - order.indexOf(b.deployment.protocol),
  );
  return groups.map(({ deployment: d, positions }) => {
    const key = d.protocol + ":" + d.deployment;
    const expanded = !collapsed.includes(key);
    const compact =
      positions.length === 1 &&
      positions[0]?.kind === "liquidity" &&
      d.state === "complete" &&
      !paged;
    const { name, icon } = protocols[d.protocol];
    const multiple = data.deployments.some(
      (other) => other.protocol === d.protocol && other.deployment !== d.deployment,
    );
    return (
      <Card asChild key={key}>
        <section
          className={compact ? "defi-group defi-compact" : "defi-group"}
          aria-label={name + " · " + d.deployment}
        >
          <div className="defi-group-heading">
            <img src={icon} width="32" height="32" alt="" />
            <h3>{name}</h3>
            {multiple && <span>{d.deployment}</span>}
            {!compact && (
              <Badge>
                {paged ? t("defi.onPage", { count: positions.length }) : positions.length}
              </Badge>
            )}
            {d.state !== "complete" && (
              <span className="defi-warning">{t(`defi.states.${d.state}`)}</span>
            )}
            <div className="defi-snapshot">
              <Snapshot deployment={d} locale={locale} />
              {d.updated_at && (
                <time dateTime={d.updated_at}>{formatTimestamp(d.updated_at, locale)}</time>
              )}
            </div>
            {!compact && (
              <Button
                size="icon-sm"
                variant="ghost"
                aria-label={multiple ? name + " · " + d.deployment : name}
                aria-expanded={expanded}
                onClick={() =>
                  setCollapsed((prev) =>
                    prev.includes(key) ? prev.filter((id) => id !== key) : [...prev, key],
                  )
                }
              >
                <UIIcon icon={ChevronDown} />
              </Button>
            )}
          </div>
          {(compact || expanded) && <Positions positions={positions} locale={locale} />}
        </section>
      </Card>
    );
  });
}
