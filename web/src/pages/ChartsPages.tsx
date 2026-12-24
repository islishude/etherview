import { cn } from "@/lib/utils";
import { Badge } from "@/components/ui/badge";
import { Skeleton } from "@/components/ui/skeleton";
import { Card } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import { Input } from "@/components/ui/input";
import {
  Table,
  TableCaption,
  TableHeader,
  TableRow,
  TableHead,
  TableBody,
  TableCell,
} from "@/components/ui/table";
import {
  Activity,
  ArrowDown,
  ArrowRight,
  ArrowUp,
  CircleDot,
  Download,
  RotateCcw,
} from "lucide-react";
import { UIIcon } from "@/components/UIIcon";
import { SelectControl } from "@/components/SelectControl";
import { BrowsingRefreshControl } from "@/components/BrowsingRefreshControl";
import { PageHeading } from "@/components/PageHeading";
import { type SubmitEvent, lazy, Suspense, useEffect, useMemo, useState } from "react";
import { Link } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { usePublicConfig } from "@/api/publicConfig";
import { useChartMetric, useChartOverview } from "@/api/hooks";
import type {
  ChartInterval,
  ChartMetric,
  ChartMetricSeries,
  ChartOverview,
  ChartPoint,
  ChartPreview,
} from "@/api/types";
import { formatGweiFromWei, formatInteger, formatTimestamp } from "@/components/format";
import { QueryNotice } from "@/components/QueryNotice";
import { type ChartPreset, type ChartSearch } from "./chartRoute";

const MetricChart = lazy(async () => {
  const module = await import("@/components/MetricChart");
  return { default: module.MetricChart };
});

const sections: Array<{ key: string; metrics: ChartMetric[] }> = [
  {
    key: "activity",
    metrics: ["failed-transactions", "erc20-transfers", "nft-transfers", "contract-creations"],
  },
  {
    key: "blocksCapacity",
    metrics: ["blocks", "average-block-time", "gas-used"],
  },
  {
    key: "feesBurn",
    metrics: ["average-base-fee", "average-transaction-fee", "priority-fees", "burned-fees"],
  },
  {
    key: "blob",
    metrics: ["blob-gas-used", "average-blob-base-fee", "blob-burned-fees"],
  },
];

const overviewMetrics: ChartMetric[] = [
  "transactions",
  "average-tps",
  "execution-fees",
  "gas-utilization",
];

export function ChartsPage() {
  const { i18n, t } = useTranslation();
  const overview = useChartOverview();
  const publicConfig = usePublicConfig();
  const locale = i18n.resolvedLanguage ?? "en";
  const previews = new Map(
    overview.data?.metrics.map((preview) => [preview.metric, preview]) ?? [],
  );
  const format = (metric: ChartMetric, value?: string) =>
    formatMetricValue(
      metric,
      value,
      locale,
      publicConfig.data?.native_decimals ?? 18,
      publicConfig.data?.native_symbol ?? "",
    );

  return (
    <ChartsPageFrame title={t("page.charts")} description={t("page.chartsDescription")}>
      <QueryNotice loading={overview.isLoading} error={overview.error} />
      {overview.data && (
        <>
          <section className="charts-overview" aria-labelledby="charts-overview-title">
            <div className="charts-section-heading">
              <div>
                <span className="eyebrow">{t("charts.last24Hours")}</span>
                <h2 id="charts-overview-title">{t("charts.overviewStats")}</h2>
              </div>
              <CoverageBadge coverage={overview.data.coverage} />
            </div>
            <div className="charts-overview-grid">
              {overviewMetrics.map((metric) => (
                <PreviewCard
                  format={format}
                  key={metric}
                  metric={metric}
                  preview={previews.get(metric)}
                />
              ))}
            </div>
            {overview.data.pending && (
              <div className="analytics-pending" role="status">
                <UIIcon icon={Activity} size={14} className="live-icon" />
                <div>
                  <strong>{t("charts.backfillPending")}</strong>
                  <p>
                    {t("charts.backfillPendingDetail", {
                      dirty: overview.data.coverage.dirty_hours,
                    })}
                  </p>
                </div>
              </div>
            )}
          </section>
          <div className="chart-categories">
            {sections.map((section) => (
              <section
                className="chart-category"
                key={section.key}
                aria-labelledby={`chart-${section.key}`}
              >
                <h2 id={`chart-${section.key}`}>{t(`charts.categories.${section.key}.title`)}</h2>
                {section.metrics.map((metric) => (
                  <PreviewCard
                    format={format}
                    key={metric}
                    metric={metric}
                    preview={previews.get(metric)}
                  />
                ))}
              </section>
            ))}
          </div>
          <p className="charts-snapshot">
            {t("charts.snapshot")}{" "}
            <Link to="/blocks/$blockID" params={{ blockID: overview.data.snapshot.block_hash }}>
              <code>{overview.data.snapshot.block_number}</code>
            </Link>
          </p>
        </>
      )}
    </ChartsPageFrame>
  );
}

export function ChartMetricPage({
  metric,
  search,
  updateSearch,
}: {
  metric: ChartMetric;
  search: ChartSearch;
  updateSearch: (next: ChartSearch) => void;
}) {
  const { i18n, t } = useTranslation();
  const overview = useChartOverview();
  const publicConfig = usePublicConfig();
  const locale = i18n.resolvedLanguage ?? "en";
  const cutoff = overview.data?.metrics.find((item) => item.metric === metric)?.to_time;
  const range = useMemo(
    () => resolveRange(search, overview.data?.coverage.available_from, cutoff),
    [overview.data?.coverage.available_from, cutoff, search],
  );
  const series = useChartMetric(metric, range.from, range.to, search.interval, range.valid);
  const [fromDate, setFromDate] = useState(range.from.slice(0, 10));
  const [toDate, setToDate] = useState(range.to.slice(0, 10));
  const [resetKey, setResetKey] = useState(0);
  const label = metricLabel(metric, t);
  const nativeDecimals = publicConfig.data?.native_decimals ?? 18;
  const nativeSymbol = publicConfig.data?.native_symbol ?? "";
  const display = (value?: string) =>
    formatMetricValue(metric, value, locale, nativeDecimals, nativeSymbol);

  useEffect(() => {
    setFromDate(range.from.slice(0, 10));
    setToDate(range.to.slice(0, 10));
  }, [range.from, range.to]);

  const choosePreset = (preset: Exclude<ChartPreset, "custom">) => {
    updateSearch({ range: preset, interval: search.interval });
  };
  const submitCustom = (event: SubmitEvent<HTMLFormElement>) => {
    event.preventDefault();
    const from = utcDateStart(fromDate);
    const to = utcDateEnd(toDate);
    if (!from || !to || from >= to) return;
    updateSearch({
      range: "custom",
      from_time: from,
      to_time: to,
      interval: search.interval,
    });
  };

  return (
    <ChartsPageFrame title={label} description={t("charts.detailDescription", { metric: label })}>
      <nav className="chart-breadcrumb" aria-label={t("charts.breadcrumb")}>
        <Link to="/charts">{t("page.charts")}</Link>
        <span aria-hidden="true">/</span>
        <span aria-current="page">{label}</span>
      </nav>
      <Card asChild>
        <section className="panel chart-controls" aria-label={t("charts.controls")}>
          <div className="chart-presets" role="group" aria-label={t("charts.range")}>
            {(["24h", "7d", "30d", "90d", "1y", "all"] as const).map((preset) => (
              <Button
                variant="ghost"
                aria-pressed={search.range === preset}
                className={cn(
                  "hover:border-ui-brand hover:bg-ui-brand-soft hover:text-primary focus-visible:border-ui-brand focus-visible:bg-ui-brand-soft focus-visible:text-primary",
                  search.range === preset && "active border-ui-brand bg-ui-brand-soft text-primary",
                )}
                key={preset}
                onClick={() => choosePreset(preset)}
                type="button"
              >
                {t(`charts.presets.${preset}`)}
              </Button>
            ))}
          </div>
          <form className="chart-custom-range" onSubmit={submitCustom}>
            <Label>
              <span>{t("charts.fromDate")} · UTC</span>
              <Input
                type="date"
                value={fromDate}
                onChange={(event) => setFromDate(event.target.value)}
              />
            </Label>
            <Label>
              <span>{t("charts.toDate")} · UTC</span>
              <Input
                type="date"
                value={toDate}
                onChange={(event) => setToDate(event.target.value)}
              />
            </Label>
            <Button className="button" type="submit">
              {t("charts.apply")}
            </Button>
          </form>
          <Label className="chart-interval">
            <span>{t("charts.intervalControl")}</span>
            <SelectControl
              value={search.interval}
              onChange={(event) =>
                updateSearch({
                  ...search,
                  interval: event.target.value as ChartInterval,
                })
              }
            >
              {(["auto", "hour", "day", "week", "month"] as const).map((interval) => (
                <option key={interval} value={interval}>
                  {t(`charts.intervals.${interval}`)}
                </option>
              ))}
            </SelectControl>
          </Label>
        </section>
      </Card>
      <QueryNotice
        loading={series.isPending || overview.isPending}
        error={series.error ?? overview.error}
      />
      {series.data && (
        <>
          <Card asChild>
            <section className="panel chart-detail-panel" aria-labelledby="chart-detail-title">
              <div className="charts-section-heading">
                <div>
                  <h2 id="chart-detail-title">{t("charts.utcHistory")}</h2>
                </div>
                <div className="chart-actions">
                  <Button
                    variant="ghost"
                    className="button"
                    onClick={() => setResetKey((value) => value + 1)}
                    type="button"
                  >
                    <UIIcon icon={RotateCcw} />
                    {t("charts.resetZoom")}
                  </Button>
                  <Button
                    className="button primary"
                    onClick={() => downloadCSV(series.data)}
                    type="button"
                  >
                    <UIIcon icon={Download} />
                    {t("charts.downloadCSV")}
                  </Button>
                </div>
              </div>
              {(metric === "erc20-transfers" || metric === "nft-transfers") && (
                <p>{t("charts.transferRule", { version: series.data.rule_version ?? "—" })}</p>
              )}
              <section className="chart-summary-grid" aria-label={t("charts.summary")}>
                {(
                  [
                    "current",
                    "highest",
                    "lowest",
                    metricIsAverage(metric) ? "average" : "total",
                  ] as const
                ).map((key) => (
                  <article className="chart-summary-card" key={key}>
                    <span>{t(`charts.summaryLabels.${key}`)}</span>
                    <strong>{display(series.data.summary[key])}</strong>
                  </article>
                ))}
              </section>
              <Suspense fallback={<Skeleton className="metric-detail-chart" aria-hidden="true" />}>
                <MetricChart
                  data={series.data.points}
                  label={label}
                  locale={locale}
                  resetKey={resetKey}
                />
              </Suspense>
              <ExactChartTable
                display={display}
                label={label}
                locale={locale}
                points={series.data.points}
              />
            </section>
          </Card>
          <div className="chart-detail-meta">
            <span>
              {t("charts.intervalControl")}: <code>{series.data.interval}</code>
            </span>
            <span>
              {t("charts.points")}: <code>{series.data.points.length}</code>
            </span>
            <span>
              {t("charts.cutoff")}{" "}
              <time dateTime={series.data.to_time}>
                {formatTimestamp(series.data.to_time, locale)}
              </time>
            </span>
            <span>
              {t("charts.snapshot")}:{" "}
              <Link to="/blocks/$blockID" params={{ blockID: series.data.snapshot.block_hash }}>
                <code>{series.data.snapshot.block_number}</code>
              </Link>
            </span>
          </div>
        </>
      )}
    </ChartsPageFrame>
  );
}

function PreviewCard({
  metric,
  preview,
  format,
}: {
  metric: ChartMetric;
  preview?: ChartPreview;
  format: (metric: ChartMetric, value?: string) => string;
}) {
  const { t, i18n } = useTranslation();
  const value = format(metric, preview?.current_value);
  return (
    <Link
      className="chart-preview-card"
      aria-label={`${t("charts.viewChart")} · ${metricLabel(metric, t)}`}
      to="/charts/$metric"
      params={{ metric }}
      search={{ range: "7d", interval: "auto" }}
    >
      <div className="chart-card-copy">
        <span>{metricLabel(metric, t)}</span>
        <strong className={value.length > 16 ? "long-value" : undefined}>{value}</strong>
        <Change value={preview?.change_percent} />
        {(metric === "erc20-transfers" || metric === "nft-transfers") && preview?.rule_version && (
          <small>{t("charts.transferRule", { version: preview.rule_version })}</small>
        )}
        {preview?.to_time && (
          <small>
            {t("charts.cutoff")}{" "}
            <time dateTime={preview.to_time}>
              {formatTimestamp(preview.to_time, i18n.resolvedLanguage ?? "en")}
            </time>
          </small>
        )}
      </div>
      <Sparkline points={preview?.points ?? []} />
      <UIIcon icon={ArrowRight} />
    </Link>
  );
}

function Sparkline({ points }: { points: ChartPoint[] }) {
  const values = points.map((point) => Number(point.value)).filter(Number.isFinite);
  if (values.length < 2) return null;
  const minimum = Math.min(...values);
  const maximum = Math.max(...values);
  const spread = maximum - minimum || 1;
  const path = values
    .map((value, index) => {
      const x = (index / (values.length - 1)) * 100;
      const y = 34 - ((value - minimum) / spread) * 28;
      return `${x},${y}`;
    })
    .join(" ");
  return (
    <svg className="sparkline" viewBox="0 0 100 40" preserveAspectRatio="none" aria-hidden="true">
      <polyline points={path} />
    </svg>
  );
}

function Change({ value }: { value?: string }) {
  const { t } = useTranslation();
  if (value === undefined)
    return <small className="chart-change neutral">{t("charts.noComparison")}</small>;
  const negative = value.startsWith("-");
  return (
    <small className={`chart-change ${negative ? "negative" : "positive"}`}>
      <UIIcon icon={negative ? ArrowDown : ArrowUp} size={14} /> {value.replace("-", "")}%{" "}
      {t("charts.vsPrevious")}
    </small>
  );
}

function CoverageBadge({ coverage }: { coverage: ChartOverview["coverage"] }) {
  const { t } = useTranslation();
  return (
    <Badge
      variant="status"
      className={`coverage-badge ${coverage.complete ? "complete" : "pending"}`}
    >
      <UIIcon icon={CircleDot} size={14} className="status-icon" />
      {coverage.complete
        ? t("charts.backfillComplete")
        : `${t("charts.backfillInProgress")} · ${coverage.backfill_progress}%`}
    </Badge>
  );
}

function ExactChartTable({
  points,
  label,
  locale,
  display,
}: {
  points: ChartPoint[];
  label: string;
  locale: string;
  display: (value?: string) => string;
}) {
  const { t } = useTranslation();
  return (
    <div
      className="table-scroll chart-exact-table"
      tabIndex={0}
      aria-label={t("charts.exactTable")}
    >
      <Table>
        <TableCaption>{t("charts.exactTableCaption")}</TableCaption>
        <TableHeader>
          <TableRow>
            <TableHead>{t("charts.bucketStart")}</TableHead>
            <TableHead>{t("charts.bucketEnd")}</TableHead>
            <TableHead className="numeric">{label}</TableHead>
            <TableHead className="numeric">{t("charts.exactValue")}</TableHead>
            <TableHead>{t("charts.partial")}</TableHead>
            <TableHead>{t("charts.blockRange")}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {points.map((point) => (
            <TableRow key={point.bucket_start}>
              <TableCell>
                <time dateTime={point.bucket_start}>
                  {formatTimestamp(point.bucket_start, locale)}
                </time>
              </TableCell>
              <TableCell>
                <time dateTime={point.bucket_end}>{formatTimestamp(point.bucket_end, locale)}</time>
              </TableCell>
              <TableCell className="numeric">{display(point.value)}</TableCell>
              <TableCell className="numeric">
                <code>{point.value}</code>
              </TableCell>
              <TableCell>{point.partial ? t("common.yes") : t("common.no")}</TableCell>
              <TableCell>
                <code>
                  {point.from_block} – {point.to_block}
                </code>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  );
}

function ChartsPageFrame({
  title,
  description,
  children,
}: {
  title: string;
  description: string;
  children: React.ReactNode;
}) {
  return (
    <div className="page-stack inner-page charts-page">
      <PageHeading actions={<BrowsingRefreshControl />} title={title} description={description} />
      {children}
    </div>
  );
}

function resolveRange(search: ChartSearch, availableFrom?: string, cutoff?: string) {
  if (search.range === "custom" && search.from_time && search.to_time) {
    return { from: search.from_time, to: search.to_time, valid: search.from_time < search.to_time };
  }
  const now = cutoff ? new Date(cutoff) : new Date();
  const to = now.toISOString();
  if (search.range === "all" && availableFrom) {
    return { from: availableFrom, to, valid: availableFrom < to };
  }
  const milliseconds: Record<Exclude<ChartPreset, "all" | "custom">, number> = {
    "24h": 24 * 60 * 60 * 1_000,
    "7d": 7 * 24 * 60 * 60 * 1_000,
    "30d": 30 * 24 * 60 * 60 * 1_000,
    "90d": 90 * 24 * 60 * 60 * 1_000,
    "1y": 365 * 24 * 60 * 60 * 1_000,
  };
  const effectiveRange = search.range === "all" || search.range === "custom" ? "7d" : search.range;
  const duration = milliseconds[effectiveRange];
  return { from: new Date(now.getTime() - duration).toISOString(), to, valid: true };
}

function utcDateStart(value: string): string | undefined {
  const parsed = new Date(`${value}T00:00:00.000Z`);
  return Number.isNaN(parsed.getTime()) ? undefined : parsed.toISOString();
}

function utcDateEnd(value: string): string | undefined {
  const parsed = new Date(`${value}T00:00:00.000Z`);
  if (Number.isNaN(parsed.getTime())) return undefined;
  parsed.setUTCDate(parsed.getUTCDate() + 1);
  const now = new Date();
  return (parsed > now ? now : parsed).toISOString();
}

function metricLabel(metric: ChartMetric, t: ReturnType<typeof useTranslation>["t"]): string {
  return t(`charts.metrics.${metric}`);
}

function metricIsAverage(metric: ChartMetric) {
  return [
    "average-tps",
    "average-block-time",
    "gas-utilization",
    "average-base-fee",
    "average-transaction-fee",
    "average-blob-base-fee",
  ].includes(metric);
}

function formatMetricValue(
  metric: ChartMetric,
  value: string | undefined,
  locale: string,
  nativeDecimals: number,
  nativeSymbol: string,
): string {
  if (value === undefined) return "—";
  if (
    [
      "execution-fees",
      "average-transaction-fee",
      "priority-fees",
      "burned-fees",
      "blob-burned-fees",
    ].includes(metric)
  ) {
    const formatted = formatScaledDecimal(value, nativeDecimals, locale);
    return `${formatted} ${nativeSymbol}`.trim();
  }
  if (metric === "average-base-fee" || metric === "average-blob-base-fee") {
    return `${formatGweiFromWei(value, locale)} Gwei`;
  }
  if (metric === "gas-utilization") return `${value}%`;
  if (metric === "average-block-time") return `${value} s`;
  if (metric === "average-tps") return value;
  return formatInteger(value, locale);
}

function formatScaledDecimal(value: string, decimals: number, locale: string): string {
  if (!/^(0|[1-9][0-9]*)(\.[0-9]+)?$/.test(value) || decimals < 0) return value;
  const [whole, fraction = ""] = value.split(".");
  const digits = `${whole}${fraction}`.replace(/^0+(?=\d)/, "");
  const sourceScale = fraction.length;
  const targetScale = sourceScale + decimals;
  const padded = digits.padStart(targetScale + 1, "0");
  const integer = padded.slice(0, -targetScale) || "0";
  const decimal = targetScale === 0 ? "" : padded.slice(-targetScale).replace(/0+$/, "");
  const grouped = formatInteger(integer, locale);
  return decimal ? `${grouped}.${decimal.slice(0, 18)}` : grouped;
}

function downloadCSV(series: ChartMetricSeries) {
  const header = "bucket_start,bucket_end,value,partial,from_block,to_block";
  const rows = series.points.map((point) =>
    [
      point.bucket_start,
      point.bucket_end,
      point.value,
      point.partial ? "true" : "false",
      point.from_block,
      point.to_block,
    ].join(","),
  );
  const blob = new Blob([[header, ...rows].join("\n") + "\n"], {
    type: "text/csv;charset=utf-8",
  });
  const link = document.createElement("a");
  const url = URL.createObjectURL(blob);
  link.href = url;
  link.download =
    [
      series.metric,
      series.from_time.slice(0, 10),
      series.to_time.slice(0, 10),
      series.interval,
    ].join("_") + ".csv";
  link.click();
  URL.revokeObjectURL(url);
}
