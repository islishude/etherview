import type { ReactNode } from "react";
import { Card } from "./ui/card";

export function CapabilityPanel({
  title,
  detail,
  children,
}: {
  title: string;
  detail: string;
  children?: ReactNode;
}) {
  return (
    <Card asChild>
      <section className="grid min-w-0 gap-1 p-5" role="status">
        <h2 className="m-0 text-base font-semibold">{title}</h2>
        <p className="m-0 text-sm text-muted-foreground">{detail}</p>
        {children}
      </section>
    </Card>
  );
}
