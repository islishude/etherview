import "@/styles/verification.css";
import { NavigationTabs, NavigationTab } from "@/components/ui/tabs";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Alert } from "@/components/ui/alert";
import {
  Table,
  TableHeader,
  TableRow,
  TableHead,
  TableBody,
  TableCell,
} from "@/components/ui/table";
import { Pagination } from "@/components/ui/pagination";
import { useCursorHistory } from "@/api/pagination";
import {
  lazy,
  Suspense,
  useEffect,
  useMemo,
  type KeyboardEvent as ReactKeyboardEvent,
} from "react";
import { Link, useLocation, useNavigate } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { BrowsingEmpty, BrowsingScope } from "@/components/BrowsingScope";
import { QueryNotice } from "@/components/QueryNotice";
import { AbiFunctionExplorer } from "@/contracts/AbiFunctionForm";
import { AddressIdentity } from "@/ens/AddressIdentity";
import { useAddressDelegation, useAddressDelegationHistory } from "@/contracts/delegation";
import { useVerifiedContractArtifact, verifiedArtifactMatchesIdentity } from "@/contracts/proxy";
import { buildDelegatedEOAInteractionTarget } from "@/contracts/targets";

const ContractArtifactPanel = lazy(async () => {
  const module = await import("@/contracts/ContractArtifactPanel");
  return { default: module.ContractArtifactPanel };
});

export type DelegatedAccountTab = "code" | "read-contract" | "write-contract" | "history";

export const DELEGATED_ACCOUNT_TAB_IDS: readonly DelegatedAccountTab[] = [
  "code",
  "read-contract",
  "write-contract",
  "history",
];

export function isDelegatedAccountTabHash(hash: string): hash is DelegatedAccountTab {
  return DELEGATED_ACCOUNT_TAB_IDS.includes(hash.replace(/^#/u, "") as DelegatedAccountTab);
}

function delegatedAccountTabFromHash(hash: string): DelegatedAccountTab | undefined {
  const normalized = hash.replace(/^#/u, "");
  return isDelegatedAccountTabHash(normalized) ? normalized : undefined;
}

export function DelegatedAccountPanel({
  authority,
  currentlyDelegated,
}: {
  authority: string;
  currentlyDelegated: boolean;
}) {
  const { t } = useTranslation();
  const location = useLocation();
  const navigate = useNavigate();
  const requestedTab = delegatedAccountTabFromHash(location.hash);
  const activeTab = requestedTab ?? "code";
  const binding = useAddressDelegation(authority, currentlyDelegated || activeTab !== "history");
  const delegate = binding.data?.status === "delegated" ? (binding.data.delegate ?? "") : "";
  const codeHash =
    binding.data?.status === "delegated" ? binding.data.delegate_code_hash : undefined;
  const artifactRelevant = delegate.length > 0;
  const artifact = useVerifiedContractArtifact(delegate, artifactRelevant, codeHash);
  const artifactPending = artifactRelevant && artifact.isPending;
  const artifactMatches = verifiedArtifactMatchesIdentity(artifact.data, delegate, codeHash);
  const delegatedView = binding.data ? binding.data.status === "delegated" : currentlyDelegated;
  const codeTabLabel = delegatedView ? t("contracts.tabs.code") : t("delegation.tabs.status");
  const targets = useMemo(() => {
    if (!binding.data) return [];
    try {
      return [buildDelegatedEOAInteractionTarget(authority, binding.data)];
    } catch {
      return [];
    }
  }, [authority, binding.data]);
  const historyPager = useCursorHistory(`delegation-history:${authority}`);
  const history = useAddressDelegationHistory(
    authority,
    historyPager.request,
    activeTab === "history",
  );

  const bindingTemporarilyUnavailable =
    binding.error !== undefined && isTemporaryError(binding.error);
  const artifactTemporarilyUnavailable =
    artifactRelevant && artifact.error !== undefined && isTemporaryError(artifact.error);
  const tabs = useMemo(() => {
    const next: Array<{ id: DelegatedAccountTab; label: string }> = [
      { id: "code", label: codeTabLabel },
    ];
    if (binding.data?.status === "delegated" && artifactMatches && artifact.data?.abi) {
      next.push(
        { id: "read-contract", label: t("contracts.tabs.readContract") },
        { id: "write-contract", label: t("contracts.tabs.writeContract") },
      );
    }
    next.push({ id: "history", label: t("delegation.tabs.history") });
    if (
      requestedTab &&
      (binding.isPending ||
        artifactPending ||
        bindingTemporarilyUnavailable ||
        artifactTemporarilyUnavailable) &&
      !next.some((tab) => tab.id === requestedTab)
    ) {
      next.push({
        id: requestedTab,
        label:
          requestedTab === "read-contract"
            ? t("contracts.tabs.readContract")
            : requestedTab === "write-contract"
              ? t("contracts.tabs.writeContract")
              : requestedTab === "history"
                ? t("delegation.tabs.history")
                : codeTabLabel,
      });
    }
    return next;
  }, [
    artifact.data?.abi,
    artifactMatches,
    artifactPending,
    artifactTemporarilyUnavailable,
    binding.data?.status,
    binding.isPending,
    bindingTemporarilyUnavailable,
    codeTabLabel,
    requestedTab,
    t,
  ]);

  useEffect(() => {
    if (
      !requestedTab ||
      binding.isPending ||
      artifactPending ||
      tabs.some((tab) => tab.id === requestedTab)
    )
      return;
    void navigate({
      to: "/address/$address",
      params: { address: authority },
      search: { tab: "delegation" },
      hash: "code",
      replace: true,
    });
  }, [artifactPending, authority, binding.isPending, navigate, requestedTab, tabs]);

  const selectTab = (tabID: DelegatedAccountTab) => {
    void navigate({
      to: "/address/$address",
      params: { address: authority },
      search: { tab: "delegation" },
      hash: tabID,
    });
  };

  const navigateTabs = (
    event: ReactKeyboardEvent<HTMLButtonElement>,
    tabID: DelegatedAccountTab,
  ) => {
    const current = tabs.findIndex((tab) => tab.id === tabID);
    let next = current;
    if (event.key === "ArrowRight") next = (current + 1) % tabs.length;
    else if (event.key === "ArrowLeft") next = (current - 1 + tabs.length) % tabs.length;
    else if (event.key === "Home") next = 0;
    else if (event.key === "End") next = tabs.length - 1;
    else return;
    event.preventDefault();
    const selected = tabs[next];
    if (!selected) return;
    void navigate({
      to: "/address/$address",
      params: { address: authority },
      search: { tab: "delegation" },
      hash: selected.id,
    }).then(() => document.getElementById(`delegated-tab-${selected.id}`)?.focus());
  };

  return (
    <div className="contract-detail-stack">
      <NavigationTabs
        aria-label={t("delegation.sections")}
        aria-orientation="horizontal"
        className="contract-tabs"
        role="tablist"
      >
        {tabs.map((tab) => (
          <NavigationTab key={tab.id}>
            <Button
              variant="ghost"
              aria-controls={`delegated-panel-${tab.id}`}
              aria-selected={activeTab === tab.id}
              className={activeTab === tab.id ? "contract-tab active" : "contract-tab"}
              id={`delegated-tab-${tab.id}`}

              onClick={() => selectTab(tab.id)}
              onKeyDown={(event) => navigateTabs(event, tab.id)}
              role="tab"
              tabIndex={activeTab === tab.id ? 0 : -1}
              type="button"
            >
              {tab.label}
            </Button>
          </NavigationTab>
        ))}
      </NavigationTabs>

      {tabs.map((tab) => (
        <Card key={tab.id} asChild>
          <section
            aria-labelledby={`delegated-tab-${tab.id}`}
            className="panel contract-tab-panel"
            hidden={activeTab !== tab.id}
            id={`delegated-panel-${tab.id}`}

            role="tabpanel"
          >
            {activeTab === tab.id ? (
              <>
                {activeTab === "code" ? (
                  <DelegatedCodePanel
                    artifact={artifact.data}
                    artifactError={artifact.error}
                    artifactLoading={artifactPending}
                    binding={binding.data}
                    bindingError={binding.error}
                    bindingLoading={binding.isPending}
                    delegatedView={delegatedView}
                  />
                ) : null}
                {activeTab === "read-contract" || activeTab === "write-contract" ? (
                  <DelegatedInteractionPanel
                    abi={artifact.data?.abi}
                    artifactError={artifact.error}
                    artifactLoading={artifactPending}
                    artifactMatches={artifactMatches}
                    bindingError={binding.error}
                    bindingLoading={binding.isPending}
                    mode={activeTab === "read-contract" ? "read" : "write"}
                    onBindingChanged={() => void binding.refetch()}
                    targets={targets}
                  />
                ) : null}
                {activeTab === "history" ? (
                  <DelegationHistory
                    data={history.data}
                    error={history.error}
                    loading={history.isPending}
                    busy={history.isFetching}
                    hasPrevious={historyPager.hasPrevious}
                    onNext={historyPager.next}
                    onPrevious={historyPager.previous}
                    onReset={historyPager.reset}
                  />
                ) : null}
              </>
            ) : null}
          </section>
        </Card>
      ))}
    </div>
  );
}

function DelegatedCodePanel({
  artifact,
  artifactError,
  artifactLoading,
  binding,
  bindingError,
  bindingLoading,
  delegatedView,
}: {
  artifact?: Parameters<typeof ContractArtifactPanel>[0]["artifact"];
  artifactError: unknown;
  artifactLoading: boolean;
  binding?: ReturnType<typeof useAddressDelegation>["data"];
  bindingError: unknown;
  bindingLoading: boolean;
  delegatedView: boolean;
}) {
  const { t } = useTranslation();
  const delegated = binding?.status === "delegated";
  const statusOnly = binding !== undefined && !delegated;
  return (
    <div className="delegated-code-stack">
      <Card asChild>
        <section className="panel detail-card" aria-labelledby="delegation-binding-title">
          <h2 id="delegation-binding-title">
            {delegatedView ? t("delegation.currentBinding") : t("delegation.statusTitle")}
          </h2>
          <QueryNotice loading={bindingLoading} error={bindingError} />
          {delegated ? (
            <>
              <Alert asChild>
                <p className="capability-panel context-note" role="note">
                  {t("delegation.securityWarning")}
                </p>
              </Alert>
              <dl className="detail-grid">
                <div className="detail-item">
                  <dt>{t("delegation.authority")}</dt>
                  <dd>
                    <AddressIdentity address={binding.authority} compact={false} link={false} />
                  </dd>
                </div>
                <div className="detail-item">
                  <dt>{t("delegation.status")}</dt>
                  <dd>{t(`delegation.statuses.${binding.status}`)}</dd>
                </div>
                <div className="detail-item">
                  <dt>{t("delegation.delegate")}</dt>
                  <dd>
                    {binding.delegate ? (
                      <AddressIdentity address={binding.delegate} activity compact={false} />
                    ) : (
                      "—"
                    )}
                  </dd>
                </div>
                <div className="detail-item">
                  <dt>{t("delegation.codeHash")}</dt>
                  <dd>
                    <code>{binding.delegate_code_hash ?? "—"}</code>
                  </dd>
                </div>
                <div className="detail-item wide">
                  <dt>{t("delegation.snapshot")}</dt>
                  <dd>
                    <Link to="/blocks/$blockID" params={{ blockID: binding.block_hash }}>
                      <code>{binding.block_number}</code>
                    </Link>
                  </dd>
                </div>
              </dl>
            </>
          ) : null}
          {statusOnly ? (
            <>
              <Alert asChild>
                <p className="capability-panel context-note" role="note">
                  {binding.status === "not_delegated"
                    ? t("delegation.clearedDescription")
                    : t("delegation.unavailableDescription")}
                </p>
              </Alert>
              <dl className="detail-grid">
                <div className="detail-item">
                  <dt>{t("delegation.authority")}</dt>
                  <dd>
                    <code>{binding.authority}</code>
                  </dd>
                </div>
                <div className="detail-item">
                  <dt>{t("delegation.status")}</dt>
                  <dd>{t(`delegation.statuses.${binding.status}`)}</dd>
                </div>
                <div className="detail-item wide">
                  <dt>{t("delegation.snapshot")}</dt>
                  <dd>
                    <Link to="/blocks/$blockID" params={{ blockID: binding.block_hash }}>
                      <code>{binding.block_number}</code>
                    </Link>
                  </dd>
                </div>
              </dl>
            </>
          ) : null}
        </section>
      </Card>
      {delegated ? (
        <Card asChild>
          <section className="panel detail-card" aria-labelledby="delegation-artifact-title">
            <h2 id="delegation-artifact-title">{t("contracts.verifiedArtifact")}</h2>
            <p className="quiet">{t("contracts.readIndependent")}</p>
            <QueryNotice loading={artifactLoading} error={artifactError} />
            {artifact ? (
              <Suspense fallback={<QueryNotice loading error={null} />}>
                <ContractArtifactPanel artifact={artifact} />
              </Suspense>
            ) : null}
          </section>
        </Card>
      ) : null}
    </div>
  );
}

function DelegatedInteractionPanel({
  abi,
  artifactError,
  artifactLoading,
  artifactMatches,
  bindingError,
  bindingLoading,
  mode,
  onBindingChanged,
  targets,
}: {
  abi?: Parameters<typeof AbiFunctionExplorer>[0]["abi"];
  artifactError: unknown;
  artifactLoading: boolean;
  artifactMatches: boolean;
  bindingError: unknown;
  bindingLoading: boolean;
  mode: "read" | "write";
  onBindingChanged: () => void;
  targets: Parameters<typeof AbiFunctionExplorer>[0]["targets"];
}) {
  const { t } = useTranslation();
  return (
    <div className="delegated-interaction-stack">
      <p className="quiet">{t("delegation.interactionTarget")}</p>
      <QueryNotice
        loading={bindingLoading || artifactLoading}
        error={bindingError ?? artifactError}
      />
      {artifactMatches && abi && targets.length > 0 ? (
        <AbiFunctionExplorer
          abi={abi}
          mode={mode}
          onBindingChanged={onBindingChanged}
          targets={targets}
        />
      ) : !bindingLoading && !artifactLoading && !bindingError && !artifactError ? (
        <p className="empty-result">{t("delegation.abiUnavailable")}</p>
      ) : null}
    </div>
  );
}

function DelegationHistory({
  busy,
  hasPrevious,
  data,
  error,
  loading,
  onNext,
  onPrevious,
  onReset,
}: {
  busy: boolean;
  hasPrevious: boolean;
  data?: Awaited<ReturnType<typeof useAddressDelegationHistory>>["data"];
  error: unknown;
  loading: boolean;
  onNext: (cursor: string) => void;
  onPrevious: () => void;
  onReset: () => void;
}) {
  const { t } = useTranslation();
  return (
    <section className="detail-card">
      <h2 id="delegation-history-title">{t("delegation.history")}</h2>
      <QueryNotice loading={loading} error={error} onReset={onReset} />
      <BrowsingScope status={data?.meta.browsing} count={data?.items.length}>
        {data?.items.length === 0 ? (
          <p className="empty-result">
            <BrowsingEmpty>{t("delegation.noHistory")}</BrowsingEmpty>
          </p>
        ) : null}
        {data && data.items.length > 0 ? (
          <div className="table-scroll" tabIndex={0}>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{t("delegation.kind")}</TableHead>
                  <TableHead>{t("delegation.delegate")}</TableHead>
                  <TableHead>{t("table.transaction")}</TableHead>
                  <TableHead>{t("table.block")}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {data.items.map((item) => (
                  <TableRow
                    key={`${item.block_hash}:${item.transaction_hash}:${item.authorization_index}`}
                  >
                    <TableCell>{t(`delegation.kinds.${item.kind}`)}</TableCell>
                    <TableCell>
                      <code>{item.delegate}</code>
                    </TableCell>
                    <TableCell>
                      <Link
                        to="/tx/$hash"
                        params={{ hash: item.transaction_hash }}
                        search={{ tab: "overview" }}
                      >
                        <code>{item.transaction_hash}</code>
                      </Link>
                    </TableCell>
                    <TableCell>
                      <Link to="/blocks/$blockID" params={{ blockID: item.block_hash }}>
                        <code>{item.block_number}</code>
                      </Link>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        ) : null}
      </BrowsingScope>
      {data ? (
        <Pagination
          itemCount={data.items.length}
          onReset={onReset}
          hasPrevious={hasPrevious}
          hasNext={!!data.nextCursor}
          busy={busy}
          className="cursor-pagination"
          aria-label={t("delegation.history")}
        >
          {hasPrevious && (
            <Button
              variant="outline"
              className="button secondary"
              disabled={!hasPrevious || busy}
              onClick={onPrevious}
              type="button"
            >
              {t("pagination.previous")}
            </Button>
          )}
          {data.nextCursor && (
            <Button
              variant="outline"
              className="button secondary"
              disabled={!data.nextCursor || busy}
              onClick={() => data.nextCursor && onNext(data.nextCursor)}
              type="button"
            >
              {t("pagination.next")}
            </Button>
          )}
        </Pagination>
      ) : null}
    </section>
  );
}

function isTemporaryError(error: unknown): boolean {
  if (error instanceof TypeError) return true;
  if (typeof error !== "object" || error === null || !("status" in error)) return false;
  const status = (error as { status?: unknown }).status;
  return status === 429 || (typeof status === "number" && status >= 500);
}
