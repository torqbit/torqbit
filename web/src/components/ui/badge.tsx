import type { ComponentProps } from "react";
import { cva, type VariantProps } from "class-variance-authority";
import { cn } from "cn";

const badgeVariants = cva("inline-flex h-4.5 w-fit shrink-0 items-center justify-center rounded-md px-1.5 text-xs font-medium whitespace-nowrap tabular-nums shadow-badge ring-1 ring-black/8", {
  variants: {
    variant: {
      default: "bg-primary text-primary-foreground",
      secondary: "bg-muted bg-linear-to-b from-background to-transparent text-muted-foreground",
      success: "bg-success/12 text-success-foreground ring-success/77",
      danger: "bg-danger/12 text-danger-foreground ring-danger/77",
      warning: "bg-warning/12 text-warning-foreground ring-warning/77",
    },
  },
  defaultVariants: { variant: "secondary" },
});

export type BadgeVariant = NonNullable<VariantProps<typeof badgeVariants>["variant"]>;

export function Badge({ className, variant, ...props }: ComponentProps<"span"> & { variant?: BadgeVariant }) {
  return <span data-slot="badge" className={cn(badgeVariants({ variant }), className)} {...props} />;
}
