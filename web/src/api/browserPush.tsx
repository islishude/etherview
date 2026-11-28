import { useEffect, useRef, useState } from "react";
import { useAuth } from "@/auth/AuthProvider";

export function BrowserPushLifetime() {
  const { csrf_token: csrf, expires_at: expiry } = useAuth().session;
  const expired = usePushSessionExpired(expiry);
  const previous = useRef(csrf);
  useEffect(() => {
    const ended = previous.current !== csrf ? previous.current : expired ? csrf : undefined;
    previous.current = csrf;
    if (ended) {
      void import("./browserPushOperations")
        .then(({ clearBrowserPush }) => clearBrowserPush(ended))
        .catch(() => {});
    }
  }, [csrf, expired]);
  return null;
}
export function usePushSessionExpired(expiry: string | undefined) {
  const [expiredAt, setExpiredAt] = useState<string>();
  useEffect(() => {
    if (!expiry) return;
    let timer: ReturnType<typeof setTimeout>;
    const expiresAt = Date.parse(expiry);
    const check = () => {
      const remaining = expiresAt - Date.now();
      if (!Number.isFinite(remaining) || remaining <= 0) {
        setExpiredAt(expiry);
        return;
      }
      setExpiredAt(undefined);
      timer = setTimeout(check, Math.min(remaining, 2_147_483_647));
    };
    check();
    return () => clearTimeout(timer);
  }, [expiry]);
  return Boolean(expiry && expiredAt === expiry);
}
