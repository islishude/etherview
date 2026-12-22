import "@/styles/account.css";
import { ArrowLeft, Download } from "lucide-react";
import { CopyableField } from "@/components/CopyButton";
import { UIIcon } from "@/components/UIIcon";
import { Card } from "@/components/ui/card";
import { Label } from "@/components/ui/label";
import { Input } from "@/components/ui/input";
import { Button } from "@/components/ui/button";
import { Message } from "@/components/Message";
import "@/i18n/resources/addressActions";
import { type SubmitEvent, type ReactNode, useState } from "react";
import { Link } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";
import { authErrorTranslationKey, useAuth } from "@/auth/AuthProvider";
import { usePrivateIdentity } from "@/api/privateAccount";
import { downloadAddressCSV, type AddressExportRequest } from "@/api/watchlist";
import { SIWELoginControl } from "@/components/SIWELoginControl";
import { QueryNotice } from "@/components/QueryNotice";
import { SelectControl } from "@/components/SelectControl";
import { useTurnstile } from "@/components/TurnstileChallenge";
import { AccountActionError, useAccountAction } from "@/components/AccountAction";
import { Page } from "./pages";
import "@/components/AddressAccountActions.css";

function AddressActionPage({ address, children }: { address: string; children: ReactNode }) {
  const { t } = useTranslation();
  const auth = useAuth();
  return (
    <Page
      title={t("watchlist.export")}
      description={
        <CopyableField value={address}>
          <code className="address-action-address">{address}</code>
        </CopyableField>
      }
    >
      <Link
        className="inline-flex w-fit items-center gap-2 text-sm"
        to="/address/$address"
        params={{ address }}
      >
        <UIIcon icon={ArrowLeft} />
        {t("watchlist.backToAddress")}
      </Link>
      {auth.loading ? (
        <QueryNotice loading error={null} />
      ) : !auth.enabled || !auth.session.authenticated ? (
        <Card asChild>
          <section className="panel address-action-login">
            <p>{t(!auth.enabled ? "watchlist.signInUnavailable" : "watchlist.exportSignIn")}</p>
            {auth.enabled && <SIWELoginControl label={t("watchlist.signIn")} />}
            {auth.error && <Message type="error">{t(authErrorTranslationKey(auth.error))}</Message>}
          </section>
        </Card>
      ) : (
        children
      )}
    </Page>
  );
}

export function AddressExportPage({ address }: { address: string }) {
  const identity = usePrivateIdentity();
  return (
    <AddressActionPage address={address}>
      <ExportForm key={`${identity}:${address}`} address={address} />
    </AddressActionPage>
  );
}

function utc(value: string) {
  return value.length === 16 ? `${value}:00Z` : `${value}Z`;
}

function ExportError({
  code,
  details,
  setTo,
}: {
  code: string;
  details: unknown;
  setTo: (value: string) => void;
}) {
  const { t } = useTranslation();
  if (details && typeof details === "object") {
    if (
      code === "export_range_unavailable" &&
      "available_from" in details &&
      typeof details.available_from === "string" &&
      "available_to" in details &&
      typeof details.available_to === "string"
    ) {
      const end = details.available_to;
      return (
        <>
          <Message type="error">
            {t("watchlist.exportRange", { from: details.available_from, to: end })}
          </Message>
          <Button type="button" variant="outline" onClick={() => setTo(end.slice(0, 19))}>
            {t("watchlist.useCutoff")}
          </Button>
        </>
      );
    }
    if (
      code === "export_coverage_gap" &&
      "missing_block" in details &&
      typeof details.missing_block === "string" &&
      "missing_time" in details &&
      typeof details.missing_time === "string"
    ) {
      return (
        <Message type="error">
          {t("watchlist.exportGap", { block: details.missing_block, time: details.missing_time })}
        </Message>
      );
    }
  }
  return <AccountActionError code={code} />;
}

function ExportForm({ address }: { address: string }) {
  const { t } = useTranslation();
  const action = useAccountAction();
  const challenge = useTurnstile("csv_export");
  const [downloaded, setDownloaded] = useState<Awaited<ReturnType<typeof downloadAddressCSV>>>();
  const [kind, setKind] = useState<AddressExportRequest["kind"]>("all");
  const [direction, setDirection] = useState<AddressExportRequest["direction"]>("both");
  const [from, setFrom] = useState(() =>
    new Date(Date.now() - 7 * 86400000).toISOString().slice(0, 16),
  );
  const [to, setTo] = useState(() => new Date().toISOString().slice(0, 16));
  async function download(event: SubmitEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!challenge.ready || action.pending) return;
    setDownloaded(undefined);
    const token = challenge.consume({ deferRefresh: true });
    try {
      let result: Awaited<ReturnType<typeof downloadAddressCSV>>;
      const success = await action.run(async (csrf, signal) => {
        result = await downloadAddressCSV(
          { address, kind, direction, from: utc(from), to: utc(to) },
          csrf,
          signal,
          token,
        );
      });
      if (success) setDownloaded(result);
    } finally {
      challenge.refresh();
    }
  }
  return (
    <section
      className="address-actions"
      aria-label={t("watchlist.export")}
      aria-busy={action.pending}
    >
      <form
        id="address-csv-export"
        className="profile-form address-export-form"
        onSubmit={download}
      >
        <p>{t("watchlist.exportHint")}</p>
        <Label className="field-control">
          <span>{t("watchlist.kinds")}</span>
          <SelectControl
            value={kind}
            onChange={(e) => setKind(e.target.value as AddressExportRequest["kind"])}
          >
            <option value="all">{t("watchlist.all")}</option>
            <option value="transaction">{t("watchlist.transactions")}</option>
            <option value="erc20">ERC-20</option>
            <option value="nft">NFT (ERC-721 / ERC-1155)</option>
          </SelectControl>
        </Label>
        <Label className="field-control">
          <span>{t("watchlist.direction")}</span>
          <SelectControl
            value={direction}
            onChange={(e) => setDirection(e.target.value as AddressExportRequest["direction"])}
          >
            {["both", "in", "out"].map((d) => (
              <option key={d} value={d}>
                {t(`watchlist.${d}`)}
              </option>
            ))}
          </SelectControl>
        </Label>
        <Label className="field-control">
          <span>{t("watchlist.fromUTC")}</span>
          <Input
            required
            type="datetime-local"
            step="1"
            value={from}
            onChange={(e) => setFrom(e.target.value)}
          />
        </Label>
        <Label className="field-control">
          <span>{t("watchlist.toUTC")}</span>
          <Input
            required
            type="datetime-local"
            step="1"
            value={to}
            onChange={(e) => setTo(e.target.value)}
          />
        </Label>
        {challenge.challenge}
        <Button className="button primary" disabled={action.pending || !challenge.ready}>
          <UIIcon icon={Download} />{" "}
          {t(action.pending ? "watchlist.loading" : "watchlist.download")}
        </Button>
      </form>

      <ExportError code={action.error} details={action.details} setTo={setTo} />
      {downloaded && <Message type="success">{t("watchlist.downloaded")}</Message>}
      {downloaded?.block && downloaded.through && (
        <p>{t("watchlist.finalizedThrough", downloaded)}</p>
      )}
    </section>
  );
}
