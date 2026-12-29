import type { ComponentProps, ReactNode } from "react";
import { cn } from "cn";
import type { FindingStatus, Severity } from "./api.ts";
import { Badge, type BadgeVariant } from "./components/ui/badge.tsx";
import { Button } from "./components/ui/button.tsx";
import { Icon } from "./icons.tsx";
import { Link } from "./router.tsx";

/** The title of a page, with the part that matters below it. */
export function Heading({ title, children }: { title: string; children?: ReactNode }) {
  return (
    <div className="grid max-w-[80ch] gap-1">
      <h1 className="text-lg font-bold">{title}</h1>
      <div className="text-pretty text-muted-foreground">{children}</div>
    </div>
  );
}

/** Secondary text. */
export function Sub({ className, ...props }: ComponentProps<"span">) {
  return <span className={cn("block text-xs font-medium wrap-anywhere text-muted-foreground", className)} {...props} />;
}

export function Card({ className, ...props }: ComponentProps<"div">) {
  return <div className={cn("rounded-md bg-background shadow-card", className)} {...props} />;
}

export function Rows({ className, ...props }: ComponentProps<"ul">) {
  return <ul className={cn("divide-y overflow-hidden rounded-md bg-background shadow-card", className)} {...props} />;
}

const severities: Record<string, [string, BadgeVariant]> = { high: ["High", "danger"], medium: ["Medium", "warning"], low: ["Low", "secondary"], auto: ["By saving", "secondary"] };

export function SeverityBadge({ severity, className }: { severity: Severity | string; className?: string }) {
  const [text, variant] = severities[severity] ?? [severity, "secondary"];
  return <Badge variant={variant} className={className}>{text}</Badge>;
}

export const statusNames: Record<FindingStatus, string> = { open: "Open", snoozed: "Snoozed", muted: "Muted", resolved: "Resolved" };

export type Filter = { to: string; text: string; active: boolean; count?: number };

/** One choice out of a few that together make up the page. */
export function Tabs({ label, items, children }: { label: string; items: Filter[]; children?: ReactNode }) {
  return (
    <div className="flex flex-wrap items-end justify-between gap-x-6 gap-y-3 border-b">
      <nav className="-mb-px flex max-w-full gap-6 overflow-x-auto px-0.5 pt-0.5" aria-label={label}>
        {items.map((f) => (
          <Link
            key={f.text}
            to={f.to}
            aria-current={f.active ? "true" : undefined}
            className="flex h-7 shrink-0 items-start gap-2 border-b border-transparent font-medium text-muted-foreground -outline-offset-2 transition-colors hover:text-primary aria-[current]:border-primary aria-[current]:text-primary"
          >
            {f.text}
            {f.count !== undefined && <Badge>{f.count.toLocaleString("en-US")}</Badge>}
          </Link>
        ))}
      </nav>
      {children && <div className="pb-2">{children}</div>}
    </div>
  );
}

/** Filters that can be combined. */
export function Filters({ label, items }: { label: string; items: Filter[] }) {
  return (
    <nav className="flex flex-wrap gap-2" aria-label={label}>
      {items.map((f) => (
        <Button key={f.text} asChild size="sm" variant={f.active ? "default" : "outline"}>
          <Link to={f.to} aria-current={f.active ? "true" : undefined}>
            {f.text}
          </Link>
        </Button>
      ))}
    </nav>
  );
}

export function Stats({ items }: { items: [label: string, value: string][] }) {
  return (
    <dl className="grid gap-2 sm:grid-cols-3 sm:gap-4">
      {items.map(([k, v]) => (
        <Card key={k} className="flex items-baseline justify-between gap-3 px-4 py-3 sm:flex-col sm:gap-1">
          <dt className="text-xs font-medium text-muted-foreground">{k}</dt>
          <dd className="text-lg font-bold tabular-nums sm:text-2xl">{v}</dd>
        </Card>
      ))}
    </dl>
  );
}

/** Shown in place of content that is loading, failed or empty. */
export function Note({ title, children }: { title: string; children?: ReactNode }) {
  return (
    <Card className="grid justify-items-center gap-1 px-6 py-10 text-center text-muted-foreground">
      <h2 className="font-medium text-foreground">{title}</h2>
      {children}
    </Card>
  );
}

/** A link inside a sentence. */
export function TextLink({ className, ...props }: ComponentProps<typeof Link>) {
  return <Link className={cn("font-medium text-primary underline decoration-black/25 underline-offset-3 hover:decoration-current", className)} {...props} />;
}

export function Problem({ text, retry }: { text: string; retry?: () => void }) {
  return (
    <div className="flex flex-wrap items-center gap-3 rounded-md bg-danger/12 px-3 py-2 text-danger-foreground ring-1 ring-danger/30" role="alert">
      <span className="min-w-0 flex-1">{text}</span>
      {retry && <Button size="sm" onClick={retry}>Try again</Button>}
    </div>
  );
}

export function Pager({ offset, size, total, to }: { offset: number; size: number; total: number; to: (offset: number) => string }) {
  if (total <= size && offset === 0) return null;
  const last = Math.min(offset + size, total);
  const step = (text: string, icon: "left" | "right", target: number, possible: boolean) =>
    possible ? (
      <Button asChild size="icon-sm">
        <Link to={to(target)} aria-label={text} title={text}>
          <Icon name={icon} />
        </Link>
      </Button>
    ) : (
      <Button size="icon-sm" disabled aria-label={text}>
        <Icon name={icon} />
      </Button>
    );
  return (
    <nav className="flex items-center justify-between gap-2 text-xs font-medium text-muted-foreground" aria-label="Pages">
      <span>
        {Math.min(offset + 1, last)} to {last} of {total.toLocaleString("en-US")}
      </span>
      <span className="flex gap-2">
        {step("Previous page", "left", Math.max(0, offset - size), offset > 0)}
        {step("Next page", "right", offset + size, last < total)}
      </span>
    </nav>
  );
}

export function Terminal({ text }: { text: string }) {
  return (
    <pre className="rounded-md bg-muted px-4 py-3 font-mono text-[12px] leading-5 wrap-anywhere whitespace-pre-wrap shadow-field" tabIndex={0}>
      {text.split("\n").map((line, i) => (
        <code key={i} className={cn("text-[1em]", line.startsWith("#") && "text-[#5e5f6e]")}>
          {line + "\n"}
        </code>
      ))}
    </pre>
  );
}

export async function copyText(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    // The clipboard needs HTTPS or localhost; fall back to a selection.
    const area = document.createElement("textarea");
    area.value = text;
    area.className = "fixed top-0 left-[-9999px]";
    document.body.append(area);
    area.select();
    const ok = document.execCommand("copy");
    area.remove();
    return ok;
  }
}
