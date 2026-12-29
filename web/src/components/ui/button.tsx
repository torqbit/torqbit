import type { ComponentProps } from "react";
import { Slot } from "@radix-ui/react-slot";
import { cva, type VariantProps } from "class-variance-authority";
import { cn } from "cn";

const buttonVariants = cva(
  "inline-flex shrink-0 items-center justify-center gap-1 rounded-md font-medium whitespace-nowrap transition-colors disabled:pointer-events-none disabled:opacity-50",
  {
    variants: {
      variant: {
        default: "bg-primary bg-linear-to-b from-white/10 to-transparent text-primary-foreground shadow-primary hover:bg-primary-hover",
        outline: "bg-background text-foreground shadow-outline hover:bg-muted",
        ghost: "text-muted-foreground hover:bg-black/4 hover:text-foreground",
      },
      size: {
        default: "h-8 px-2.5 text-sm",
        sm: "h-6 px-2 text-[12px] leading-4",
        icon: "size-8",
        "icon-sm": "size-6",
      },
    },
    defaultVariants: { variant: "outline", size: "default" },
  },
);

type Props = ComponentProps<"button"> & VariantProps<typeof buttonVariants> & { asChild?: boolean };

export function Button({ className, variant, size, asChild = false, ...props }: Props) {
  const classes = cn(buttonVariants({ variant, size }), className);
  if (asChild) return <Slot data-slot="button" className={classes} {...props} />;
  return <button type="button" data-slot="button" className={classes} {...props} />;
}
