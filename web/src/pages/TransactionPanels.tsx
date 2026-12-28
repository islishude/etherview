import { Card } from "@/components/ui/card";
import {
  Table,
  TableCaption,
  TableHeader,
  TableRow,
  TableHead,
  TableBody,
  TableCell,
} from "@/components/ui/table";
import { BrowsingScope, BrowsingEmpty } from "@/components/BrowsingScope";
import { ChevronRight } from "lucide-react";
import { UIIcon } from "@/components/UIIcon";
import { useCursorHistory } from "@/api/pagination";
import { BlobsPanel, BlobHashList } from "./BlobsPanel";
import { usePublicConfig } from "@/api/publicConfig";
import { Link } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";
import {
  useTransactionInternalTransactions,
  useTransactionAuthorizations,
  useTransactionTokenTransfers,
  useTransactionUserOperations,
} from "@/api/hooks";
import type { TransactionSummary } from "@/api/types";
import { formatInteger, formatNativeAmount, shorten } from "@/components/format";
import { AddressIdentity } from "@/ens/AddressIdentity";
import { DataAvailability, QueryNotice } from "@/components/QueryNotice";
import { CursorPagination, NFTTokenIDLink, formatTokenEventAmount, isNFTStandard } from "./pages";
import { type Translate } from "@/i18n/labels";
import { UserOperationTable } from "@/components/UserOperationTable";
import { FeeSettings } from "./TransactionOverview";

export function TransactionAccessListPanel({
  transaction,
  t,
}: {
  transaction: TransactionSummary;
  t: Translate;
}) {
  return (
    <Card asChild>
      <section className="panel transaction-tab-panel" role="tabpanel">
        <h2>{t("detail.accessList")}</h2>
        {transaction.access_list?.length ? (
          <div className="transaction-log-list">
            {transaction.access_list.map((entry) => (
              <article className="transaction-log" key={entry.address}>
                <header>
                  <strong>
                    <AddressIdentity nameOnly address={entry.address} compact={false} />
                  </strong>
                </header>
                {entry.storage_keys.length > 0 ? (
                  <dl>
                    {entry.storage_keys.map((key) => (
                      <div key={key}>
                        <dt>{t("detail.storageKey")}</dt>
                        <dd>
                          <code>{key}</code>
                        </dd>
                      </div>
                    ))}
                  </dl>
                ) : (
                  <p className="quiet">{t("state.noStorageKeys")}</p>
                )}
              </article>
            ))}
          </div>
        ) : (
          <p className="empty-result">{t("state.emptyAccessList")}</p>
        )}
      </section>
    </Card>
  );
}

export function TransactionBlobPanel({
  transaction,
  locale,
  t,
}: {
  transaction: TransactionSummary;
  locale: string;
  t: Translate;
}) {
  const config = usePublicConfig();
  const archiveEnabled = Boolean(config.data?.features.blobs && transaction.block_hash);
  const hashes = transaction.blob_versioned_hashes ?? [];
  return (
    <Card asChild>
      <section
        className="panel transaction-tab-panel transaction-blob-panel"
        role="tabpanel"
        aria-label={t("detail.blobData")}
      >
        <dl className="blob-transaction-summary">
          <div>
            <dt>{t("detail.blobCount")}</dt>
            <dd>{formatInteger(hashes.length, locale)}</dd>
          </div>
          <div>
            <dt>{t("detail.blobGasFees")}</dt>
            <dd>
              <FeeSettings
                locale={locale}
                entries={[
                  { label: t("detail.blobBaseFee"), value: transaction.blob_base_fee_per_gas },
                  { label: t("detail.feeMax"), value: transaction.max_fee_per_blob_gas },
                ]}
              />
            </dd>
          </div>
        </dl>
        {archiveEnabled ? (
          <BlobsPanel
            hash={transaction.block_hash!}
            transaction={transaction.hash}
            hashes={hashes}
          />
        ) : (
          <BlobHashList hashes={hashes} />
        )}
      </section>
    </Card>
  );
}

export function TransactionAuthorizationsPanel({
  authorizations,
  identityCurrent,
  pager,
  t,
}: {
  authorizations: ReturnType<typeof useTransactionAuthorizations>;
  identityCurrent: boolean;
  pager: ReturnType<typeof useCursorHistory>;
  t: Translate;
}) {
  return (
    <Card asChild>
      <section className="panel transaction-tab-panel" role="tabpanel">
        <QueryNotice loading={authorizations.isLoading} error={authorizations.error} />
        {authorizations.data && !identityCurrent ? (
          <p className="capability-panel">{t("state.transactionIdentityChanged")}</p>
        ) : null}
        {identityCurrent && authorizations.data?.state !== "complete" && authorizations.data ? (
          <DataAvailability state={authorizations.data.state} />
        ) : null}
        {identityCurrent &&
        authorizations.data?.state === "complete" &&
        authorizations.data.items.length === 0 ? (
          <p className="empty-result">{t("state.noAuthorizations")}</p>
        ) : null}
        {identityCurrent &&
        authorizations.data?.state === "complete" &&
        authorizations.data.items.length > 0 ? (
          <div className="transaction-log-list">
            {authorizations.data.items.map((authorization) => (
              <article className="transaction-log" key={authorization.index}>
                <header>
                  <strong>{t("detail.authorizationIndex", { index: authorization.index })}</strong>
                  <span>{authorization.application_status}</span>
                </header>
                <dl>
                  <div>
                    <dt>{t("delegation.authority")}</dt>
                    <dd>
                      <code>{authorization.authority ?? "—"}</code>
                    </dd>
                  </div>
                  <div>
                    <dt>{t("delegation.delegate")}</dt>
                    <dd>
                      <code>{authorization.delegate}</code>
                    </dd>
                  </div>
                  <div>
                    <dt>{t("detail.chainID")}</dt>
                    <dd>
                      <code>{authorization.chain_id}</code>
                    </dd>
                  </div>
                  <div>
                    <dt>{t("detail.nonce")}</dt>
                    <dd>
                      <code>{authorization.nonce}</code>
                    </dd>
                  </div>
                  <div>
                    <dt>{t("detail.signatureStatus")}</dt>
                    <dd>{authorization.signature_status}</dd>
                  </div>
                  <div>
                    <dt>{t("detail.skipReason")}</dt>
                    <dd>{authorization.skip_reason ?? "—"}</dd>
                  </div>
                </dl>
                <details className="transaction-more-details">
                  <summary>
                    <UIIcon icon={ChevronRight} className="native-disclosure-icon" />
                    {t("detail.rawAuthorization")}
                  </summary>
                  <dl>
                    <div>
                      <dt>yParity</dt>
                      <dd>
                        <code>{authorization.y_parity}</code>
                      </dd>
                    </div>
                    <div>
                      <dt>r</dt>
                      <dd>
                        <code>{authorization.r}</code>
                      </dd>
                    </div>
                    <div>
                      <dt>s</dt>
                      <dd>
                        <code>{authorization.s}</code>
                      </dd>
                    </div>
                  </dl>
                </details>
              </article>
            ))}
          </div>
        ) : null}
        {identityCurrent && authorizations.data ? (
          <CursorPagination
            itemCount={authorizations.data?.items.length ?? 0}
            onReset={pager.reset}
            busy={authorizations.isFetching}
            hasNext={Boolean(authorizations.data.next_cursor)}
            hasPrevious={pager.hasPrevious}
            label={t("transactionTabs.authorizations")}
            onNext={() => pager.next(authorizations.data?.next_cursor)}
            onPrevious={pager.previous}
            page={pager.page}
          />
        ) : null}
      </section>
    </Card>
  );
}

export function TransactionUserOperationsPanel({
  blockHash,
  hash,
}: {
  blockHash?: string;
  hash: string;
}) {
  const { t } = useTranslation();
  const pager = useCursorHistory(`transaction-user-operations:${hash}`);
  const operations = useTransactionUserOperations(hash, pager.request);
  const identityCurrent =
    !blockHash ||
    (operations.data?.items ?? []).every((operation) => operation.block_hash === blockHash);
  return (
    <Card asChild>
      <section className="panel transaction-tab-panel" role="tabpanel">
        <BrowsingScope
          status={operations.data?.meta.browsing}
          count={identityCurrent ? operations.data?.items.length : undefined}
        >
          <QueryNotice
            loading={operations.isLoading}
            error={operations.error}
            onReset={pager.reset}
          />
          {operations.data && !identityCurrent ? (
            <p className="capability-panel">{t("state.transactionIdentityChanged")}</p>
          ) : null}
          {identityCurrent && operations.data?.items.length === 0 ? (
            <p className="empty-result">
              <BrowsingEmpty>{t("state.noTransactionUserOperations")}</BrowsingEmpty>
            </p>
          ) : null}
          {identityCurrent && operations.data && operations.data.items.length > 0 ? (
            <UserOperationTable items={operations.data.items} />
          ) : null}
          {identityCurrent && operations.data ? (
            <CursorPagination
              itemCount={operations.data?.items.length ?? 0}
              onReset={pager.reset}
              busy={operations.isFetching}
              hasNext={Boolean(operations.data.meta.next_cursor)}
              hasPrevious={pager.hasPrevious}
              label={t("transactionTabs.user-operations")}
              onNext={() => pager.next(operations.data?.meta.next_cursor)}
              onPrevious={pager.previous}
              page={pager.page}
            />
          ) : null}
        </BrowsingScope>
      </section>
    </Card>
  );
}

type InternalTransactionsResource = ReturnType<typeof useTransactionInternalTransactions>;

type CursorHistory = ReturnType<typeof useCursorHistory>;

export function TransactionInternalTransactionsPanel({
  identityCurrent,
  locale,
  nativeDecimals,
  nativeSymbol,
  pager,
  resource,
  t,
}: {
  identityCurrent: boolean;
  locale: string;
  nativeDecimals: number;
  nativeSymbol: string;
  pager: CursorHistory;
  resource: InternalTransactionsResource;
  t: Translate;
}) {
  return (
    <Card asChild>
      <section
        className="panel transaction-tab-panel"
        role="tabpanel"
        aria-labelledby="transaction-internal-transactions-title"
      >
        <h2 id="transaction-internal-transactions-title">{t("addressTab.internalTransactions")}</h2>
        <QueryNotice loading={resource.isLoading} error={resource.error} />
        {resource.data && !identityCurrent ? (
          <p className="capability-panel">{t("state.transactionIdentityChanged")}</p>
        ) : null}
        {identityCurrent && resource.data?.state !== "complete" && resource.data ? (
          <DataAvailability state={resource.data.state} />
        ) : null}
        {identityCurrent &&
        resource.data?.state === "complete" &&
        resource.data.items.length === 0 ? (
          <p className="empty-result">{t("state.noTransactionInternalTransactions")}</p>
        ) : null}
        {identityCurrent &&
        resource.data?.state === "complete" &&
        resource.data.items.length > 0 ? (
          <div
            className="table-scroll"
            tabIndex={0}
            aria-label={t("addressTab.internalTransactions")}
          >
            <Table>
              <TableCaption className="sr-only">
                {t("addressTab.internalTransactions")}
              </TableCaption>
              <TableHeader>
                <TableRow>
                  <TableHead>{t("detail.callType")}</TableHead>
                  <TableHead>{t("table.from")}</TableHead>
                  <TableHead>{t("table.to")}</TableHead>
                  <TableHead className="numeric">
                    {t("table.value", { symbol: nativeSymbol })}
                  </TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {resource.data.items.map((item) => {
                  const destination = item.created_address ?? item.to;
                  return (
                    <TableRow key={item.path.join(".")}>
                      <TableCell>
                        <span className="transaction-trace-kind">{item.call_type}</span>
                      </TableCell>
                      <TableCell>
                        <AddressIdentity nameOnly address={item.from} copy />
                      </TableCell>
                      <TableCell>
                        {destination ? (
                          <span className="table-primary">
                            <AddressIdentity nameOnly address={destination} copy />
                            {item.created_address ? <small>{t("activity.created")}</small> : null}
                          </span>
                        ) : (
                          "—"
                        )}
                      </TableCell>
                      <TableCell className="numeric">
                        <code>{formatNativeAmount(item.value, locale, nativeDecimals)}</code>
                        {nativeSymbol ? ` ${nativeSymbol}` : ""}
                      </TableCell>
                    </TableRow>
                  );
                })}
              </TableBody>
            </Table>
          </div>
        ) : null}
        {identityCurrent && resource.data ? (
          <CursorPagination
            itemCount={resource.data?.items.length ?? 0}
            onReset={pager.reset}
            busy={resource.isFetching}
            hasNext={Boolean(resource.data.next_cursor)}
            hasPrevious={pager.hasPrevious}
            label={t("addressTab.internalTransactions")}
            onNext={() => pager.next(resource.data?.next_cursor)}
            onPrevious={pager.previous}
            page={pager.page}
          />
        ) : null}
      </section>
    </Card>
  );
}

export function TransactionTokenTransfersPanel({
  tokenTransfers,
  tokenIdentityCurrent,
  tokenPager,
  locale,
  t,
}: {
  tokenTransfers: ReturnType<typeof useTransactionTokenTransfers>;
  tokenIdentityCurrent: boolean;
  tokenPager: ReturnType<typeof useCursorHistory>;
  locale: string;
  t: Translate;
}) {
  return (
    <Card asChild>
      <section className="panel transaction-tab-panel" role="tabpanel">
        <QueryNotice loading={tokenTransfers.isLoading} error={tokenTransfers.error} />
        {tokenTransfers.data && !tokenIdentityCurrent && (
          <p className="capability-panel">{t("state.transactionIdentityChanged")}</p>
        )}
        {tokenIdentityCurrent &&
          tokenTransfers.data?.state !== "complete" &&
          tokenTransfers.data && <DataAvailability state={tokenTransfers.data.state} />}
        {tokenIdentityCurrent &&
          tokenTransfers.data?.state === "complete" &&
          tokenTransfers.data.items.length === 0 && (
            <p className="empty-result">{t("state.noTransactionTokenTransfers")}</p>
          )}
        {tokenIdentityCurrent &&
          tokenTransfers.data?.state === "complete" &&
          tokenTransfers.data.items.length > 0 && (
            <div className="table-scroll" tabIndex={0}>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>{t("table.token")}</TableHead>
                    <TableHead>{t("detail.event")}</TableHead>
                    <TableHead>{t("table.from")}</TableHead>
                    <TableHead>{t("table.to")}</TableHead>
                    <TableHead>{t("detail.amountOrTokenID")}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {tokenTransfers.data.items.map((event) => (
                    <TableRow key={`${event.log_index}:${event.sub_index}`}>
                      <TableCell>
                        <Link to="/token/$address" params={{ address: event.token_address }}>
                          <code>{shorten(event.token_address)}</code>
                        </Link>
                        <small className="table-secondary">{event.standard}</small>
                      </TableCell>
                      <TableCell>{event.kind}</TableCell>
                      <TableCell>
                        <code>{event.from ? shorten(event.from) : "—"}</code>
                      </TableCell>
                      <TableCell>
                        <code>{event.to ? shorten(event.to) : "—"}</code>
                      </TableCell>
                      <TableCell className="numeric">
                        <span className="table-primary">
                          {event.amount !== undefined ? (
                            <code>{formatTokenEventAmount(event, locale)}</code>
                          ) : event.token_id !== undefined && isNFTStandard(event.standard) ? (
                            <NFTTokenIDLink
                              address={event.token_address}
                              tokenID={event.token_id}
                            />
                          ) : (
                            <code>{formatInteger(event.token_id, locale)}</code>
                          )}
                          {event.amount !== undefined &&
                          event.token_id !== undefined &&
                          isNFTStandard(event.standard) ? (
                            <small>
                              <NFTTokenIDLink
                                address={event.token_address}
                                prefix
                                tokenID={event.token_id}
                              />
                            </small>
                          ) : null}
                        </span>
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          )}
        {tokenIdentityCurrent && tokenTransfers.data && (
          <CursorPagination
            itemCount={tokenTransfers.data?.items.length ?? 0}
            onReset={tokenPager.reset}
            busy={tokenTransfers.isFetching}
            hasNext={Boolean(tokenTransfers.data.next_cursor)}
            hasPrevious={tokenPager.hasPrevious}
            label={t("transactionTabs.token-transfers")}
            onNext={() => tokenPager.next(tokenTransfers.data?.next_cursor)}
            onPrevious={tokenPager.previous}
            page={tokenPager.page}
          />
        )}
      </section>
    </Card>
  );
}
