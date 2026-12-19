import { Button } from "@/components/ui/button";
import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { DropdownChevron } from "./DropdownChevron";

/** Both the mobile menu and its nested link groups dismiss on outside interaction. */
export function useNavigationDisclosure() {
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    if (!open) return;
    const dismiss = (event: Event) => {
      if (event.target instanceof Node && !root.current?.contains(event.target)) setOpen(false);
    };
    document.addEventListener("pointerdown", dismiss);
    document.addEventListener("focusin", dismiss);
    return () => {
      document.removeEventListener("pointerdown", dismiss);
      document.removeEventListener("focusin", dismiss);
    };
  }, [open]);

  function close() {
    setOpen(false);
    trigger.current?.focus();
  }

  return {
    open,
    container: {
      ref: root,
      onKeyDown(event: React.KeyboardEvent) {
        if (event.key === "Escape" && open) {
          event.preventDefault();
          event.stopPropagation();
          close();
        }
      },
      onClick(event: React.MouseEvent) {
        if (open && event.target instanceof Element && event.target.closest("a")) close();
      },
    },
    trigger: {
      ref: trigger,
      "aria-expanded": open,
      onClick: () => setOpen(!open),
    },
  };
}

export function NavigationDisclosure({ label, children }: { label: string; children: ReactNode }) {
  const disclosure = useNavigationDisclosure();
  const id = useId();
  return (
    <div className="navigation-disclosure group/navigation" {...disclosure.container}>
      <Button
        variant="ghost"
        className="navigation-trigger aria-expanded:text-ui-brand group-has-[a.active]/navigation:bg-ui-brand-soft group-has-[a.active]/navigation:text-ui-brand"
        type="button"
        aria-controls={id}
        {...disclosure.trigger}
      >
        {label}
        <DropdownChevron />
      </Button>
      <div className="navigation-popover" id={id} hidden={!disclosure.open}>
        {children}
      </div>
    </div>
  );
}
