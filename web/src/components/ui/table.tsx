import type { ComponentProps } from "react";
import { cn } from "cn";

export function Table({ className, ...props }: ComponentProps<"table">) {
  return <table data-slot="table" className={cn("w-full text-sm", className)} {...props} />;
}

export function TableHeader(props: ComponentProps<"thead">) {
  return <thead data-slot="table-header" {...props} />;
}

export function TableBody(props: ComponentProps<"tbody">) {
  return <tbody data-slot="table-body" {...props} />;
}

export function TableRow({ className, ...props }: ComponentProps<"tr">) {
  return <tr data-slot="table-row" className={cn("transition-colors not-last:border-b in-[tbody]:hover:bg-muted", className)} {...props} />;
}

/** A column heading. */
export function TableHead({ className, ...props }: ComponentProps<"th">) {
  return <th scope="col" data-slot="table-head" className={cn("h-8.5 border-b px-4 text-left text-xs font-medium whitespace-nowrap text-muted-foreground", className)} {...props} />;
}

export function TableCell({ className, ...props }: ComponentProps<"td">) {
  return <td data-slot="table-cell" className={cn("h-13 px-4 py-2", className)} {...props} />;
}
