import "@/styles/account.css";
import { Card } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import { Input } from "@/components/ui/input";
import { Checkbox, Radio } from "@/components/ui/checkbox";
import { CopyableField } from "@/components/CopyButton";
import { Message } from "@/components/Message";
import { Link } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";
import { Plus } from "lucide-react";
import { UIIcon } from "@/components/UIIcon";
import { BrowserPushPanel } from "./BrowserPushPanel";
import { useTranslation } from "react-i18next";
import { useWatches } from "@/api/privateAccount";
import { AccountActionError, useAccountAction } from "@/components/AccountAction";
import { deleteWatch, saveWatch, type WatchInput, type AddressWatch } from "@/api/watchlist";

const allKinds: WatchInput["kinds"] = ["transaction", "erc20", "erc721", "erc1155"];
export function WatchlistPanel() {
  const { t } = useTranslation();
  const query = useWatches();
  const action = useAccountAction();
  const [showForm, setShowForm] = useState(false);
  const [editing, setEditing] = useState<AddressWatch>();
  const [form, setForm] = useState<WatchInput>({
    address: "",
    label: "",
    kinds: allKinds,
    direction: "both",
    enabled: true,
  });
  function reset() {
    setShowForm(false);
    setEditing(undefined);
    setForm({
      address: "",
      label: "",
      kinds: allKinds,
      direction: "both",
      enabled: true,
    });
  }
  async function submit(event: SubmitEvent<HTMLFormElement>) {
    event.preventDefault();
    if (
      await action.run(
        (csrf, signal) => saveWatch(form, csrf, signal, editing?.id),
        t(editing ? "watchlist.saved" : "watchlist.added"),
      )
    )
      reset();
  }
  return (
    <Card asChild>
      <section className="panel watchlist-panel">
        <header className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-3">
            <h2 className="m-0 text-lg font-semibold">{t("watchlist.title")}</h2>
            {query.data && (
              <span className="text-sm text-muted-foreground tabular-nums">
                {query.data.length} / 5
              </span>
            )}
          </div>
          {!showForm && (
            <Button
              variant="outline"
              className="button secondary inline-button account-action"
              disabled={query.isPending || query.isError || (query.data?.length ?? 0) >= 5}
              onClick={() => setShowForm(true)}
            >
              <UIIcon icon={Plus} />
              {t("watchlist.add")}
            </Button>
          )}
        </header>
        {showForm && (
          <form className="account-create-form" onSubmit={submit}>
            <p className="m-0 text-sm text-muted-foreground">{t("watchlist.hint")}</p>
            {editing ? (
              <dl className="m-0 grid min-w-0 gap-1.5 text-sm">
                <dt className="font-medium text-muted-foreground">{t("watchlist.address")}</dt>
                <dd className="m-0 min-w-0">
                  <CopyableField value={editing.address}>
                    <code>{editing.address}</code>
                  </CopyableField>
                </dd>
              </dl>
            ) : (
              <Label className="field-control">
                {t("watchlist.address")}
                <Input
                  required
                  value={form.address}
                  onChange={(e) => setForm({ ...form, address: e.target.value })}
                />
              </Label>
            )}
            <Label className="field-control">
              {t("watchlist.label")}
              <Input
                maxLength={64}
                value={form.label}
                onChange={(e) => setForm({ ...form, label: e.target.value })}
              />
            </Label>
            <fieldset className="watch-kinds">
              <legend>{t("watchlist.kinds")}</legend>
              {allKinds.map((kind) => (
                <Label key={kind}>
                  <Checkbox
                    checked={form.kinds.includes(kind)}
                    onChange={(e) =>
                      setForm({
                        ...form,
                        kinds: e.target.checked
                          ? [...form.kinds, kind]
                          : form.kinds.filter((k) => k !== kind),
                      })
                    }
                  />
                  {kind === "transaction" ? t("watchlist.transactions") : kind.toUpperCase()}
                </Label>
              ))}
            </fieldset>
            <fieldset className="watch-direction">
              <legend>{t("watchlist.direction")}</legend>
              <div className="watch-direction-options">
                {(["both", "in", "out"] as const).map((direction) => (
                  <Label key={direction}>
                    <Radio
                      className="sr-only"
                      name="watch-direction"
                      value={direction}
                      checked={form.direction === direction}
                      onChange={() => setForm({ ...form, direction })}
                    />
                    <span>{t(`watchlist.${direction}`)}</span>
                  </Label>
                ))}
              </div>
            </fieldset>
            <Label className="flex w-fit cursor-pointer items-center gap-2">
              <Checkbox
                checked={form.enabled}
                onChange={(e) => setForm({ ...form, enabled: e.target.checked })}
              />
              {t("watchlist.enabled")}
            </Label>
            <div className="account-form-actions">
              <Button className="button primary" disabled={action.pending || !form.kinds.length}>
                {editing ? t("watchlist.save") : t("watchlist.add")}
              </Button>
              <Button
                variant="outline"
                className="button secondary"
                type="button"
                disabled={action.pending}
                onClick={reset}
              >
                {t("watchlist.cancel")}
              </Button>
            </div>
          </form>
        )}
        <AccountActionError code={action.error} />
        {action.success && <Message type="success">{action.success}</Message>}
        {query.isError && <AccountActionError inline code="activity_unavailable" />}
        {!showForm &&
          (query.isPending ? (
            <p role="status">{t("watchlist.loading")}</p>
          ) : (
            <ul className="watchlist-items">
              {query.data?.map((item) => (
                <li key={item.id}>
                  <Link to="/address/$address" params={{ address: item.address }}>
                    {item.label || item.address}
                  </Link>
                  {item.label && <code>{item.address}</code>}
                  <span>
                    {item.kinds
                      .map((kind) =>
                        kind === "transaction" ? t("watchlist.transactions") : kind.toUpperCase(),
                      )
                      .join(", ")}{" "}
                    · {t(`watchlist.${item.direction}`)} ·{" "}
                    {item.enabled
                      ? item.start_number
                        ? t("watchlist.afterBlock", { block: item.start_number })
                        : t("watchlist.waiting")
                      : t("watchlist.paused")}
                  </span>
                  <div>
                    <Button
                      variant="outline"
                      className="button secondary"
                      onClick={() => {
                        setShowForm(true);
                        setEditing(item);
                        setForm({
                          address: item.address,
                          label: item.label,
                          kinds: item.kinds,
                          direction: item.direction,
                          enabled: item.enabled,
                        });
                      }}
                    >
                      {t("watchlist.edit")}
                    </Button>
                    <Button
                      variant="outline"
                      className="button secondary"
                      disabled={action.pending}
                      onClick={() =>
                        void action.run(
                          (csrf, signal) => deleteWatch(item.id, csrf, signal),
                          t("watchlist.removed"),
                        )
                      }
                    >
                      {t("watchlist.remove")}
                    </Button>
                  </div>
                </li>
              ))}
            </ul>
          ))}
        {!showForm && query.data?.length === 0 && <p>{t("watchlist.empty")}</p>}
        <BrowserPushPanel />
      </section>
    </Card>
  );
}
