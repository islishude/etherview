import { type ComponentProps, useLayoutEffect, useRef } from "react";
import * as TabsPrimitive from "@radix-ui/react-tabs";
import { Slot } from "@radix-ui/react-slot";
import { cn } from "@/lib/utils";

const listStyles = "flex min-w-0 gap-3 overflow-x-auto border-b border-border bg-transparent pt-1";
const triggerStyles =
  "inline-flex shrink-0 items-center justify-center gap-1.5 whitespace-nowrap border-0 border-b-2 border-transparent bg-transparent px-2 py-2.5 text-sm font-medium text-muted-foreground no-underline hover:bg-accent hover:text-primary focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring disabled:cursor-not-allowed disabled:opacity-50 data-[state=active]:border-primary data-[state=active]:text-primary aria-selected:border-primary aria-selected:text-primary aria-[current=page]:border-primary aria-[current=page]:text-primary";

export function Tabs({ className, ...props }: ComponentProps<typeof TabsPrimitive.Root>) {
  return <TabsPrimitive.Root data-slot="tabs" className={cn("min-w-0", className)} {...props} />;
}

export function TabsList({ className, ...props }: ComponentProps<typeof TabsPrimitive.List>) {
  return (
    <TabsPrimitive.List data-slot="tabs-list" className={cn(listStyles, className)} {...props} />
  );
}

export function TabsTrigger({ className, ...props }: ComponentProps<typeof TabsPrimitive.Trigger>) {
  return (
    <TabsPrimitive.Trigger
      data-slot="tabs-trigger"
      className={cn(triggerStyles, className)}
      {...props}
    />
  );
}

// Router links keep real hrefs, modified-click behavior and existing URL/keyboard ownership.
export function NavigationTabs({ className, children, ...props }: ComponentProps<"nav">) {
  const ref = useRef<HTMLElement>(null);
  useLayoutEffect(() => {
    const list = ref.current!;
    const selected =
      list.querySelector('[aria-selected="true"]') ?? list.querySelector('[aria-current="page"]');
    if (!selected) return;
    // Reveal deep links inside the tab strip without moving page scroll or focus.
    const reveal = () => {
      if (list.scrollWidth <= list.clientWidth) return;
      const tab = selected.getBoundingClientRect();
      const bounds = list.getBoundingClientRect();
      if (tab.left < bounds.left) list.scrollLeft += Math.floor(tab.left - bounds.left);
      else if (tab.right > bounds.right) list.scrollLeft += Math.ceil(tab.right - bounds.right);
    };
    reveal();
    window.addEventListener("resize", reveal);
    return () => window.removeEventListener("resize", reveal);
  }, [children]);

  return (
    <nav ref={ref} data-slot="tabs-list" className={cn(listStyles, className)} {...props}>
      {children}
    </nav>
  );
}

export function NavigationTab({ className, ...props }: ComponentProps<typeof Slot>) {
  return <Slot data-slot="tabs-trigger" className={cn(triggerStyles, className)} {...props} />;
}
