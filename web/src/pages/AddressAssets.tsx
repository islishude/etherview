import { NavigationTabs, NavigationTab } from "@/components/ui/tabs";
import { Link } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";
import { isAddress } from "viem";

import { useAddressERC20Balances, useAddressNFTBalances } from "@/api/hooks";
import { useCursorHistory } from "@/api/pagination";
import type { ERC20Balance, NFTBalance } from "@/api/types";
import { BrowsingEmpty, BrowsingScope } from "@/components/BrowsingScope";
import { formatInteger, formatTokenAmount, shorten } from "@/components/format";
import { QueryNotice } from "@/components/QueryNotice";
import { CORE_PAGE_SIZE, CursorPagination, NFTTokenIDLink } from "./pages";
import { confidenceLabel } from "@/i18n/labels";
import "./AddressAssets.css";
import { AddressDeFi } from "./AddressDeFi";

export type AddressAssetTab = "tokens" | "nfts" | "defi";

export function AddressAssets({ address, asset }: { address: string; asset: AddressAssetTab }) {
  const { t, i18n } = useTranslation();
  const locale = i18n.resolvedLanguage ?? "en";
  const tokenPager = useCursorHistory(`address-erc20-balances:${address}`);
  const nftPager = useCursorHistory(`address-nfts:${address}`);
  const tokens = useAddressERC20Balances(
    address,
    tokenPager.request,
    asset === "tokens" && isAddress(address),
    CORE_PAGE_SIZE,
  );
  const nfts = useAddressNFTBalances(
    address,
    nftPager.request,
    asset === "nfts" && isAddress(address),
    CORE_PAGE_SIZE,
  );
  const query = asset === "tokens" ? tokens : nfts;
  const pager = asset === "tokens" ? tokenPager : nftPager;
  const data = query.error ? undefined : query.data;
  const title = t(asset === "tokens" ? "detail.erc20Balances" : "detail.nftBalances");

  return (
    <div className="address-assets">
      <NavigationTabs className="address-asset-tabs" aria-label={t("addressAssets.navigation")}>
        {(["tokens", "nfts", "defi"] as const).map((kind) => (
          <NavigationTab key={kind}>
            <Link
              to="/address/$address"
              params={{ address }}
              search={{ tab: "assets", asset: kind }}
              hash=""
              activeProps={{ className: "" }}
              className="address-asset-tab"
              aria-current={asset === kind ? "page" : undefined}
            >
              {t(`addressAssets.${kind}`)}
            </Link>
          </NavigationTab>
        ))}
      </NavigationTabs>
      {asset === "defi" ? (
        <AddressDeFi address={address} />
      ) : (
        <section className="address-asset-content" aria-label={title}>
          <h2 className="sr-only">{title}</h2>
          <BrowsingScope status={data?.meta.browsing} count={data?.items.length}>
            {data?.meta.coverage_end &&
              (!data.meta.browsing || data.meta.browsing.state === "complete") && (
                <p className="context-note address-asset-snapshot" role="note">
                  {t(asset === "tokens" ? "detail.assetSnapshot" : "detail.nftSnapshot", {
                    block: formatInteger(data.meta.coverage_end, locale),
                  })}
                </p>
              )}
            <QueryNotice loading={query.isLoading} error={query.error} onReset={pager.reset} />
            {data?.unverified?.length ? (
              <details className="context-note address-asset-snapshot">
                <summary>
                  {t("detail.unverifiedBalances", { total: data.unverified.length })}
                </summary>
                <ul>
                  {data.unverified.map(({ token_address, token_id }) => (
                    <li key={token_address + (token_id ?? "")}>
                      <Link
                        to="/token/$address"
                        params={{ address: token_address }}
                        title={token_address}
                      >
                        {shorten(token_address)}
                      </Link>
                      {token_id !== undefined && <span> #{token_id}</span>}
                    </li>
                  ))}
                </ul>
              </details>
            ) : null}
            {data?.items.length === 0 && !data.unverified?.length && (
              <p className="empty-result address-asset-empty" role="status">
                <BrowsingEmpty>
                  {t(asset === "tokens" ? "state.noERC20Balances" : "state.noNFTBalances")}
                </BrowsingEmpty>
              </p>
            )}
            {asset === "tokens" && !tokens.error && tokens.data && tokens.data.items.length > 0 && (
              <TokenHoldings balances={tokens.data.items} locale={locale} />
            )}
            {asset === "nfts" && !nfts.error && nfts.data && nfts.data.items.length > 0 && (
              <NFTHoldings balances={nfts.data.items} locale={locale} />
            )}
            {data &&
              !query.error &&
              (data.items.length > 0 || pager.hasPrevious || data.meta.next_cursor) && (
                <CursorPagination
                  itemCount={data.items.length}
                  onReset={pager.reset}
                  busy={query.isFetching}
                  hasNext={Boolean(data.meta.next_cursor)}
                  hasPrevious={pager.hasPrevious}
                  label={t(asset === "tokens" ? "pagination.erc20Balances" : "pagination.nfts")}
                  onNext={() => pager.next(data.meta.next_cursor)}
                  onPrevious={pager.previous}
                  page={pager.page}
                />
              )}
          </BrowsingScope>
        </section>
      )}
    </div>
  );
}

function TokenHoldings({ balances, locale }: { balances: ERC20Balance[]; locale: string }) {
  const { t } = useTranslation();
  return (
    <div className="address-token-holdings">
      <div className="address-token-columns" aria-hidden="true">
        <span>{t("table.token")}</span>
        <span>{t("addressAssets.balance")}</span>
      </div>
      <ul className="address-token-list" aria-label={t("detail.erc20Balances")}>
        {balances.map((balance) => (
          <li className="address-token-row" key={balance.token_address}>
            <div className="address-token-identity">
              <Link
                to="/token/$address"
                params={{ address: balance.token_address }}
                title={balance.name || balance.symbol || balance.token_address}
                className="address-token-name"
              >
                {balance.name || balance.symbol || shorten(balance.token_address)}
              </Link>
              <div className="address-token-meta">
                {balance.symbol && <span title={balance.symbol}>{balance.symbol}</span>}
                <code title={balance.token_address}>{shorten(balance.token_address)}</code>
              </div>
            </div>
            <div className="address-token-amount">
              <span
                className="address-asset-quantity"
                title={formatTokenAmount(balance.balance, balance.decimals, locale)}
              >
                {formatTokenAmount(balance.balance, balance.decimals, locale)}
              </span>
              {balance.decimals === undefined && <small>{t("addressAssets.rawAmount")}</small>}
              <small>{confidenceLabel(balance.confidence, t)}</small>
            </div>
          </li>
        ))}
      </ul>
    </div>
  );
}

function NFTHoldings({ balances, locale }: { balances: NFTBalance[]; locale: string }) {
  const { t } = useTranslation();
  return (
    <ul className="address-nft-grid" aria-label={t("detail.nftBalances")}>
      {balances.map((balance) => (
        <li className="address-nft-card" key={`${balance.token_address}:${balance.token_id}`}>
          <h3>
            <NFTTokenIDLink
              address={balance.token_address}
              tokenID={balance.token_id}
              compact
              prefix
            />
          </h3>
          <Link
            className="address-nft-contract"
            to="/token/$address"
            params={{ address: balance.token_address }}
            title={balance.token_address}
          >
            <code>{shorten(balance.token_address)}</code>
          </Link>
          <div className="address-nft-details">
            {BigInt(balance.balance) > 1n && (
              <span>
                {t("addressAssets.quantity", { quantity: formatInteger(balance.balance, locale) })}
              </span>
            )}
            <small>{confidenceLabel(balance.confidence, t)}</small>
          </div>
        </li>
      ))}
    </ul>
  );
}
