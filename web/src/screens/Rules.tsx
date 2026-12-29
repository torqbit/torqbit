import { useState } from "react";
import { request, type Rule, type RuleList, useApi } from "../api.ts";
import { count } from "../format.ts";
import { Heading, Problem, SeverityChip } from "../ui.tsx";

export function Rules() {
  const { data, error, reload } = useApi<RuleList>("/rules");
  if (!data) return error ? <Problem text={error} retry={reload} /> : null;
  const on = data.rules.filter((r) => r.enabled).length;
  return (
    <>
      <Heading soft="Rules.">
        {on} of {data.rules.length} are on
      </Heading>
      <p className="lead">Turning a rule off resolves its findings. After you turn it on again, they come back with the next scan.</p>
      {error && <Problem text={error} retry={reload} />}
      <ul className="card rows">
        {data.rules.map((r) => (
          <Item key={r.id} rule={r} onChange={reload} />
        ))}
      </ul>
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
    <li className={r.enabled ? "rule" : "rule off"}>
      <div className="what">
        <strong id={r.id}>{r.title}</strong>
        <p>{r.trigger}</p>
        <p className="sub">
          {r.id}. {r.savings}
        </p>
        {error && <Problem text={error} />}
      </div>
      <SeverityChip severity={r.severity} />
      <span className="n">{count(r.open_findings, "finding")}</span>
      <button type="button" className="switch" role="switch" aria-checked={r.enabled} aria-labelledby={r.id} disabled={busy} onClick={toggle} />
    </li>
  );
}
