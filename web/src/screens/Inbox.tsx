import { useEffect, useState } from "react";
import { changedEvent, type Finding, type FindingDetail, type FindingList, type FindingStatus, request, type RuleList, type SourceList, useApi } from "../api.ts";
import { ago, byImportance, count, date, label, measure, saving, usd } from "../format.ts";
import { Icon, KindIcon } from "../icons.tsx";
import { Link, navigate, url, useLocation } from "../router.tsx";
import { sourceName } from "../sources.ts";
import { Button, copyText, Filters, Heading, Note, Pager, Problem, SeverityChip, statusNames } from "../ui.tsx";

const pageSize = 50;
const areas = [["", "All"], ["ai", "AI"], ["cloud", "Cloud"], ["k8s", "Kubernetes"], ["ci", "CI"]] as const;

export function Inbox() {
  const { path, query } = useLocation();
  const selected = Number(path.split("/")[2]) || 0;
  const area = query.get("area") ?? "";
  const status = (query.get("status") ?? "open") as FindingStatus;
  const offset = Number(query.get("offset")) || 0;
  const here = (id: number, change: { area?: string; status?: string; offset?: number } = {}) => {
    const q = { area, status, offset, ...change };
    return url(id ? `/inbox/${id}` : "/inbox", { ...q, status: q.status === "open" ? "" : q.status });
  };

  const list = useApi<FindingList>(url("/findings", { status, area, offset, limit: pageSize }));
  const rules = useApi<RuleList>("/rules");
  const sources = useApi<SourceList>("/sources");

  // Until the first scan is stored there is nothing to show; look again soon.
  const waiting = sources.data?.sources.length === 0;
  const { reload: reloadList } = list;
  const { reload: reloadRules } = rules;
  const { reload: reloadSources } = sources;
  useEffect(() => {
    if (!waiting) return;
    const t = setInterval(reloadSources, 3000);
    return () => {
      clearInterval(t);
      reloadList();
      reloadRules();
      window.dispatchEvent(new Event(changedEvent));
    };
  }, [waiting, reloadList, reloadRules, reloadSources]);

  const open = (a: string) => rules.data?.rules.reduce((n, r) => n + (a === "" || r.area === a ? r.open_findings : 0), 0);
  const data = list.data;

  return (
    <div className={selected ? "inbox has-detail" : "inbox"}>
      <section className="list" aria-label="Findings">
        {data && status === "open" && data.total > 0 && <Heading soft={count(data.total, "open finding") + "."}>{data.total_saving_month > 0 ? `Save up to ${usd(data.total_saving_month)} a month` : "Worth a look"}</Heading>}
        {data && !(status === "open" && data.total > 0) && <Heading soft="Inbox.">{count(data.total, statusNames[status].toLowerCase() + " finding")}</Heading>}
        <div className="toolbar">
          <Filters label="Area" items={areas.map(([a, text]) => ({ to: here(0, { area: a, offset: 0 }), text, active: a === area, count: status === "open" ? open(a) : undefined }))} />
          <label className="select">
            Show{" "}
            <select value={status} onChange={(e) => navigate(here(0, { status: e.target.value, offset: 0 }))}>
              {Object.entries(statusNames).map(([k, v]) => (
                <option key={k} value={k}>
                  {v.toLowerCase()}
                </option>
              ))}
            </select>
          </label>
        </div>
        {list.error && <Problem text={list.error} retry={list.reload} />}
        {data && data.findings.length > 0 && (
          <ul className="card rows">
            {data.findings.map((f) => (
              <li key={f.id}>
                <Row finding={f} to={here(f.id)} current={f.id === selected} />
              </li>
            ))}
          </ul>
        )}
        {data?.total === 0 && <Empty waiting={waiting} status={status} area={area} ci={sources.data?.sources.some((s) => s.id === "github" && s.status !== "skipped")} />}
        {data && <Pager offset={offset} size={pageSize} total={data.total} to={(o) => here(0, { offset: o })} />}
      </section>
      {selected > 0 && (
        <Detail
          key={selected}
          id={selected}
          back={here(0)}
          onChange={() => {
            list.reload();
            rules.reload();
          }}
        />
      )}
    </div>
  );
}

function Empty({ waiting, status, area, ci }: { waiting: boolean; status: FindingStatus; area: string; ci?: boolean }) {
  if (waiting) {
    return (
      <Note title="The first scan is running">
        <p>Findings appear here when it is done. Large accounts can take a few minutes.</p>
      </Note>
    );
  }
  if (area === "ci" && ci === false) {
    return (
      <Note title="GitHub Actions is not connected">
        <p>
          <Link to="/integrations">See what Torqbit needs to read CI jobs</Link>
        </p>
      </Note>
    );
  }
  if (status !== "open") return <Note title={`Nothing is ${statusNames[status].toLowerCase()}`} />;
  return (
    <Note title="Nothing to fix here">
      <p>
        The latest scan found no waste. If you expected some, <Link to="/integrations">check that every source is connected</Link>.
      </p>
    </Note>
  );
}

function place(f: Finding): string {
  const r = f.resource;
  return [sourceName(r.source), r.namespace || r.region].filter(Boolean).join(", ");
}

function Row({ finding: f, to, current }: { finding: Finding; to: string; current: boolean }) {
  return (
    <Link to={to} className="row" aria-current={current ? "true" : undefined}>
      <KindIcon kind={f.resource.kind} />
      <span className="what">
        <strong>{f.resource.name}</strong>
        <span className="sub">
          {f.title}, {place(f)}
        </span>
      </span>
      <SeverityChip severity={f.severity} />
      <span className="saving">
        {f.est_saving_month > 0 ? usd(f.est_saving_month) : "–"}
        <span className="sub">{f.est_saving_month > 0 ? "a month" : "no saving"}</span>
      </span>
    </Link>
  );
}

function Detail({ id, back, onChange }: { id: number; back: string; onChange: () => void }) {
  const { data, error, reload } = useApi<FindingDetail>(`/findings/${id}`);
  const [failed, setFailed] = useState("");
  const [busy, setBusy] = useState(false);
  const loaded = data !== undefined;
  useEffect(() => {
    // On narrow screens the panel replaces the list.
    if (loaded && matchMedia("(max-width: 1100px)").matches) window.scrollTo(0, 0);
  }, [loaded]);

  async function act(action: "snooze" | "mute" | "reopen") {
    setBusy(true);
    setFailed("");
    try {
      await request("POST", `/findings/${id}/${action}`, action === "snooze" ? { days: 7 } : undefined);
      reload();
      onChange();
    } catch (e) {
      setFailed((e as Error).message);
    }
    setBusy(false);
  }

  const f = data?.finding;
  return (
    <aside className="card detail" aria-label="Finding">
      <Link to={back} className="close" aria-label="Close" title="Close">
        <Icon name="close" />
      </Link>
      {error && <Problem text={error} retry={reload} />}
      {f && (
        <>
          <div className="title">
            <KindIcon kind={f.resource.kind} />
            <div>
              <h2>{f.resource.name}</h2>
              <p className="sub">
                {f.title}, {place(f)}
              </p>
            </div>
          </div>
          <p className="facts">
            <SeverityChip severity={f.severity} />
            <span>{saving(f.est_saving_month)}</span>
            <span aria-live="polite">{f.status === "snoozed" && f.snoozed_until ? `Snoozed until ${date(f.snoozed_until)}` : f.status !== "open" && statusNames[f.status]}</span>
          </p>

          <h3>Why it matters</h3>
          <p>{f.why}</p>

          <h3>How to fix it</h3>
          {f.fix_destructive && <p className="warning">This fix deletes something. Read it before you run it.</p>}
          <Terminal text={f.fix} />
          <div className="actions">
            <CopyButton text={f.fix} />
            {f.status === "open" && (
              <>
                <Button disabled={busy} onClick={() => act("snooze")}>
                  Snooze 7 days
                </Button>
                <Button disabled={busy} onClick={() => act("mute")}>
                  Mute
                </Button>
              </>
            )}
            {(f.status === "snoozed" || f.status === "muted") && (
              <Button disabled={busy} onClick={() => act("reopen")}>
                Reopen
              </Button>
            )}
          </div>
          {failed && <Problem text={failed} />}

          <h3>Evidence</h3>
          <table className="evidence">
            <tbody>
              {[...data.evidence].sort(byImportance).map((e) => (
                <tr key={e.key}>
                  <th scope="row">{label(e.key)}</th>
                  <td>{measure(e.key, e.value)}</td>
                </tr>
              ))}
              {f.resource.account && (
                <tr>
                  <th scope="row">Account</th>
                  <td>{f.resource.account}</td>
                </tr>
              )}
              {(f.resource.team || f.resource.owner) && (
                <tr>
                  <th scope="row">Owner</th>
                  <td>{[f.resource.team, f.resource.owner].filter(Boolean).join(", ")}</td>
                </tr>
              )}
            </tbody>
          </table>
          <p className="sub">
            Rule {f.rule_id}. First seen {date(f.first_seen)}, last checked {ago(f.last_seen)}.
          </p>
        </>
      )}
    </aside>
  );
}

function Terminal({ text }: { text: string }) {
  return (
    <pre className="terminal" tabIndex={0}>
      {text.split("\n").map((line, i) => (
        <code key={i} className={line.startsWith("#") ? "comment" : undefined}>
          {line + "\n"}
        </code>
      ))}
    </pre>
  );
}

function CopyButton({ text }: { text: string }) {
  const [state, setState] = useState("Copy fix");
  useEffect(() => {
    if (state === "Copy fix") return;
    const t = setTimeout(() => setState("Copy fix"), 2000);
    return () => clearTimeout(t);
  }, [state]);
  return (
    <Button kind="primary" onClick={async () => setState((await copyText(text)) ? "Copied" : "Select the text to copy it")}>
      <span aria-live="polite">{state}</span>
    </Button>
  );
}
