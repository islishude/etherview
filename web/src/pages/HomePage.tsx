import { Card } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { ArrowRight, ChartSpline, Layers, ArrowLeftRight, Clock3, FileCheck } from "lucide-react";
import { UIIcon } from "@/components/UIIcon";
import { ConsensusOverview } from "./ConsensusPanels";
import { BlockFingerprint } from "./BlockFingerprint";
import { useContext, useEffect, useState } from "react";
import { Link } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";
import { usePublicConfig } from "@/api/publicConfig";
import { useHomeSnapshot } from "@/api/homeStream";
import type { BlockSummary, TransactionSummary } from "@/api/types";
import {
  formatGweiFromWei,
  formatNativeAmount,
  formatPercentageRatio,
  shorten,
  formatInteger,
  formatRelativeTimestamp,
} from "@/components/format";
import { HomeSearch } from "@/components/AppShell";
import { PageHeading } from "@/components/PageHeading";
import { QueryNotice } from "@/components/QueryNotice";
import "./HomePage.css";
import { AddressIdentity } from "@/ens/AddressIdentity";
import { IncludedTransactionStatus } from "@/components/TransactionStatus";
import { FinalityBadge } from "./pages";

export function HomePage() {
  const { i18n, t } = useTranslation();
  const snapshot = useHomeSnapshot();
  const search = useContext(HomeSearch);
  const config = usePublicConfig();
  const [relativeNow, setRelativeNow] = useState(() => Date.now());
  const locale = i18n.resolvedLanguage ?? "en";

  useEffect(() => {
    const intervalID = window.setInterval(() => setRelativeNow(Date.now()), 1_000);
    return () => window.clearInterval(intervalID);
  }, []);

  return (
    <div className="page-stack home-page">
      <div className="home-intro">
        <div className="home-lookup">
          <PageHeading
            title={config.data ? t("home.title", { chain: config.data.chain_name }) : t("nav.home")}
          />
          {search}
          <div className="home-shortcuts">
            <Link to="/charts">
              <UIIcon icon={ChartSpline} size={14} />
              {t("nav.charts")}
            </Link>
            <Link to="/pending" aria-label={t("page.pending")}>
              <UIIcon icon={Clock3} size={14} />
              {t("nav.pending")}
            </Link>
            <Link to="/verify">
              <UIIcon icon={FileCheck} size={14} />
              {t("page.verify")}
            </Link>
          </div>
        </div>
        {snapshot.data?.blocks[0] && <BlockFingerprint hash={snapshot.data.blocks[0].hash} />}
      </div>
      <QueryNotice
        loading={snapshot.isPending}
        error={snapshot.data ? undefined : snapshot.error}
      />

      {snapshot.data && snapshot.data.blocks.length > 0 && (
        <BlockActivity blocks={snapshot.data.blocks} locale={locale} />
      )}

      <div className="activity-grid">
        <Card asChild>
          <section className="panel activity-panel" aria-labelledby="recent-blocks-title">
            <PanelHeading id="recent-blocks-title" title={t("home.recentBlocks")} to="/blocks" />
            {snapshot.data?.blocks.length === 0 && (
              <p className="empty-result compact-empty">{t("state.noBlocks")}</p>
            )}
            {snapshot.data?.blocks.map((block) => (
              <BlockRow block={block} key={block.hash} locale={locale} now={relativeNow} />
            ))}
          </section>
        </Card>
        <Card asChild>
          <section className="panel activity-panel" aria-labelledby="recent-transactions-title">
            <PanelHeading
              id="recent-transactions-title"
              title={t("home.recentTransactions")}
              to="/transactions"
            />
            {snapshot.data?.transactions.length === 0 && (
              <p className="empty-result compact-empty">{t("state.noTransactions")}</p>
            )}
            {snapshot.data?.transactions.map((transaction) => (
              <TransactionRow
                key={transaction.hash}
                transaction={transaction}
                amount={
                  config.data
                    ? `${formatNativeAmount(transaction.value, locale, config.data.native_decimals)} ${config.data.native_symbol}`
                    : undefined
                }
              />
            ))}
          </section>
        </Card>
      </div>
      {snapshot.data && (
        <ConsensusOverview
          data={snapshot.data.status.consensus}
          safeBlock={snapshot.data.status.safe_block}
          finalizedBlock={snapshot.data.status.finalized_block}
          now={relativeNow}
        />
      )}
      <dl className="home-indexing-summary" aria-label={t("home.metrics")}>
        <div>
          <dt>{t("home.availableFrom")}</dt>
          <dd>{formatInteger(snapshot.data?.status.coverage_start, locale)}</dd>
        </div>
        <div>
          <dt>{t("home.indexed")}</dt>
          <dd>{formatInteger(snapshot.data?.status.indexed_block, locale)}</dd>
        </div>
        <div>
          <dt>{t("home.networkHead")}</dt>
          <dd>{formatInteger(snapshot.data?.status.latest_block, locale)}</dd>
        </div>
        <div>
          <dt>{t("home.observed")}</dt>
          <dd>
            {snapshot.data?.status.observed_at
              ? new Date(snapshot.data.status.observed_at).toLocaleString(locale)
              : "—"}
          </dd>
        </div>
        <div>
          <dt>{t("home.lag")}</dt>
          <dd>
            {snapshot.data
              ? snapshot.data.status.core_ready && snapshot.data.status.lag === "0"
                ? t("home.caughtUp")
                : t("home.syncing")
              : "—"}
          </dd>
        </div>
      </dl>
    </div>
  );
}

function BlockActivity({ blocks, locale }: { blocks: BlockSummary[]; locale: string }) {
  const { t } = useTranslation();
  const total = blocks.reduce((sum, block) => sum + BigInt(block.transaction_count), 0n);
  const gas = blocks.every((block) => block.gas_used !== undefined && block.gas_limit !== undefined)
    ? formatPercentageRatio(
        blocks.reduce((sum, block) => sum + BigInt(block.gas_used!), 0n),
        blocks.reduce((sum, block) => sum + BigInt(block.gas_limit!), 0n),
        locale,
      )
    : undefined;
  const fee = blocks[0]?.base_fee_per_gas;
  return (
    <section className="block-activity" aria-labelledby="block-activity-title">
      <h2 id="block-activity-title">{t("home.activity", { count: blocks.length })}</h2>
      <dl className="block-activity-values">
        <div>
          <dt>{t("table.transactions")}</dt>
          <dd>{formatInteger(total, locale)}</dd>
        </div>
        <div>
          <dt>{t("home.utilization")}</dt>
          <dd>{gas ?? "—"}</dd>
        </div>
        <div>
          <dt>{t("home.baseFee")}</dt>
          <dd>{fee === undefined ? "—" : `${formatGweiFromWei(fee, locale)} Gwei`}</dd>
        </div>
      </dl>
    </section>
  );
}

function PanelHeading({
  id,
  title,
  to,
}: {
  id: string;
  title: string;
  to: "/blocks" | "/transactions";
}) {
  const { t } = useTranslation();
  return (
    <header className="panel-heading">
      <h2 id={id}>
        <UIIcon icon={to === "/blocks" ? Layers : ArrowLeftRight} size={20} />
        {title}
      </h2>
      <Button asChild variant="link" size="sm">
        <Link to={to} aria-label={`${t("home.viewAll")} · ${title}`}>
          {t("home.viewAll")}
          <UIIcon icon={ArrowRight} size={14} />
        </Link>
      </Button>
    </header>
  );
}

function BlockRow({ block, locale, now }: { block: BlockSummary; locale: string; now: number }) {
  const { t } = useTranslation();
  const gas = formatPercentageRatio(block.gas_used, block.gas_limit, locale);
  return (
    <div className="activity-row">
      <span className="activity-primary">
        <Link to="/blocks/$blockID" params={{ blockID: block.hash }}>
          #{formatInteger(block.number, locale)}
        </Link>
        <small>
          <time dateTime={block.timestamp}>
            {formatRelativeTimestamp(block.timestamp, locale, now)}
          </time>
        </small>
      </span>
      {gas && (
        <span className="block-gas">
          <span>Gas {gas}</span>
          <meter
            aria-label={t("home.utilization")}
            value={Number(block.gas_used)}
            max={Number(block.gas_limit)}
          />
        </span>
      )}
      <Link
        className="activity-meta"
        to="/blocks/$blockID"
        params={{ blockID: block.hash }}
        search={{ tab: "transactions" }}
      >
        {formatInteger(block.transaction_count, locale)}{" "}
        {t("common.transactionsShort", { count: block.transaction_count })}
      </Link>
      <FinalityBadge finality={block.finality} />
    </div>
  );
}

function TransactionRow({
  transaction,
  amount,
}: {
  transaction: TransactionSummary;
  amount?: string;
}) {
  const { t } = useTranslation();
  return (
    <div className="activity-row transaction-row">
      <span className="activity-primary">
        <Link to="/tx/$hash" params={{ hash: transaction.hash }} search={{ tab: "overview" }}>
          {shorten(transaction.hash)}
        </Link>
        <span className="transaction-participants">
          <span className="transaction-participant">
            <AddressIdentity nameOnly address={transaction.from} />
          </span>
          <UIIcon icon={ArrowRight} size={14} />
          <span className="transaction-participant">
            {transaction.to ? (
              <AddressIdentity nameOnly address={transaction.to} />
            ) : (
              t("common.contractCreation")
            )}
          </span>
        </span>
      </span>
      <span className="activity-outcome">
        <IncludedTransactionStatus transaction={transaction} />
        {amount && <small>{amount}</small>}
      </span>
    </div>
  );
}
