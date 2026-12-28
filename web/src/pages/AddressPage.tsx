import { TransactionMethodCell } from "@/components/TransactionMethodCell";
import { NavigationTabs, NavigationTab } from "@/components/ui/tabs";
import { Card } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import {
  TableRow,
  TableCell,
  Table,
  TableCaption,
  TableHeader,
  TableHead,
  TableBody,
} from "@/components/ui/table";
import { AddressLogs } from "./AddressLogs";
import { BrowsingScope, BrowsingEmpty } from "@/components/BrowsingScope";
import "./AddressQRCode.css";
import { AddressAssets, type AddressAssetTab } from "./AddressAssets";
import { UIIcon } from "@/components/UIIcon";
import { useCursorHistory } from "@/api/pagination";
import { AddressExportLink, AddressWatchButton } from "@/components/AddressAccountActions";
import { useEffect, useRef, useState } from "react";
import { Link, useLocation, useNavigate } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";
import { QRCodeSVG } from "qrcode.react";
import { QrCode, X } from "lucide-react";
import { isAddress } from "viem";

import { usePublicConfig } from "@/api/publicConfig";
import {
  useAddressERC20Transfers,
  useAddressInternalTransactions,
  useAddressNFTTransfers,
  useAddressTransactions,
  useAddressWithdrawals,
  useAddressUserOperations,
  useAddress,
} from "@/api/hooks";
import { ContractPage, isContractTabHash } from "./ContractPage";
import {
  DelegatedAccountPanel,
  isDelegatedAccountTabHash,
} from "@/contracts/DelegatedAccountPanel";
import type {
  AddressInternalTransaction,
  AddressSummary,
  AddressTokenTransfer,
  AddressWithdrawal,
  TransactionSummary,
} from "@/api/types";
import {
  formatEtherFromGwei,
  formatInteger,
  formatNativeAmount,
  formatRelativeTimestamp,
  shorten,
} from "@/components/format";
import { CopyableField } from "@/components/CopyButton";
import { usePrimaryName } from "@/ens/AddressNamesProvider";
import { AddressIdentity, isSystemAddress } from "@/ens/AddressIdentity";
import { QueryNotice } from "@/components/QueryNotice";
import { UserOperationTable } from "@/components/UserOperationTable";
import {
  CORE_PAGE_SIZE,
  CursorPagination,
  Detail,
  DetailList,
  FinalityBadge,
  NFTTokenIDLink,
  Page,
  formatTokenEventAmount,
  isNFTStandard,
} from "./pages";
import { tokenStandardLabel } from "@/i18n/labels";
import { TransactionStatusBadge } from "@/components/TransactionStatus";

type AddressTab =
  | "logs"
  | "transactions"
  | "internal-transactions"
  | "withdrawals"
  | "erc20-transfers"
  | "nft-transfers"
  | "assets"
  | "user-operations"
  | "delegation"
  | "contract";

export function AddressDetailPage({
  address,
  tab,
  asset = "tokens",
}: {
  address: string;
  tab: string;
  asset?: AddressAssetTab;
}) {
  const { i18n, t } = useTranslation();
  const location = useLocation();
  const navigate = useNavigate();
  const requestedHash = location.hash.replace(/^#/u, "");
  const contractHash = isContractTabHash(requestedHash);
  const delegationHash = isDelegatedAccountTabHash(requestedHash);
  const transactionPager = useCursorHistory(`address-transactions:${address}`);
  const internalPager = useCursorHistory(`address-internal-transactions:${address}`);
  const withdrawalPager = useCursorHistory(`address-withdrawals:${address}`);
  const erc20Pager = useCursorHistory(`address-erc20-transfers:${address}`);
  const nftTransferPager = useCursorHistory(`address-nft-transfers:${address}`);
  const userOperationPager = useCursorHistory(`address-user-operations:${address}`);
  const account = useAddress(address);
  const publicConfig = usePublicConfig();
  const userOperationsEnabled = publicConfig.data?.features.user_operations === true;
  const contractAvailable = account.data?.type === "contract" && Boolean(account.data.code_hash);
  const logsAvailable = account.data?.type === "contract" || isSystemAddress(address);
  const currentlyDelegated = account.data?.type === "delegated_eoa";
  const delegationAvailable = currentlyDelegated || Boolean(account.data?.has_delegation_history);
  const activeTab: AddressTab =
    account.data?.type === "contract" && contractHash
      ? "contract"
      : (account.isPending || delegationAvailable) && delegationHash
        ? "delegation"
        : isAddressTab(tab) &&
            (tab !== "logs" || logsAvailable) &&
            (tab !== "delegation" || account.isPending || delegationAvailable) &&
            (tab !== "user-operations" || userOperationsEnabled)
          ? tab
          : "transactions";
  const transactions = useAddressTransactions(
    address,
    transactionPager.request,
    activeTab === "transactions" && isAddress(address),
    CORE_PAGE_SIZE,
  );
  const internalTransactions = useAddressInternalTransactions(
    address,
    internalPager.request,
    activeTab === "internal-transactions" && isAddress(address),
    CORE_PAGE_SIZE,
  );
  const withdrawals = useAddressWithdrawals(
    address,
    withdrawalPager.request,
    activeTab === "withdrawals" && isAddress(address),
    CORE_PAGE_SIZE,
  );
  const erc20Transfers = useAddressERC20Transfers(
    address,
    erc20Pager.request,
    activeTab === "erc20-transfers" && isAddress(address),
    CORE_PAGE_SIZE,
  );
  const nftTransfers = useAddressNFTTransfers(
    address,
    nftTransferPager.request,
    activeTab === "nft-transfers" && isAddress(address),
    CORE_PAGE_SIZE,
  );
  const userOperations = useAddressUserOperations(
    address,
    userOperationPager.request,
    activeTab === "user-operations" && isAddress(address) && userOperationsEnabled,
  );
  const nativeDecimals = publicConfig.data?.native_decimals ?? 18;
  const nativeSymbol = publicConfig.data?.native_symbol ?? "";
  const locale = i18n.resolvedLanguage ?? "en";
  const displayAddress = account.data?.address ?? address;
  const title =
    account.data?.type === "contract"
      ? t("page.contract")
      : account.data?.type === "delegated_eoa"
        ? t("page.delegatedAccount")
        : t("page.address");
  useEffect(() => {
    if (!contractHash || delegationHash || account.isPending || account.error || contractAvailable)
      return;
    void navigate({
      to: "/address/$address",
      params: { address },
      search: {},
      hash: "",
      replace: true,
    });
  }, [
    account.error,
    account.isPending,
    address,
    contractAvailable,
    contractHash,
    delegationHash,
    navigate,
  ]);

  return (
    <Page title={title} description={<AddressHeader address={displayAddress} />} mono>
      <QueryNotice loading={account.isLoading} error={account.error} />
      {account.data && (
        <DetailList
          label={t("detail.addressSummary")}
          highlights={
            <>
              <Detail
                label={t("detail.nativeBalance", { symbol: nativeSymbol })}
                value={`${formatNativeAmount(account.data.balance, locale, nativeDecimals)} ${nativeSymbol}`.trim()}
              />
              <Detail label={t("detail.nonce")} value={formatInteger(account.data.nonce, locale)} />
            </>
          }
        >
          <AddressOriginDetails origin={account.data.origin} />
        </DetailList>
      )}
      <NavigationTabs className="transaction-tabs" aria-label={t("detail.addressSections")}>
        {(
          [
            ["transactions", t("addressTab.transactions")],
            ["internal-transactions", t("addressTab.internalTransactions")],
            ["withdrawals", t("addressTab.withdrawals")],
            ["erc20-transfers", t("addressTab.erc20Transfers")],
            ["nft-transfers", t("addressTab.nftTransfers")],
            ["assets", t("addressTab.assets")],
            ...(logsAvailable ? ([["logs", t("addressLogs.title")]] as const) : []),
            ...(userOperationsEnabled
              ? ([["user-operations", t("addressTab.userOperations")]] as const)
              : []),
          ] as const
        ).map(([tabID, label]) => (
          <NavigationTab key={tabID}>
            <Link
              activeOptions={{ exact: true, includeHash: true }}
              activeProps={{ className: "" }}
              className={activeTab === tabID ? "transaction-tab active" : "transaction-tab"}
              to="/address/$address"
              params={{ address }}
              search={{ tab: tabID }}
              hash={() => ""}
              aria-current={activeTab === tabID ? "page" : undefined}
            >
              {label}
            </Link>
          </NavigationTab>
        ))}
        {contractAvailable ? (
          <NavigationTab>
            <Link
              activeOptions={{ exact: true, includeHash: true }}
              activeProps={{ className: "" }}
              aria-current={activeTab === "contract" ? "page" : undefined}
              className={activeTab === "contract" ? "transaction-tab active" : "transaction-tab"}
              hash="code"
              params={{ address: account.data?.address ?? address }}
              search={{}}
              to="/address/$address"
            >
              {t("addressTab.contract")}
            </Link>
          </NavigationTab>
        ) : null}
        {delegationAvailable ? (
          <NavigationTab>
            <Link
              activeOptions={{ exact: true, includeHash: true }}
              activeProps={{ className: "" }}
              aria-current={activeTab === "delegation" ? "page" : undefined}
              className={activeTab === "delegation" ? "transaction-tab active" : "transaction-tab"}
              hash={currentlyDelegated ? "code" : "history"}
              params={{ address }}
              search={{ tab: "delegation" }}
              to="/address/$address"
            >
              {t("addressTab.delegation")}
            </Link>
          </NavigationTab>
        ) : null}
      </NavigationTabs>
      {activeTab === "transactions" && (
        <BrowsingScope
          status={transactions.data?.meta.browsing}
          count={transactions.error ? undefined : transactions.data?.items.length}
        >
          <AddressTransactions
            address={address}
            busy={transactions.isFetching}
            error={transactions.error}
            hasNext={Boolean(transactions.data?.meta.next_cursor)}
            items={transactions.error ? undefined : transactions.data?.items}
            loading={transactions.isLoading}
            locale={locale}
            nativeDecimals={nativeDecimals}
            nativeSymbol={nativeSymbol}
            onNext={() => transactionPager.next(transactions.data?.meta.next_cursor)}
            onPrevious={transactionPager.previous}
            onReset={transactionPager.reset}
            page={transactionPager.page}
            hasPrevious={transactionPager.hasPrevious}
          />
        </BrowsingScope>
      )}
      {activeTab === "internal-transactions" && (
        <BrowsingScope
          status={internalTransactions.data?.meta.browsing}
          count={internalTransactions.error ? undefined : internalTransactions.data?.items.length}
        >
          <AddressInternalTransactions
            address={address}
            busy={internalTransactions.isFetching}
            error={internalTransactions.error}
            hasNext={Boolean(internalTransactions.data?.meta.next_cursor)}
            items={internalTransactions.error ? undefined : internalTransactions.data?.items}
            loading={internalTransactions.isLoading}
            locale={locale}
            nativeDecimals={nativeDecimals}
            nativeSymbol={nativeSymbol}
            onNext={() => internalPager.next(internalTransactions.data?.meta.next_cursor)}
            onPrevious={internalPager.previous}
            onReset={internalPager.reset}
            page={internalPager.page}
            hasPrevious={internalPager.hasPrevious}
          />
        </BrowsingScope>
      )}
      {activeTab === "withdrawals" && (
        <BrowsingScope
          status={withdrawals.data?.meta.browsing}
          count={withdrawals.error ? undefined : withdrawals.data?.items.length}
        >
          <AddressWithdrawals
            busy={withdrawals.isFetching}
            error={withdrawals.error}
            hasNext={Boolean(withdrawals.data?.meta.next_cursor)}
            hasPrevious={withdrawalPager.hasPrevious}
            items={withdrawals.error ? undefined : withdrawals.data?.items}
            loading={withdrawals.isLoading}
            locale={locale}
            onNext={() => withdrawalPager.next(withdrawals.data?.meta.next_cursor)}
            onPrevious={withdrawalPager.previous}
            onReset={withdrawalPager.reset}
            page={withdrawalPager.page}
          />
        </BrowsingScope>
      )}
      {activeTab === "erc20-transfers" && (
        <BrowsingScope
          status={erc20Transfers.data?.meta.browsing}
          count={erc20Transfers.error ? undefined : erc20Transfers.data?.items.length}
        >
          <AddressTokenTransfers
            address={address}
            busy={erc20Transfers.isFetching}
            error={erc20Transfers.error}
            hasNext={Boolean(erc20Transfers.data?.meta.next_cursor)}
            items={erc20Transfers.error ? undefined : erc20Transfers.data?.items}
            loading={erc20Transfers.isLoading}
            locale={locale}
            onNext={() => erc20Pager.next(erc20Transfers.data?.meta.next_cursor)}
            onPrevious={erc20Pager.previous}
            onReset={erc20Pager.reset}
            page={erc20Pager.page}
            hasPrevious={erc20Pager.hasPrevious}
            title={t("addressTab.erc20Transfers")}
          />
        </BrowsingScope>
      )}
      {activeTab === "nft-transfers" && (
        <BrowsingScope
          status={nftTransfers.data?.meta.browsing}
          count={nftTransfers.error ? undefined : nftTransfers.data?.items.length}
        >
          <AddressTokenTransfers
            address={address}
            busy={nftTransfers.isFetching}
            error={nftTransfers.error}
            hasNext={Boolean(nftTransfers.data?.meta.next_cursor)}
            items={nftTransfers.error ? undefined : nftTransfers.data?.items}
            loading={nftTransfers.isLoading}
            locale={locale}
            onNext={() => nftTransferPager.next(nftTransfers.data?.meta.next_cursor)}
            onPrevious={nftTransferPager.previous}
            onReset={nftTransferPager.reset}
            page={nftTransferPager.page}
            hasPrevious={nftTransferPager.hasPrevious}
            title={t("addressTab.nftTransfers")}
          />
        </BrowsingScope>
      )}
      {activeTab === "logs" && <AddressLogs address={address} />}
      {activeTab === "assets" && <AddressAssets address={address} asset={asset} />}
      {activeTab === "user-operations" && (
        <BrowsingScope
          status={userOperations.data?.meta.browsing}
          count={userOperations.error ? undefined : userOperations.data?.items.length}
        >
          <Card asChild>
            <section
              className="panel transaction-tab-panel"
              aria-labelledby="address-user-operations-title"
            >
              <h2 id="address-user-operations-title">{t("addressTab.userOperations")}</h2>
              <QueryNotice
                loading={userOperations.isLoading}
                error={userOperations.error}
                onReset={userOperationPager.reset}
              />
              {userOperations.data?.items.length === 0 ? (
                <p className="empty-result">
                  <BrowsingEmpty>{t("state.noUserOperations")}</BrowsingEmpty>
                </p>
              ) : null}
              {userOperations.data && userOperations.data.items.length > 0 ? (
                <UserOperationTable items={userOperations.data.items} />
              ) : null}
              {userOperations.data ? (
                <CursorPagination
                  itemCount={userOperations.data?.items.length ?? 0}
                  onReset={userOperationPager.reset}
                  busy={userOperations.isFetching}
                  hasNext={Boolean(userOperations.data.meta.next_cursor)}
                  hasPrevious={userOperationPager.hasPrevious}
                  label={t("pagination.userOperations")}
                  onNext={() => userOperationPager.next(userOperations.data?.meta.next_cursor)}
                  onPrevious={userOperationPager.previous}
                  page={userOperationPager.page}
                />
              ) : null}
            </section>
          </Card>
        </BrowsingScope>
      )}
      {activeTab === "contract" && contractAvailable ? <ContractPage address={address} /> : null}
      {activeTab === "delegation" && delegationAvailable ? (
        <DelegatedAccountPanel authority={displayAddress} currentlyDelegated={currentlyDelegated} />
      ) : null}
    </Page>
  );
}

function AddressHeader({ address }: { address: string }) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const openButtonRef = useRef<HTMLButtonElement>(null);
  const dialogRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!open) return;
    const openButton = openButtonRef.current;
    dialogRef.current?.focus();
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      event.preventDefault();
      setOpen(false);
    };
    window.addEventListener("keydown", closeOnEscape);
    return () => {
      window.removeEventListener("keydown", closeOnEscape);
      openButton?.focus();
    };
  }, [open]);

  return (
    <>
      <span className="address-header-actions">
        <AddressIdentity
          address={address}
          compact={false}
          copy
          link={false}
          actions={
            isAddress(address) ? (
              <>
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label={t("actions.showQRCode")}
                  aria-haspopup="dialog"
                  className="address-qr-button"
                  onClick={() => setOpen(true)}
                  ref={openButtonRef}
                  type="button"
                >
                  <UIIcon icon={QrCode} size={16} />
                </Button>
                <AddressWatchButton address={address} />
              </>
            ) : null
          }
        />
      </span>
      {open && isAddress(address) ? (
        <div
          className="dialog-backdrop"
          onMouseDown={(event) => {
            if (event.currentTarget === event.target) setOpen(false);
          }}
          role="presentation"
        >
          <div
            aria-labelledby="address-qr-title"
            aria-describedby="address-qr-description"
            aria-modal="true"
            className="qr-dialog"
            onKeyDown={(event) => {
              if (event.key !== "Tab") return;
              const focusable = [
                ...event.currentTarget.querySelectorAll<HTMLElement>(
                  "button:not([disabled]), a[href], [tabindex]:not([tabindex='-1'])",
                ),
              ];
              if (focusable.length === 0) {
                event.preventDefault();
                event.currentTarget.focus();
                return;
              }
              const first = focusable[0]!;
              const last = focusable.at(-1)!;
              if (event.shiftKey && document.activeElement === first) {
                event.preventDefault();
                last.focus();
              } else if (!event.shiftKey && document.activeElement === last) {
                event.preventDefault();
                first.focus();
              } else if (document.activeElement === event.currentTarget) {
                event.preventDefault();
                (event.shiftKey ? last : first).focus();
              }
            }}
            ref={dialogRef}
            role="dialog"
            tabIndex={-1}
          >
            <div className="qr-dialog-heading">
              <div className="qr-dialog-title">
                <span className="qr-dialog-icon">
                  <UIIcon icon={QrCode} size={20} />
                </span>
                <h2 id="address-qr-title">{t("detail.addressQRCode")}</h2>
              </div>
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label={t("common.close")}
                className="dialog-close"
                onClick={() => setOpen(false)}
                type="button"
              >
                <UIIcon icon={X} />
              </Button>
            </div>
            <p id="address-qr-description" className="qr-dialog-description">
              {t("detail.addressQRDescription")}
            </p>
            <div className="qr-code-surface">
              <QRCodeSVG
                bgColor="#ffffff"
                fgColor="#111111"
                marginSize={4}
                level="M"
                size={240}
                title={t("detail.addressQRCode")}
                value={address}
              />
            </div>
            <div className="qr-address">
              <span className="qr-address-label">{t("page.address")}</span>
              <CopyableField value={address}>
                <code>{address}</code>
              </CopyableField>
            </div>
          </div>
        </div>
      ) : null}
    </>
  );
}

function AddressOriginDetails({ origin }: { origin?: AddressSummary["origin"] }) {
  const { t } = useTranslation();
  if (!origin) {
    return <Detail label={t("detail.origin")} value={t("state.originUnavailable")} wide />;
  }
  const blockOrigin = origin.kind === "withdrawal" || origin.kind === "block_fee_recipient";
  const sourceLabel =
    origin.kind === "contract_creation"
      ? t("detail.contractCreator")
      : origin.kind === "withdrawal"
        ? t("detail.blockWithdrawal")
        : origin.kind === "block_fee_recipient"
          ? t("detail.blockFeeRecipient")
          : t("detail.fundedBy");
  const transactionLabel =
    origin.kind === "contract_creation"
      ? t("detail.creationTransaction")
      : t("detail.fundingTransaction");
  if (origin.state === "genesis") {
    return (
      <>
        <Detail label={sourceLabel} value={t("state.originGenesis")} />
        <Detail label={transactionLabel} value={t("state.originGenesis")} />
      </>
    );
  }
  if (origin.state === "unavailable") {
    return <Detail label={sourceLabel} value={t("state.originUnavailable")} wide />;
  }
  if (origin.state === "not_found") {
    return <Detail label={sourceLabel} value="—" />;
  }
  if (blockOrigin) {
    return (
      <>
        <Detail
          label={sourceLabel}
          mono
          value={
            origin.block_hash ? (
              <Link
                to="/blocks/$blockID"
                params={{ blockID: origin.block_hash }}
                search={{ tab: "overview" }}
              >
                {origin.block_hash}
              </Link>
            ) : undefined
          }
        />
        {origin.kind === "withdrawal" ? (
          <Detail label={t("detail.withdrawalIndex")} value={origin.withdrawal_index} mono />
        ) : null}
      </>
    );
  }
  return (
    <>
      <Detail
        label={sourceLabel}
        value={
          origin.source_address ? (
            <AddressIdentity address={origin.source_address} activity compact={false} copy />
          ) : undefined
        }
      />
      <Detail
        label={transactionLabel}
        mono
        value={
          origin.transaction_hash ? (
            <CopyableField value={origin.transaction_hash}>
              <Link
                aria-label={origin.transaction_hash}
                title={origin.transaction_hash}
                params={{ hash: origin.transaction_hash }}
                search={{ tab: "overview" }}
                to="/tx/$hash"
              >
                {shorten(origin.transaction_hash)}
              </Link>
            </CopyableField>
          ) : undefined
        }
      />
    </>
  );
}

function isAddressTab(tab: string): tab is AddressTab {
  return [
    "logs",
    "transactions",
    "internal-transactions",
    "withdrawals",
    "erc20-transfers",
    "nft-transfers",
    "assets",
    "user-operations",
    "delegation",
  ].includes(tab);
}

interface AddressActivityProps {
  address: string;
  busy: boolean;
  error: unknown;
  hasNext: boolean;
  hasPrevious: boolean;
  loading: boolean;
  locale: string;
  onNext: () => void;
  onPrevious: () => void;
  onReset: () => void;
  page: number;
}

function AddressTransactions({
  address,
  busy,
  error,
  hasNext,
  hasPrevious,
  items,
  loading,
  locale,
  nativeDecimals,
  nativeSymbol,
  onNext,
  onPrevious,
  onReset,
  page,
}: AddressActivityProps & {
  items?: TransactionSummary[];
  nativeDecimals: number;
  nativeSymbol: string;
}) {
  const { t } = useTranslation();
  return (
    <AddressActivitySection
      busy={busy}
      error={error}
      hasNext={hasNext}
      hasPrevious={hasPrevious}
      loading={loading}
      onNext={onNext}
      onPrevious={onPrevious}
      onReset={onReset}
      page={page}
      title={t("addressTab.transactions")}
      footer={<AddressExportLink address={address} />}
      itemCount={items?.length ?? 0}
      empty={items?.length === 0}
    >
      {items && items.length > 0 ? (
        <AddressActivityTable
          label={t("addressTab.transactions")}
          finality
          method
          nativeAmountLabel="value"
          nativeSymbol={nativeSymbol}
          status
        >
          {items.map((transaction) => {
            const destination = transaction.to ?? transaction.contract_address;
            return (
              <TableRow key={`${transaction.block_hash}:${transaction.hash}`}>
                <ActivityIdentity
                  blockNumber={transaction.block_number}
                  hash={transaction.hash}
                  timestamp={transaction.block_timestamp}
                  locale={locale}
                  method={{
                    value: transaction.method,
                    signature: transaction.method_signature,
                  }}
                />
                <TableCell>
                  <TransactionStatusBadge showFinality={false} transaction={transaction} />
                </TableCell>
                <AddressCell nameOnly address={transaction.from} currentAddress={address} />
                <DirectionCell
                  direction={addressDirection(address, transaction.from, destination)}
                />
                <AddressCell
                  nameOnly
                  address={destination}
                  created={!transaction.to && Boolean(destination)}
                  currentAddress={address}
                />
                <TableCell className="numeric">
                  <code>{formatNativeAmount(transaction.value, locale, nativeDecimals)}</code>
                </TableCell>
                <TableCell>
                  <FinalityBadge finality={transaction.finality} />
                </TableCell>
              </TableRow>
            );
          })}
        </AddressActivityTable>
      ) : null}
    </AddressActivitySection>
  );
}

function AddressInternalTransactions({
  address,
  busy,
  error,
  hasNext,
  hasPrevious,
  items,
  loading,
  locale,
  nativeDecimals,
  nativeSymbol,
  onNext,
  onPrevious,
  onReset,
  page,
}: AddressActivityProps & {
  items?: AddressInternalTransaction[];
  nativeDecimals: number;
  nativeSymbol: string;
}) {
  const { t } = useTranslation();
  return (
    <AddressActivitySection
      busy={busy}
      error={error}
      hasNext={hasNext}
      hasPrevious={hasPrevious}
      loading={loading}
      onNext={onNext}
      onPrevious={onPrevious}
      onReset={onReset}
      page={page}
      title={t("addressTab.internalTransactions")}
      itemCount={items?.length ?? 0}
      empty={items?.length === 0}
    >
      {items && items.length > 0 ? (
        <AddressActivityTable
          label={t("addressTab.internalTransactions")}
          action
          nativeSymbol={nativeSymbol}
        >
          {items.map((transaction) => {
            const destination = transaction.created_address ?? transaction.to;
            return (
              <TableRow
                key={`${transaction.block_hash}:${transaction.transaction_hash}:${transaction.path.join(".")}`}
              >
                <ActivityIdentity
                  blockNumber={transaction.block_number}
                  hash={transaction.transaction_hash}
                  timestamp={transaction.block_timestamp}
                  locale={locale}
                />
                <TableCell>
                  <span className="table-primary">
                    {transaction.call_type}
                    {transaction.reverted ? <small>{t("activity.reverted")}</small> : null}
                  </span>
                </TableCell>
                <AddressCell nameOnly address={transaction.from} currentAddress={address} />
                <DirectionCell
                  direction={addressDirection(address, transaction.from, destination)}
                />
                <AddressCell
                  address={destination}
                  created={Boolean(transaction.created_address)}
                  currentAddress={address}
                />
                <TableCell className="numeric">
                  <code>{formatNativeAmount(transaction.value, locale, nativeDecimals)}</code>
                </TableCell>
              </TableRow>
            );
          })}
        </AddressActivityTable>
      ) : null}
    </AddressActivitySection>
  );
}

function AddressWithdrawals({
  busy,
  error,
  hasNext,
  hasPrevious,
  items,
  loading,
  locale,
  onNext,
  onPrevious,
  onReset,
  page,
}: Omit<AddressActivityProps, "address"> & { items?: AddressWithdrawal[] }) {
  const { t } = useTranslation();
  const title = t("addressTab.withdrawals");
  return (
    <section className="detail-section address-activity" aria-label={title}>
      <QueryNotice loading={loading} error={error} onReset={onReset} />
      {items?.length === 0 ? (
        <p className="empty-result" role="status">
          <BrowsingEmpty>{t("state.noAddressWithdrawals")}</BrowsingEmpty>
        </p>
      ) : null}
      {items && items.length > 0 ? (
        <div className="table-scroll" tabIndex={0} aria-label={title}>
          <Table className="address-activity-table">
            <TableCaption className="sr-only">{title}</TableCaption>
            <TableHeader>
              <TableRow>
                <TableHead className="numeric">{t("detail.withdrawalIndex")}</TableHead>
                <TableHead className="numeric">{t("detail.validatorIndex")}</TableHead>
                <TableHead className="numeric">{t("table.block")}</TableHead>
                <TableHead>{t("table.age")}</TableHead>
                <TableHead className="numeric">{t("detail.withdrawalAmount")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {items.map((withdrawal) => (
                <TableRow key={`${withdrawal.block_hash}:${withdrawal.index}`}>
                  <TableCell className="numeric">
                    <code>{formatInteger(withdrawal.index, locale)}</code>
                  </TableCell>
                  <TableCell className="numeric">
                    <code>{formatInteger(withdrawal.validator_index, locale)}</code>
                  </TableCell>
                  <TableCell className="numeric">
                    <Link to="/blocks/$blockID" params={{ blockID: withdrawal.block_hash }}>
                      {formatInteger(withdrawal.block_number, locale)}
                    </Link>
                  </TableCell>
                  <TableCell>
                    {formatRelativeTimestamp(withdrawal.block_timestamp, locale)}
                  </TableCell>
                  <TableCell className="numeric">
                    <code>{formatEtherFromGwei(withdrawal.amount, locale)} Ether</code>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      ) : null}
      {!loading && !error ? (
        <CursorPagination
          itemCount={items?.length ?? 0}
          onReset={onReset}
          busy={busy}
          hasNext={hasNext}
          hasPrevious={hasPrevious}
          label={t("pagination.addressWithdrawals")}
          onNext={onNext}
          onPrevious={onPrevious}
          page={page}
        />
      ) : null}
    </section>
  );
}

function AddressTokenTransfers({
  address,
  busy,
  error,
  hasNext,
  hasPrevious,
  items,
  loading,
  locale,
  onNext,
  onPrevious,
  onReset,
  page,
  title,
}: AddressActivityProps & { items?: AddressTokenTransfer[]; title: string }) {
  const { t } = useTranslation();
  return (
    <AddressActivitySection
      busy={busy}
      error={error}
      hasNext={hasNext}
      hasPrevious={hasPrevious}
      loading={loading}
      onNext={onNext}
      onPrevious={onPrevious}
      onReset={onReset}
      page={page}
      title={title}
      itemCount={items?.length ?? 0}
      empty={items?.length === 0}
    >
      {items && items.length > 0 ? (
        <AddressActivityTable label={title} token>
          {items.map((transfer) => (
            <TableRow
              key={`${transfer.block_hash}:${transfer.transaction_hash}:${transfer.log_index}:${transfer.sub_index}`}
            >
              <ActivityIdentity
                blockNumber={transfer.block_number}
                hash={transfer.transaction_hash}
                timestamp={transfer.block_timestamp}
                locale={locale}
              />
              <TableCell>
                <span className="table-primary">
                  <CopyableField value={transfer.token_address}>
                    {sameAddress(transfer.token_address, address) ? (
                      <code>{shorten(transfer.token_address)}</code>
                    ) : (
                      <Link to="/token/$address" params={{ address: transfer.token_address }}>
                        <code>{shorten(transfer.token_address)}</code>
                      </Link>
                    )}
                  </CopyableField>
                  <small>{tokenStandardLabel(transfer.standard, t)}</small>
                </span>
              </TableCell>
              <AddressCell address={transfer.from} currentAddress={address} />
              <DirectionCell direction={addressDirection(address, transfer.from, transfer.to)} />
              <AddressCell address={transfer.to} currentAddress={address} />
              <TableCell className="numeric">
                <span className="table-primary">
                  {transfer.amount !== undefined ? (
                    <code>{formatTokenEventAmount(transfer, locale)}</code>
                  ) : transfer.token_id !== undefined && isNFTStandard(transfer.standard) ? (
                    <NFTTokenIDLink
                      address={transfer.token_address}
                      compact
                      prefix
                      tokenID={transfer.token_id}
                    />
                  ) : (
                    <code>{transfer.token_id !== undefined ? `#${transfer.token_id}` : "—"}</code>
                  )}
                  {transfer.amount !== undefined &&
                  transfer.token_id !== undefined &&
                  isNFTStandard(transfer.standard) ? (
                    <small>
                      <NFTTokenIDLink
                        address={transfer.token_address}
                        compact
                        prefix
                        tokenID={transfer.token_id}
                      />
                    </small>
                  ) : null}
                </span>
              </TableCell>
            </TableRow>
          ))}
        </AddressActivityTable>
      ) : null}
    </AddressActivitySection>
  );
}

function AddressActivitySection({
  busy,
  children,
  itemCount,
  empty,
  footer,
  error,
  hasNext,
  hasPrevious,
  loading,
  onNext,
  onPrevious,
  onReset,
  page,
  title,
}: Omit<AddressActivityProps, "address" | "locale"> & {
  children: React.ReactNode;
  footer?: React.ReactNode;
  itemCount: number;
  empty: boolean;
  title: string;
}) {
  const { t } = useTranslation();
  return (
    <section className="detail-section address-activity" aria-label={title}>
      <QueryNotice loading={loading} error={error} onReset={onReset} />
      {empty ? (
        <p className="empty-result" role="status">
          <BrowsingEmpty>{t("state.noAddressActivity")}</BrowsingEmpty>
        </p>
      ) : null}
      {children}
      {!loading && !error ? (
        <CursorPagination
          itemCount={itemCount}
          onReset={onReset}
          busy={busy}
          hasNext={hasNext}
          hasPrevious={hasPrevious}
          label={t("pagination.addressActivity")}
          onNext={onNext}
          onPrevious={onPrevious}
          page={page}
        />
      ) : null}
      {footer}
    </section>
  );
}

function AddressActivityTable({
  action,
  children,
  finality,
  label,
  method,
  nativeAmountLabel,
  nativeSymbol,
  status,
  token,
}: {
  action?: boolean;
  children: React.ReactNode;
  finality?: boolean;
  label: string;
  method?: boolean;
  nativeAmountLabel?: "amount" | "value";
  nativeSymbol?: string;
  status?: boolean;
  token?: boolean;
}) {
  const { t } = useTranslation();
  return (
    <div className="table-scroll" tabIndex={0} aria-label={label}>
      <Table className="address-activity-table">
        <TableCaption className="sr-only">{label}</TableCaption>
        <TableHeader>
          <TableRow>
            <TableHead>{t("table.hash")}</TableHead>
            {method ? <TableHead>{t("table.method")}</TableHead> : null}
            <TableHead className="numeric">{t("table.block")}</TableHead>
            <TableHead>{t("table.age")}</TableHead>
            {status ? <TableHead>{t("table.status")}</TableHead> : null}
            {action ? <TableHead>{t("table.action")}</TableHead> : null}
            {token ? <TableHead>{t("table.token")}</TableHead> : null}
            <TableHead>{t("table.from")}</TableHead>
            <TableHead>{t("table.direction")}</TableHead>
            <TableHead>{t("table.to")}</TableHead>
            <TableHead>
              {token
                ? t("detail.amountOrTokenID")
                : nativeAmountLabel === "value"
                  ? t("table.value", { symbol: nativeSymbol ?? "" })
                  : t("detail.nativeAmount", { symbol: nativeSymbol ?? "" })}
            </TableHead>
            {finality ? <TableHead>{t("table.finality")}</TableHead> : null}
          </TableRow>
        </TableHeader>
        <TableBody>{children}</TableBody>
      </Table>
    </div>
  );
}

function ActivityIdentity({
  blockNumber,
  hash,
  locale,
  method,
  timestamp,
}: {
  blockNumber?: string;
  hash: string;
  locale: string;
  method?: { value?: string; signature?: string };
  timestamp?: string;
}) {
  return (
    <>
      <TableCell>
        <Link to="/tx/$hash" params={{ hash }} search={{ tab: "overview" }}>
          <code>{shorten(hash)}</code>
        </Link>
      </TableCell>
      {method ? <TransactionMethodCell method={method.value} signature={method.signature} /> : null}
      <TableCell className="numeric">
        {blockNumber ? (
          <Link to="/blocks/$blockID" params={{ blockID: blockNumber }}>
            {formatInteger(blockNumber, locale)}
          </Link>
        ) : (
          "—"
        )}
      </TableCell>
      <TableCell>{timestamp ? formatRelativeTimestamp(timestamp, locale) : "—"}</TableCell>
    </>
  );
}

function AddressCell({
  address,
  created,
  currentAddress,
  nameOnly = false,
}: {
  address?: string;
  created?: boolean;
  currentAddress: string;
  nameOnly?: boolean;
}) {
  const { t } = useTranslation();
  const primary = usePrimaryName(nameOnly ? (address ?? "") : "");
  if (!address) return <TableCell>—</TableCell>;
  return (
    <TableCell>
      <span className="table-primary">
        <AddressIdentity
          address={address}
          activity
          copy
          nameOnly={nameOnly}
          link={Boolean(nameOnly && primary) || !sameAddress(address, currentAddress)}
        />
        {created ? <small>{t("activity.created")}</small> : null}
      </span>
    </TableCell>
  );
}

function sameAddress(left: string, right: string): boolean {
  return left.toLowerCase() === right.toLowerCase();
}

function DirectionCell({ direction }: { direction: "in" | "out" | "self" }) {
  const { t } = useTranslation();
  return (
    <TableCell>
      <span className={`address-direction ${direction}`}>
        {t(`activity.direction.${direction}`)}
      </span>
    </TableCell>
  );
}

function addressDirection(
  address: string,
  from?: string,
  destination?: string,
): "in" | "out" | "self" {
  const subject = address.toLowerCase();
  const outgoing = from?.toLowerCase() === subject;
  const incoming = destination?.toLowerCase() === subject;
  if (outgoing && incoming) return "self";
  return outgoing ? "out" : "in";
}
