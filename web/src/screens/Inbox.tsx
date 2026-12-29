import { cn } from "cn";
import { type ReactNode, useEffect, useState } from "react";
import { changedEvent, type Finding, type FindingDetail, type FindingList, type FindingStatus, request, type RuleList, type SourceList, useApi } from "../api.ts";
import { ago, byImportance, count, date, label, measure, saving, usd } from "../format.ts";
import { Icon, KindIcon } from "../icons.tsx";
import { Link, navigate, url, useLocation } from "../router.tsx";
import { sourceName } from "../sources.ts";
import { Badge } from "../components/ui/badge.tsx";
import { Button } from "../components/ui/button.tsx";
import { NativeSelect } from "../components/ui/native-select.tsx";
import { copyText, Heading, Note, Pager, Problem, Rows, SeverityBadge, statusNames, Sub, Tabs, Terminal, TextLink } from "../ui.tsx";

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
    <div className={cn("grid grid-cols-[minmax(0,1fr)] items-start gap-6", selected && "xl:grid-cols-[minmax(0,1fr)_minmax(0,500px)]")}>
      <section className={cn("grid grid-cols-[minmax(0,1fr)] gap-5", selected && "max-xl:hidden")} aria-label="Findings">
        <Heading title="Inbox">
          {data ? count(data.total, statusNames[status].toLowerCase() + " finding") + "." : "\u00a0"}
          {data && status === "open" && data.total_saving_month > 0 && (
            <>
              {" "}
              <strong className="font-medium text-foreground">Save up to {usd(data.total_saving_month)} a month.</strong>
            </>
          )}
        </Heading>
        <Tabs label="Area" items={areas.map(([a, text]) => ({ to: here(0, { area: a, offset: 0 }), text, active: a === area, count: status === "open" ? open(a) : undefined }))}>
          <label className="flex items-center gap-2 text-xs font-medium text-muted-foreground">
            Show
            <NativeSelect value={status} onChange={(e) => navigate(here(0, { status: e.target.value, offset: 0 }))}>
              {Object.entries(statusNames).map(([k, v]) => (
                <option key={k} value={k}>
                  {v}
                </option>
              ))}
            </NativeSelect>
          </label>
        </Tabs>
        {list.error && <Problem text={list.error} retry={list.reload} />}
        {data && data.findings.length > 0 && (
          <Rows>
            {data.findings.map((f) => (
              <li key={f.id}>
                <Row finding={f} to={here(f.id)} current={f.id === selected} />
              </li>
            ))}
          </Rows>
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
          <TextLink to="/integrations">See what Torqbit needs to read CI jobs</TextLink>
        </p>
      </Note>
    );
  }
  if (status !== "open") return <Note title={`Nothing is ${statusNames[status].toLowerCase()}`} />;
  return (
    <Note title="Nothing to fix here">
      <p>
        The latest scan found no waste. If you expected some, <TextLink to="/integrations">check that every source is connected</TextLink>.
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
    <Link
      to={to}
      aria-current={current ? "true" : undefined}
      className="grid min-h-13 grid-cols-[auto_minmax(0,1fr)_auto] items-center gap-x-4 gap-y-1 px-4 py-2 -outline-offset-2 transition-colors hover:bg-muted aria-[current]:bg-muted sm:grid-cols-[auto_minmax(0,1fr)_72px_80px]"
    >
      <KindIcon kind={f.resource.kind} />
      <span className="min-w-0">
        <strong className="block font-medium wrap-anywhere">{f.resource.name}</strong>
        <Sub>
          {f.title}, {place(f)}
        </Sub>
      </span>
      <SeverityBadge severity={f.severity} className="max-sm:col-start-2 max-sm:row-start-2" />
      <span className="text-right font-medium tabular-nums max-sm:col-start-3 max-sm:row-start-1">
        {f.est_saving_month > 0 ? usd(f.est_saving_month) : "–"}
        <Sub>{f.est_saving_month > 0 ? "a month" : "no saving"}</Sub>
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
    if (loaded && matchMedia("(max-width: 1279px)").matches) window.scrollTo(0, 0);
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
    <aside className="relative grid grid-cols-[minmax(0,1fr)] gap-5 rounded-md bg-background p-5 shadow-card xl:sticky xl:top-7 xl:max-h-[calc(100vh-56px)] xl:overflow-y-auto" aria-label="Finding">
      <Button asChild variant="ghost" size="icon-sm" className="absolute top-4 right-4">
        <Link to={back} aria-label="Close" title="Close">
          <Icon name="close" />
        </Link>
      </Button>
      {error && <div className="pr-10"><Problem text={error} retry={reload} /></div>}
      {f && (
        <>
          <div className="grid gap-3">
            <div className="flex gap-4 pr-10">
              <KindIcon kind={f.resource.kind} />
              <div className="min-w-0">
                <h2 className="text-lg font-bold wrap-anywhere">{f.resource.name}</h2>
                <Sub>
                  {f.title}, {place(f)}
                </Sub>
              </div>
            </div>
            <p className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <SeverityBadge severity={f.severity} />
              <span className="font-medium">{saving(f.est_saving_month)}</span>
              <span aria-live="polite">{f.status !== "open" && <Badge>{f.status === "snoozed" && f.snoozed_until ? `Snoozed until ${date(f.snoozed_until)}` : statusNames[f.status]}</Badge>}</span>
            </p>
          </div>

          <Part title="Why it matters">
            <p className="text-muted-foreground">{f.why}</p>
          </Part>

          <Part title="How to fix it">
            {f.fix_destructive && <p className="rounded-md bg-danger/12 px-3 py-2 text-danger-foreground ring-1 ring-danger/30">This fix deletes something. Read it before you run it.</p>}
            <Terminal text={f.fix} />
            <div className="flex flex-wrap gap-2">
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
          </Part>

          <Part title="Evidence">
            <table className="w-full">
              <tbody className="divide-y">
                {[...data.evidence].sort(byImportance).map((e) => (
                  <Fact key={e.key} name={label(e.key)}>
                    {measure(e.key, e.value)}
                  </Fact>
                ))}
                {f.resource.account && <Fact name="Account">{f.resource.account}</Fact>}
                {(f.resource.team || f.resource.owner) && <Fact name="Owner">{[f.resource.team, f.resource.owner].filter(Boolean).join(", ")}</Fact>}
              </tbody>
            </table>
          </Part>
          <Sub>
            Rule {f.rule_id}. First seen {date(f.first_seen)}, last checked {ago(f.last_seen)}.
          </Sub>
        </>
      )}
    </aside>
  );
}

function Part({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="grid gap-2 border-t pt-4">
      <h3 className="font-medium">{title}</h3>
      {children}
    </section>
  );
}

function Fact({ name, children }: { name: string; children: ReactNode }) {
  return (
    <tr>
      <th scope="row" className="w-[45%] py-2 pr-4 text-left align-top font-normal text-muted-foreground">
        {name}
      </th>
      <td className="py-2 align-top wrap-anywhere tabular-nums">{children}</td>
    </tr>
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
    <Button variant="default" onClick={async () => setState((await copyText(text)) ? "Copied" : "Select the text to copy it")}>
      <span aria-live="polite">{state}</span>
    </Button>
  );
}
