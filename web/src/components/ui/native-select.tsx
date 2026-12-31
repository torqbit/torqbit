import type { ComponentProps } from "react";
import { cn } from "cn";
import { Icon } from "@/icons.tsx";

export function NativeSelect({ className, ...props }: ComponentProps<"select">) {
  return (
    <span data-slot="native-select" className="relative inline-flex">
      <select className={cn("h-6 appearance-none rounded-md bg-background pr-6 pl-2 text-[13px] leading-4 font-medium text-foreground shadow-outline hover:bg-muted", className)} {...props} />
      <Icon name="down" className="pointer-events-none absolute top-1 right-1 text-muted-foreground" />
    </span>
  );
}
