import type { ReactNode } from "react";

/** A key cap, hidden where there is no keyboard to press it on. */
export function Kbd({ children }: { children: ReactNode }) {
  return (
    <kbd className="hidden h-5 min-w-5 items-center justify-center rounded-md border bg-muted px-1 font-sans text-xs text-muted-foreground sm:inline-flex">
      {children}
    </kbd>
  );
}
