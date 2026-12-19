import type { ComponentProps } from "react";
import { cn } from "@/lib/utils";
export function Input({ className, ...props }: ComponentProps<"input">) {
  return (
    <input
      data-slot="input"
      className={cn(
        "w-full min-w-0 rounded-lg border bg-card h-10 px-3 text-sm outline-none transition-shadow focus:border-primary focus:ring-3 focus:ring-primary/10 placeholder:text-muted-foreground/70",
        className,
      )}
      {...props}
    />
  );
}
