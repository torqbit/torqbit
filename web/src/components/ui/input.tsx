import type { ComponentProps } from "react";
import { cn } from "cn";

export function Input({ className, ...props }: ComponentProps<"input">) {
  return (
    <input
      data-slot="input"
      className={cn("h-8 w-full min-w-0 rounded-md bg-background px-3 text-sm shadow-field outline-offset-0 transition-shadow placeholder:text-muted-foreground focus-visible:outline-1 focus-visible:ring-3 focus-visible:ring-black/10 disabled:opacity-50 max-md:text-[16px]", className)}
      {...props}
    />
  );
}
