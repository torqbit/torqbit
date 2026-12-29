import { cn } from "cn";
import { useState } from "react";
import { request, type Rule, type RuleList, useApi } from "../api.ts";
import { count } from "../format.ts";
import { Switch } from "../components/ui/switch.tsx";
import { Heading, Problem, Rows, SeverityBadge, Sub } from "../ui.tsx";

export function Rules() {
  const { data, error, reload } = useApi<RuleList>("/rules");
  if (!data) return error ? <Problem text={error} retry={reload} /> : null;
  const on = data.rules.filter((r) => r.enabled).length;
  return (
    <>
      <Heading title="Rules">
        {on} of {data.rules.length} are on. Turning a rule off resolves its findings. After you turn it on again, they come back with the next scan.
      </Heading>
      {error && <Problem text={error} retry={reload} />}
      <Rows>
        {data.rules.map((r) => (
          <Item key={r.id} rule={r} onChange={reload} />
        ))}
      </Rows>
    </>
  );
}

function Item({ rule: r, onChange }: { rule: Rule; onChange: () => void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function toggle() {
    setBusy(true);
    setError("");
    try {
      await request("PATCH", `/rules/${encodeURIComponent(r.id)}`, { enabled: !r.enabled });
      onChange();
    } catch (e) {
      setError((e as Error).message);
    }
    setBusy(false);
  }

  return (
    <li className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-5 gap-y-2 px-4 py-3 md:grid-cols-[minmax(0,1fr)_72px_80px_auto]">
      <div className="grid max-w-[90ch] gap-0.5">
        <strong id={r.id} className={cn("font-medium", !r.enabled && "text-muted-foreground")}>{r.title}</strong>
        <p className="text-muted-foreground">{r.trigger}</p>
        <Sub>
          {r.id}. {r.savings}
        </Sub>
        {error && <Problem text={error} />}
      </div>
      <SeverityBadge severity={r.severity} className="row-start-2 md:row-start-auto" />
      <span className="row-start-2 text-right text-xs font-medium text-muted-foreground tabular-nums md:row-start-auto">{count(r.open_findings, "finding")}</span>
      <Switch className="col-start-2 row-start-1 self-start justify-self-end md:self-center md:col-start-auto md:row-start-auto" checked={r.enabled} aria-labelledby={r.id} disabled={busy} onCheckedChange={toggle} />
    </li>
  );
}
