import type { Translate } from "@/i18n/labels";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import { ChevronRight } from "lucide-react";
import { UIIcon } from "@/components/UIIcon";
import { SelectControl } from "@/components/SelectControl";
import { useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import type { TransactionLog } from "@/api/types";
import { formatInteger } from "@/components/format";
import { CopyableField } from "@/components/CopyButton";
import { AddressIdentity } from "@/ens/AddressIdentity";
import {
  flattenLogArgument,
  formatTopicValue,
  isAnonymousDecodedLog,
  type LogArgumentRow,
  type TopicDisplayMode,
  formatLogArgument,
} from "@/components/logFormat";
import { confidenceLabel, yesNo } from "@/i18n/labels";

export function TransactionLogCard({
  log,
  locale,
  compact = false,
  context,
}: {
  log: TransactionLog;
  locale: string;
  compact?: boolean;
  context?: ReactNode;
}) {
  const { t } = useTranslation();
  const [topicModes, setTopicModes] = useState<Record<string, TopicDisplayMode>>({});
  const signature =
    log.decoding.signature ??
    log.decoding.event_name ??
    t("detail.logIndex", { index: formatInteger(log.log_index, locale) });
  const decoded = log.decoding.status === "decoded";
  const anonymous = isAnonymousDecodedLog(
    log.decoding.status,
    log.topics.length,
    log.decoding.arguments,
  );
  const setTopicMode = (index: number, mode: TopicDisplayMode) => {
    setTopicModes((current) => ({ ...current, [String(index)]: mode }));
  };

  const title = log.decoding.protocol === "eip7708" ? t("detail.protocolETHTransfer") : signature;
  const [expanded, setExpanded] = useState(false);
  return (
    <article className={`transaction-log${compact ? " transaction-log-compact" : ""}`}>
      <header className="transaction-log-header">
        <div className="transaction-log-heading">
          {compact ? (
            <Button
              variant="ghost"
              type="button"
              className="event-log-toggle"
              aria-expanded={expanded}
              onClick={() => setExpanded(!expanded)}
            >
              <UIIcon icon={ChevronRight} size={16} />
              <strong>{title}</strong>
              <Badge variant="status" className="event-status">
                {t(logDecodingKey(log.decoding.status))}
              </Badge>
            </Button>
          ) : (
            <strong>{title}</strong>
          )}
          {!compact && !decoded && (
            <small className="transaction-log-status">
              {t(logDecodingKey(log.decoding.status))}
            </small>
          )}
        </div>
        <span className="transaction-log-index">
          <span className="sr-only">
            {t("detail.logIndex", { index: formatInteger(log.log_index, locale) })}
          </span>
          {formatInteger(log.log_index, locale)}
        </span>
      </header>

      {context}
      {(!compact || expanded) && (
        <>
          <div className="transaction-log-address">
            <span className="transaction-log-label">{t("detail.address")}</span>
            <CopyableField value={log.address}>
              <AddressIdentity nameOnly address={log.address} compact={false} />
            </CopyableField>
          </div>

          {log.decoding.arguments.length > 0 && (
            <TransactionLogArgumentsTable decoding={log.decoding} />
          )}

          {log.decoding.warning && (
            <p className="quiet transaction-log-warning">{log.decoding.warning}</p>
          )}

          <details className="transaction-more-details transaction-log-details">
            <summary>
              <UIIcon icon={ChevronRight} className="native-disclosure-icon" />
              {t("detail.moreDetails")}
            </summary>
            <div className="transaction-log-details-content">
              <TransactionLogProvenance log={log} />
              <TransactionLogTopicsAndData
                allowTopicZeroConversion={anonymous}
                data={log.data}
                logIndex={log.log_index}
                onTopicModeChange={setTopicMode}
                topicModes={topicModes}
                topics={log.topics}
              />
            </div>
          </details>
        </>
      )}
    </article>
  );
}

function TransactionLogArgumentsTable({ decoding }: { decoding: TransactionLog["decoding"] }) {
  const { t } = useTranslation();
  const rows = decoding.arguments.flatMap((argument, index) =>
    flattenLogArgument(
      decoding.protocol === "eip7708" && argument.name === "value"
        ? { ...argument, name: "value (wei)" }
        : argument,
      index,
    ),
  );

  return (
    <div className="transaction-log-arguments-scroll" tabIndex={0}>
      <div
        className="transaction-log-arguments-table"
        role="table"
        aria-label={t("detail.eventArguments")}
      >
        <div className="transaction-log-arguments-row transaction-log-arguments-header" role="row">
          <span role="columnheader">{t("detail.argumentName")}</span>
          <span role="columnheader">{t("detail.argumentType")}</span>
          <span role="columnheader">{t("detail.argumentIndexed")}</span>
          <span role="columnheader">{t("detail.argumentData")}</span>
        </div>
        {rows.map((row, index) => (
          <TransactionLogArgumentRow key={`${row.path}:${index}`} row={row} />
        ))}
      </div>
    </div>
  );
}

function TransactionLogArgumentRow({ row }: { row: LogArgumentRow }) {
  const { t } = useTranslation();
  const value = formatLogArgument(row.value);
  return (
    <div
      className={`transaction-log-arguments-row transaction-log-argument-depth-${Math.min(row.depth, 6)}${row.composite ? " transaction-log-argument-composite" : ""}`}
      role="row"
    >
      <span className="transaction-log-argument-name" role="cell">
        {row.path}
      </span>
      <code className="transaction-log-argument-type" role="cell">
        {row.type || "—"}
      </code>
      <span className="transaction-log-argument-indexed" role="cell">
        {row.indexed === undefined ? "—" : yesNo(row.indexed, t)}
      </span>
      <span className="transaction-log-argument-data" role="cell">
        <CopyableField value={value}>
          <code>{value}</code>
        </CopyableField>
      </span>
    </div>
  );
}

function TransactionLogProvenance({ log }: { log: TransactionLog }) {
  const { t } = useTranslation();
  if (log.decoding.protocol === "eip7708") {
    return (
      <section className="transaction-log-provenance" aria-label={t("detail.protocolSource")}>
        <h3>{t("detail.protocolSource")}</h3>
        <p>{t("detail.protocolETHTransfer")}</p>
        <code>{log.decoding.signature ?? "Transfer(address,address,uint256)"}</code>
      </section>
    );
  }
  const source = log.decoding.abi_source;
  const attribution = log.decoding.attribution;
  return (
    <section
      className="transaction-log-provenance"
      aria-labelledby={`log-provenance-${log.log_index}`}
    >
      <h3 id={`log-provenance-${log.log_index}`}>{t("detail.abiProvenance")}</h3>
      <div className="transaction-log-provenance-grid">
        {source && (
          <div className="transaction-log-provenance-card">
            <h4>{t("detail.abiSourceLabel")}</h4>
            <dl>
              <div>
                <dt>{t("detail.sourceKind")}</dt>
                <dd>
                  <Badge variant="status" className="transaction-provenance-badge">
                    {abiSourceKindLabel(source.kind, t)}
                  </Badge>
                </dd>
              </div>
              {source.address && (
                <div>
                  <dt>{t("detail.sourceAddress")}</dt>
                  <dd>
                    <AddressIdentity nameOnly address={source.address} compact={false} copy />
                  </dd>
                </div>
              )}
              {source.code_hash && (
                <div>
                  <dt>{t("detail.sourceCodeHash")}</dt>
                  <dd>
                    <CopyableField value={source.code_hash}>
                      <code>{source.code_hash}</code>
                    </CopyableField>
                  </dd>
                </div>
              )}
              {log.decoding.confidence && (
                <div>
                  <dt>{t("detail.confidence")}</dt>
                  <dd>
                    <Badge variant="status" className="transaction-provenance-badge">
                      {confidenceLabel(log.decoding.confidence, t)}
                    </Badge>
                  </dd>
                </div>
              )}
            </dl>
          </div>
        )}

        <div className="transaction-log-provenance-card">
          <h4>{t("detail.executionProvenance")}</h4>
          <dl>
            <div>
              <dt>{t("detail.emitterAddress")}</dt>
              <dd>
                <AddressIdentity nameOnly address={log.address} compact={false} copy />
              </dd>
            </div>
            {attribution.execution_address && (
              <div>
                <dt>{t("detail.executionAddress")}</dt>
                <dd>
                  <AddressIdentity
                    nameOnly
                    address={attribution.execution_address}
                    compact={false}
                    copy
                  />
                </dd>
              </div>
            )}
            <div>
              <dt>{t("detail.attribution")}</dt>
              <dd>
                <Badge variant="status" className="transaction-provenance-badge">
                  {attributionLabel(attribution.mode, t)}
                </Badge>
              </dd>
            </div>
            <div>
              <dt>{t("detail.tracePath")}</dt>
              <dd>
                <code>[{attribution.trace_path.join(", ")}]</code>
              </dd>
            </div>
          </dl>
        </div>
      </div>
    </section>
  );
}

function TransactionLogTopicsAndData({
  allowTopicZeroConversion,
  data,
  logIndex,
  onTopicModeChange,
  topicModes,
  topics,
}: {
  allowTopicZeroConversion: boolean;
  data: string;
  logIndex: string;
  onTopicModeChange: (index: number, mode: TopicDisplayMode) => void;
  topicModes: Record<string, TopicDisplayMode>;
  topics: readonly string[];
}) {
  const { t } = useTranslation();
  return (
    <>
      <section className="transaction-log-topics" aria-labelledby={`log-topics-${logIndex}`}>
        <h3 id={`log-topics-${logIndex}`}>{t("detail.topics")}</h3>
        <div className="transaction-topic-list">
          {topics.map((topic, index) => {
            const convertible = index > 0 || allowTopicZeroConversion;
            const mode = topicModes[String(index)] ?? "hex";
            const value = formatTopicValue(topic, mode);
            const displayValue = value ?? t("detail.topicUnavailable");
            return (
              <div
                className={`transaction-topic${convertible ? " transaction-topic-convertible" : ""}`}
                key={`${topic}:${index}`}
              >
                <span className="transaction-topic-index" aria-hidden="true">
                  {index}
                </span>
                {!convertible ? (
                  <CopyableField value={topic}>
                    <code>{topic}</code>
                  </CopyableField>
                ) : (
                  <>
                    <Label className="sr-only" htmlFor={`topic-mode-${logIndex}-${index}`}>
                      {t("detail.topicMode", { index })}
                    </Label>
                    <SelectControl
                      aria-label={t("detail.topicMode", { index })}
                      className="topic-mode-select"
                      id={`topic-mode-${logIndex}-${index}`}
                      onChange={(event) =>
                        onTopicModeChange(index, event.target.value as TopicDisplayMode)
                      }
                      value={mode}
                    >
                      <option value="hex">{t("detail.topicModes.hex")}</option>
                      <option value="address">{t("detail.topicModes.address")}</option>
                      <option value="text">{t("detail.topicModes.text")}</option>
                      <option value="number">{t("detail.topicModes.number")}</option>
                    </SelectControl>
                    <CopyableField value={value ?? topic}>
                      <code>{displayValue}</code>
                    </CopyableField>
                  </>
                )}
              </div>
            );
          })}
        </div>
      </section>
      <section className="transaction-log-data" aria-labelledby={`log-data-${logIndex}`}>
        <h3 id={`log-data-${logIndex}`}>{t("detail.data")}</h3>
        <div className="transaction-log-data-value">
          <CopyableField value={data}>
            <code>{data}</code>
          </CopyableField>
        </div>
      </section>
    </>
  );
}

function logDecodingKey(status: string) {
  switch (status) {
    case "decoded":
      return "detail.logDecoded" as const;
    case "ambiguous":
      return "detail.logAmbiguous" as const;
    case "unknown":
      return "detail.logUnknown" as const;
    case "malformed":
      return "detail.logMalformed" as const;
    default:
      return "detail.logUnavailable" as const;
  }
}

function abiSourceKindLabel(value: string, t: Translate): string {
  switch (value) {
    case "exact_address":
      return t("detail.abiSourceKinds.exactAddress");
    case "code_hash":
      return t("detail.abiSourceKinds.codeHash");
    case "proxy_implementation":
      return t("detail.abiSourceKinds.proxyImplementation");
    case "signature_database":
      return t("detail.abiSourceKinds.signatureDatabase");
    case "builtin":
      return t("detail.abiSourceKinds.builtin");
    default:
      return value;
  }
}

function attributionLabel(value: string, t: Translate): string {
  return value === "exact_trace"
    ? t("detail.attributionKinds.exactTrace")
    : t("detail.attributionKinds.addressFallback");
}
