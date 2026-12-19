import { LogIn } from "lucide-react";
import { UIIcon } from "./UIIcon";
import { Button } from "@/components/ui/button";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { useAuth } from "@/auth/AuthProvider";
import { useWallet } from "@/wallet/WalletProvider";

interface SIWELoginControlProps {
  full?: boolean;
  compact?: boolean;
  label?: string;
}

export function SIWELoginControl({ full = false, compact = false, label }: SIWELoginControlProps) {
  const { t } = useTranslation();
  const auth = useAuth();
  const wallet = useWallet();
  const [choosing, setChoosing] = useState(false);
  const busy = auth.pending || wallet.connecting || wallet.addingChain;

  useEffect(() => {
    if (wallet.active || auth.session.authenticated || wallet.providers.length <= 1) {
      setChoosing(false);
    }
  }, [auth.session.authenticated, wallet.active, wallet.providers.length]);

  const start = () => {
    if (wallet.active) {
      void auth.login();
      return;
    }
    if (wallet.providers.length === 1) {
      void auth.login(wallet.providers[0]!.uuid);
      return;
    }
    if (wallet.providers.length === 0) return;
    wallet.discover();
    setChoosing(true);
  };

  return (
    <div className={`siwe-login-control${full ? " full" : ""}`}>
      <Button
        variant={compact ? "ghost" : "default"}
        size={compact ? "sm" : "default"}
        className={compact ? "justify-start" : `button primary${full ? " full" : ""}`}
        disabled={busy || (!wallet.active && wallet.providers.length === 0)}
        onClick={start}
        type="button"
      >
        <UIIcon icon={LogIn} />
        {busy ? t("auth.signIn.pending") : (label ?? t("auth.signIn.action"))}
      </Button>
      {choosing && wallet.providers.length > 1 ? (
        <div
          aria-label={t("auth.signIn.chooseWallet")}
          className="wallet-list siwe-wallet-picker"
          role="group"
        >
          {wallet.providers.slice(0, 32).map((provider) => (
            <Button
              variant="ghost"
              className="wallet-option justify-start only:justify-center"
              disabled={busy}
              key={provider.uuid}
              onClick={() => {
                setChoosing(false);
                void auth.login(provider.uuid);
              }}
              type="button"
            >
              <span className="wallet-monogram" aria-hidden="true">
                {provider.name.slice(0, 1).toUpperCase()}
              </span>
              <span>
                <strong>{provider.name}</strong>
                <small>{provider.rdns}</small>
              </span>
            </Button>
          ))}
        </div>
      ) : null}
    </div>
  );
}
