import { Fragment } from "react";
import { Link } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";
import { ArrowRight, ChevronDown } from "lucide-react";
import type { DeFiAsset, DeFiPosition } from "@/api/heyapi/types.gen";
import { usePublicConfig } from "@/api/publicConfig";
import { Badge } from "@/components/ui/badge";
import { UIIcon } from "@/components/UIIcon";
import { formatInteger, formatTokenAmount, shorten } from "@/components/format";
import { RangeChart } from "./RangeChart";
import { assetDisplay } from "./brands";

type PositionProps = { position: DeFiPosition; locale: string };

export function Positions({ positions, locale }: { positions: DeFiPosition[]; locale: string }) {
  const { t } = useTranslation();
  const rows = (items: DeFiPosition[]) =>
    items.map((p) => <Position key={p.id} position={p} locale={locale} />);
  if (positions[0]?.protocol !== "aave-v3") return rows(positions);
  const groups = (["supply", "borrow", "lending"] as const)
    .map((kind) => ({ kind, items: positions.filter((p) => p.kind === kind) }))
    .filter((g) => g.items.length);
  return (
    <div className="defi-loans">
      {groups.map(({ kind, items }) => (
        <section key={kind}>
          <h4>{t(kind === "borrow" ? "defi.debts" : `defi.kinds.${kind}`)}</h4>
          {rows(items)}
        </section>
      ))}
    </div>
  );
}

function positionDisplay(p: DeFiPosition) {
  const receipts = p.receipt_asset ? [p.receipt_asset] : [];
  const base = {
    receipts,
    receiptLabel: "defi.receiptHolding",
    assets: p.assets,
    assetLabel: "defi.assets",
    titleAssets: p.assets,
  };
  switch (p.kind) {
    case "liquidity-nft":
      return { ...base, layout: "concentrated" };
    case "liquidity":
      return {
        ...base,
        layout: "pool",
        receiptLabel: "defi.lpHolding",
        titleAssets: p.protocol === "curve" ? receipts : p.assets,
      };
    case "staking":
      return { ...base, layout: "staking", receiptLabel: "defi.holding", titleAssets: receipts };
    case "withdrawal":
      return {
        ...base,
        layout: "withdrawal",
        assetLabel: "defi.requested",
        assets: p.requested_asset ? [p.requested_asset] : p.assets,
        titleAssets: [],
      };
    case "supply":
      return { ...base, layout: "lending", assetLabel: "defi.kinds.supply" };
    case "borrow":
      return { ...base, layout: "lending", receiptLabel: "defi.debtReceipt", titleAssets: p.debts };
    case "lending":
      return { ...base, layout: "lending" };
  }
}

function Position({ position: p, locale }: PositionProps) {
  const { t } = useTranslation();
  const unavailable = p.state === "unsupported" || p.state === "unavailable";
  const view = positionDisplay(p);
  const { layout, assets, receipts, titleAssets } = view;
  const receiptLabel = t(view.receiptLabel);
  const assetLabel = t(view.assetLabel);
  const amounts = (items: DeFiAsset[], title: string, icons = true) =>
    items.length > 0 && (
      <div className="defi-amounts">
        {title && <h5>{title}</h5>}
        {items.map((asset, i) => (
          <Amount key={i} asset={asset} locale={locale} icon={icons} />
        ))}
      </div>
    );
  const tokenID =
    p.token_id &&
    (p.token_id.length > 20 ? shorten(p.token_id) : formatInteger(p.token_id, locale));
  const recorded = p.claimable.some((a) => a.amount !== "0");
  const showInDetailsOnly = (code: string) =>
    code === "fees_included_in_reserves" ||
    code === "metapool_underlying_expanded" ||
    (code === "recorded_claimable_may_include_principal" && !recorded);
  const rawGroups: [string, DeFiAsset[]][] = [
    [assetLabel, assets],
    [t("defi.debts"), p.debts],
    [t("defi.unsettled_fees"), p.unsettled_fees],
    [t("defi.claimable"), p.claimable],
    [receiptLabel, receipts],
  ];
  return (
    <article className="defi-position">
      <div className="defi-main">
        {(layout === "concentrated" || unavailable) && (
          <div className="defi-pair">
            <h4>
              <PositionTitle position={p} assets={titleAssets} />
            </h4>
            {p.fee !== undefined && (
              <Badge>
                {t("defi.fee")}: {formatTokenAmount(String(p.fee), 4, locale)}%
              </Badge>
            )}
            {p.token_id !== undefined && (
              <span>
                {t("defi.nft")} #{tokenID}
              </span>
            )}
            {unavailable && <span className="defi-warning">{t(`defi.states.${p.state}`)}</span>}
          </div>
        )}
        {!unavailable &&
          (layout === "concentrated" ? (
            <div className="defi-concentrated">
              <div className="defi-balances">
                {amounts(assets, assetLabel, false)}
                {amounts(p.unsettled_fees, t("defi.unsettled_fees"), false)}
                {recorded && amounts(p.claimable, t("defi.claimable"), false)}
              </div>
              {p.range && <RangeChart range={p.range} assets={assets} locale={locale} />}
            </div>
          ) : layout === "lending" ? (
            <div className="defi-flow">
              {amounts(p.debts, "")}
              {amounts(assets, "")}
              {p.collateral !== undefined && (
                <Badge variant="status" className={p.collateral ? "defi-positive" : ""}>
                  {t("defi.collateral")} · {t(p.collateral ? "defi.enabled" : "defi.disabled")}
                </Badge>
              )}
            </div>
          ) : layout === "withdrawal" ? (
            <div className="defi-flow">
              <h4>
                {t("defi.kinds.withdrawal")} #{tokenID}
              </h4>
              {amounts(assets, assetLabel)}
              {!assets.length && p.receipt_amount && (
                <span>
                  {assetLabel} {formatInteger(p.receipt_amount, locale)}{" "}
                  {t("addressAssets.rawAmount")}
                </span>
              )}
              {p.claim && (
                <span>
                  {t("defi.paid")} {formatTokenAmount(p.claim.amount_wei, 18, locale)} ETH
                </span>
              )}
              {p.claimable.length > 0 && <UIIcon icon={ArrowRight} />}
              {amounts(p.claimable, t("defi.claimable"))}
              <Badge variant="status" className={p.state === "claimable" ? "defi-positive" : ""}>
                {t(`defi.states.${p.state}`)}
              </Badge>
            </div>
          ) : (
            <div className="defi-flow">
              <h4>
                {layout === "staking" ? (
                  t("defi.kinds.staking")
                ) : (
                  <PositionTitle position={p} assets={titleAssets} />
                )}
              </h4>
              {amounts(receipts, receiptLabel)}
              {!!receipts.length && !!assets.length && <UIIcon icon={ArrowRight} />}
              {amounts(assets, assetLabel)}
            </div>
          ))}
      </div>
      <details>
        <summary aria-label={t("defi.details")}>
          <UIIcon icon={ChevronDown} />
        </summary>
        {layout === "lending" && amounts(receipts, receiptLabel)}
        <dl className="defi-details">
          {p.token_id !== undefined && (
            <>
              <dt>{t("defi.nft")}</dt>
              <dd>{p.token_id}</dd>
            </>
          )}
          {rawGroups.map(([label, items], group) =>
            items.map((a, i) => (
              <Fragment key={group + ":" + i}>
                <dt>
                  {label} · <AssetIdentity asset={a} compact />
                </dt>
                <dd>
                  {a.address && <code>{a.address} · </code>}
                  {a.amount} {t("addressAssets.rawAmount")}
                </dd>
              </Fragment>
            )),
          )}
          <dt>{t("defi.contract")}</dt>
          <dd>
            <Link to="/address/$address" params={{ address: p.contract }}>
              {p.contract}
            </Link>
          </dd>
          {p.pool && (
            <>
              <dt>{t("defi.pool")}</dt>
              <dd>
                <Link to="/address/$address" params={{ address: p.pool }}>
                  {p.pool}
                </Link>
              </dd>
            </>
          )}
          {p.pool_id && (
            <>
              <dt>Pool ID</dt>
              <dd>
                <code>{p.pool_id}</code>
              </dd>
            </>
          )}
          {p.claim && (
            <>
              <dt>{t("defi.receiver")}</dt>
              <dd>
                <Link to="/address/$address" params={{ address: p.claim.receiver }}>
                  {p.claim.receiver}
                </Link>
              </dd>
              <dt>{t("defi.paid")} (wei)</dt>
              <dd>{formatInteger(p.claim.amount_wei, locale)}</dd>
              <dt>{t("defi.claimReceipt")}</dt>
              <dd>
                <Link
                  to="/tx/$hash"
                  params={{ hash: p.claim.transaction_hash }}
                  search={{ tab: "logs" }}
                >
                  {p.claim.transaction_hash}
                </Link>{" "}
                #{p.claim.log_index}
              </dd>
            </>
          )}
          {p.receipt_amount !== undefined && !p.receipt_asset && !p.requested_asset && (
            <>
              <dt>{t(layout === "withdrawal" ? "defi.requestedRaw" : "defi.receipt")}</dt>
              <dd>{formatInteger(p.receipt_amount, locale)}</dd>
            </>
          )}
          {p.liquidity !== undefined && (
            <>
              <dt>{t("defi.liquidity")}</dt>
              <dd>{formatInteger(p.liquidity, locale)}</dd>
            </>
          )}
          {p.range && (
            <>
              <dt>{t("defi.range")}</dt>
              <dd>
                {p.range.lower_tick} ≤ tick &lt; {p.range.upper_tick} ·{" "}
                {t(p.range.in_range ? "defi.inRange" : "defi.outOfRange")}
              </dd>
              <dt>{t("defi.currentTick")}</dt>
              <dd>{p.range.current_tick}</dd>
              <dt>sqrtPriceX96</dt>
              <dd>{p.range.sqrt_price_x96}</dd>
            </>
          )}
          {p.tick_spacing !== undefined && (
            <>
              <dt>{t("defi.tickSpacing")}</dt>
              <dd>{p.tick_spacing}</dd>
            </>
          )}
          {p.hook && (
            <>
              <dt>Hook</dt>
              <dd>
                <code>{p.hook}</code>
              </dd>
            </>
          )}
        </dl>
        {p.limitations.filter(showInDetailsOnly).map((code) => (
          <p key={code}>{t(`defi.limitations.${code}`)}</p>
        ))}
      </details>
      {p.limitations
        .filter((code) => !showInDetailsOnly(code))
        .map((code) => (
          <p className="defi-note" key={code}>
            {t(`defi.limitations.${code}`, { defaultValue: t("defi.limitations.unavailable") })}
          </p>
        ))}
    </article>
  );
}

function PositionTitle({ position: p, assets }: { position: DeFiPosition; assets: DeFiAsset[] }) {
  const { t } = useTranslation();
  const { data } = usePublicConfig();
  if (assets.length === 0)
    return (
      <>
        {t(`defi.kinds.${p.kind}`)} ·{" "}
        <Link to="/address/$address" params={{ address: p.contract }} title={p.contract}>
          {shorten(p.contract)}
        </Link>
      </>
    );
  return (
    <>
      {assets.map((asset, index) => (
        <Fragment key={`${asset.address ?? "native"}:${index}`}>
          {index > 0 && " / "}
          <AssetMark icon={assetDisplay(asset, data).icon} />
          <AssetIdentity asset={asset} compact />
        </Fragment>
      ))}
    </>
  );
}
function AssetIdentity({ asset, compact = false }: { asset: DeFiAsset; compact?: boolean }) {
  const { t } = useTranslation();
  const config = usePublicConfig();
  const { name } = assetDisplay(asset, config.data);
  if (asset.kind === "native") return <span>{name || t("defi.native")}</span>;
  if (!asset.address) return <span>{t("defi.unknownToken")}</span>;
  return (
    <span className="defi-asset-identity">
      <Link to="/token/$address" params={{ address: asset.address }} title={asset.address}>
        {name}
      </Link>
      {!compact && asset.symbol && (
        <span className="defi-token-address" title={asset.address}>
          {shorten(asset.address)}
        </span>
      )}
    </span>
  );
}
function AssetMark({ icon }: { icon: string | undefined }) {
  return icon ? <img src={icon} width="22" height="22" alt="" /> : null;
}
function Amount({ asset, locale, icon }: { asset: DeFiAsset; locale: string; icon: boolean }) {
  const { t } = useTranslation();
  const config = usePublicConfig();
  const { decimals, icon: mark } = assetDisplay(asset, config.data);
  return (
    <div className="defi-amount">
      {icon && <AssetMark icon={mark} />}
      <span className="defi-quantity numeric">
        {formatTokenAmount(asset.amount, decimals, locale)}
        {decimals === undefined && <small> {t("addressAssets.rawAmount")}</small>}
      </span>
      <AssetIdentity asset={asset} compact={!!mark} />
    </div>
  );
}
