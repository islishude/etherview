import { memo } from "react";
import { Link } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";
import { ArrowRight } from "lucide-react";
import { UIIcon } from "@/components/UIIcon";
import { shorten } from "@/components/format";

// Each 16-bit segment controls one contour. Keep the shape stable for a given hash.
export const BlockFingerprint = memo(function BlockFingerprint({ hash }: { hash: string }) {
  const { t } = useTranslation();
  const layers = Array.from({ length: 16 }, (_, index) => {
    const start = 2 + index * 4;
    return Number.parseInt(hash.slice(start, start + 4), 16) / 0xffff;
  });
  const twist = 14 + Number.parseInt(hash.charAt(2), 16);
  return (
    <Link
      className="block-fingerprint"
      to="/blocks/$blockID"
      params={{ blockID: hash }}
      title={hash}
    >
      <svg viewBox="0 0 320 184" aria-hidden="true" focusable="false">
        <g fill="none" stroke="currentColor" strokeWidth="1.3">
          {layers.map((density, index) => {
            const offset = index / (layers.length - 1) - 0.5;
            return (
              <rect
                key={index}
                x="-60"
                y="-60"
                width="120"
                height="120"
                rx="12"
                strokeOpacity={0.54 + offset * 0.4 + density * 0.25}
                transform={`translate(160 ${92 + offset * 60}) scale(1.44 0.73) rotate(${45 + offset * twist})`}
              />
            );
          })}
        </g>
      </svg>
      <span>
        {t("home.latestHash")} <code>{shorten(hash)}</code>
        <UIIcon icon={ArrowRight} size={14} />
      </span>
    </Link>
  );
});
