import { useState } from "react";
import { useTranslation } from "react-i18next";
import { ArrowLeftRight } from "lucide-react";
import { usePublicConfig } from "@/api/publicConfig";
import type { DeFiAsset, DeFiRange } from "@/api/heyapi/types.gen";
import { UIIcon } from "@/components/UIIcon";
import { Button } from "@/components/ui/button";
import { shorten } from "@/components/format";

// Tick space is logarithmic. Keep room for the marker on either side even
// when the current tick is far outside a narrow position.
export function RangeChart({
  range,
  assets,
  locale,
}: {
  range: DeFiRange;
  assets: DeFiAsset[];
  locale: string;
}) {
  const [inverse, setInverse] = useState(false);
  const { t } = useTranslation();
  const { data } = usePublicConfig();
  const { lower_tick: lo, upper_tick: hi, current_tick: tick, in_range: inside } = range;
  const decimals = assets.map((a) => (a.kind === "native" ? data?.native_decimals : a.decimals));
  const names = assets.map((a) =>
    a.kind === "native" ? data?.native_symbol : a.symbol || (a.address && shorten(a.address)),
  );
  const below = tick < lo;
  const ratio = (Number(range.sqrt_price_x96) / 2 ** 96) ** 2;
  const quote =
    decimals[0] !== undefined &&
    decimals[1] !== undefined &&
    names[0] &&
    names[1] &&
    names[0] !== names[1] &&
    ratio > 0;
  const reverse = quote && inverse;
  const scale = 10 ** ((decimals[0] ?? 0) - (decimals[1] ?? 0));
  // Only the chart uses approximate prices. Eligibility uses the published
  // half-open tick interval, including exact crossing boundaries.
  const price = (value: number) => {
    const v = reverse ? 1 / (value * scale) : value * scale;
    return v.toLocaleString(locale, {
      maximumSignificantDigits: 7,
      notation: v < 0.00001 || v >= 1e9 ? "scientific" : "standard",
    });
  };
  const low = quote ? price(1.0001 ** (reverse ? hi : lo)) : lo;
  const high = quote ? price(1.0001 ** (reverse ? lo : hi)) : hi;
  const current = quote ? price(ratio) : tick;
  const right = !inside && (reverse ? below : !below);
  // Reserve at most half the chart for an outlying price. At an exclusive
  // endpoint, leave enough separation for the marker to clear the boundary.
  const point = quote ? Math.log(ratio) / Math.log1p(0.0001) : tick;
  const fraction = (point - lo) / (hi - lo);
  const offset = reverse ? 1 - fraction : fraction;
  const gap = inside ? 0 : Math.max(0.08, Math.min(1, Math.abs(offset - (right ? 1 : 0))));
  const width = (inside ? 60 : 76) / (1 + gap);
  const start = inside ? 20 : right ? 12 : 88 - width;
  const end = start + width;
  const x = inside ? start + width * Math.min(1, Math.max(0, offset)) : right ? 88 : 12;
  const status = t(inside ? "defi.inRange" : right ? "defi.above" : "defi.below");
  const label = quote
    ? `≈ ${current} ${reverse ? names[0] : names[1]} / ${reverse ? names[1] : names[0]}`
    : `Tick ${current}`;
  return (
    <div className="defi-range">
      <div className="defi-range-title">
        <strong className={inside ? "defi-success" : "defi-warning"}>{status}</strong>
        <span>
          {t("defi.current")} {label}
        </span>
        {quote && (
          <Button
            size="icon-xs"
            variant="ghost"
            aria-label={t("defi.invert")}
            aria-pressed={inverse}
            onClick={() => setInverse((v) => !v)}
          >
            <UIIcon icon={ArrowLeftRight} size={14} />
          </Button>
        )}
      </div>
      <svg height="24" width="100%" aria-hidden="true">
        <rect width="100%" y="7" height="10" rx="5" fill="var(--surface-strong)" />
        <rect
          x={start + "%"}
          width={end - start + "%"}
          y="7"
          height="10"
          fill="var(--brand)"
          opacity=".62"
        />
        {[start, end].map((n) => (
          <rect key={n} x={n + "%"} width="2" y="3" height="18" fill="var(--brand)" />
        ))}
        <circle
          cx={x + "%"}
          cy="12"
          r="7"
          fill={inside ? "var(--text)" : "var(--warning)"}
          stroke="var(--surface)"
          strokeWidth="2"
        />
      </svg>
      <div className="defi-range-labels">
        <span>
          {t("defi.min")} {low}
        </span>
        <span>
          {t("defi.max")} {high}
        </span>
      </div>
    </div>
  );
}
