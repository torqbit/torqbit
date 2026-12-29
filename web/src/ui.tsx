import type { ButtonHTMLAttributes, ReactNode } from "react";
import type { FindingStatus, Severity } from "./api.ts";
import { Link } from "./router.tsx";

/** A page heading: context in grey, then the part that matters. */
export function Heading({ soft, children }: { soft: ReactNode; children: ReactNode }) {
  return (
    <h1>
      <span className="soft">{soft}</span> {children}
    </h1>
  );
}

export function Button({ kind = "secondary", ...rest }: { kind?: "primary" | "secondary" } & ButtonHTMLAttributes<HTMLButtonElement>) {
  return <button type="button" {...rest} className={`button ${kind} ${rest.className ?? ""}`} />;
}

export function SeverityChip({ severity }: { severity: Severity | string }) {
  const text = { high: "High", medium: "Medium", low: "Low", auto: "By saving" }[severity] ?? severity;
  return <span className={`chip ${severity}`}>{text}</span>;
}

export const statusNames: Record<FindingStatus, string> = { open: "Open", snoozed: "Snoozed", muted: "Muted", resolved: "Resolved" };

export type Filter = { to: string; text: string; active: boolean; count?: number };

export function Filters({ label, items }: { label: string; items: Filter[] }) {
  return (
    <nav className="filters" aria-label={label}>
      {items.map((f) => (
        <Link key={f.text} to={f.to} className="filter" aria-current={f.active ? "true" : undefined}>
          {f.text}
          {f.count !== undefined && <span className="n">{f.count.toLocaleString("en-US")}</span>}
        </Link>
      ))}
    </nav>
  );
}

export function Stats({ items }: { items: [label: string, value: string][] }) {
  return (
    <dl className="stats">
      {items.map(([k, v]) => (
        <div key={k} className="card stat">
          <dt>{k}</dt>
          <dd>{v}</dd>
        </div>
      ))}
    </dl>
  );
}

/** Shown in place of content that is loading, failed or empty. */
export function Note({ title, children }: { title: string; children?: ReactNode }) {
  return (
    <div className="card note">
      <h2>{title}</h2>
      {children}
    </div>
  );
}

export function Problem({ text, retry }: { text: string; retry?: () => void }) {
  return (
    <div className="problem" role="alert">
      <span>{text}</span>
      {retry && <Button onClick={retry}>Try again</Button>}
    </div>
  );
}

export function Pager({ offset, size, total, to }: { offset: number; size: number; total: number; to: (offset: number) => string }) {
  if (total <= size && offset === 0) return null;
  const last = Math.min(offset + size, total);
  return (
    <nav className="pager" aria-label="Pages">
      <span>
        {Math.min(offset + 1, last)} to {last} of {total.toLocaleString("en-US")}
      </span>
      {offset > 0 && (
        <Link className="button secondary" to={to(Math.max(0, offset - size))}>
          Previous
        </Link>
      )}
      {last < total && (
        <Link className="button secondary" to={to(offset + size)}>
          Next
        </Link>
      )}
    </nav>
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
    area.className = "offscreen";
    document.body.append(area);
    area.select();
    const ok = document.execCommand("copy");
    area.remove();
    return ok;
  }
}
