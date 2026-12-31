import { cn } from "cn";
import { type ReactNode, useEffect, useState } from "react";
import { changedEvent, type Finding, type FindingDetail, type FindingList, type FindingStatus, request, type SourceList, useApi, useLiveApi } from "../api.ts";
import { areaName } from "../areas.ts";
import { ago, byImportance, count, date, label, measure, short, usd } from "../format.ts";
import { hasLogo, Icon, KindIcon, kindIcon, SourceLogo } from "../icons.tsx";
import { Link, navigate, url, useLocation } from "../router.tsx";
import { sourceName } from "../sources.ts";
import { Button } from "../components/ui/button.tsx";
import { copyText, Note, Pager, Problem, statusNames, Terminal, TextLink } from "../ui.tsx";

const pageSize = 50;
const statuses = ["open", "snoozed", "muted", "resolved"] as const;
const severities = [["", "All"], ["high", "High"], ["medium", "Medium"], ["low", "Low"]] as const;

/** Inside the scrolling panes, which fill the window on wide screens. */
const pane = "min-h-0 xl:overflow-y-auto";

export function Inbox() {
  const { path, query } = useLocation();
  const selected = Number(path.split("/")[2]) || 0;
  const area = query.get("area") ?? "";
  const severity = query.get("severity") ?? "";
  const status = (query.get("status") ?? "open") as FindingStatus;
  const offset = Number(query.get("offset")) || 0;
  const here = (id: number, change: { area?: string; status?: string; severity?: string; offset?: number } = {}) => {
    const q = { area, status, severity, offset, ...change };
    return url(id ? `/inbox/${id}` : "/inbox", { ...q, status: q.status === "open" ? "" : q.status });
  };

  const list = useLiveApi<FindingList>(url("/findings", { status, area, severity, offset, limit: pageSize }));
  const sources = useApi<SourceList>("/sources");
  const byStatus = useCounts(statuses.map((st) => url("/findings", { status: st, area, limit: 1 })));
  const bySeverity = useCounts(severities.map(([sv]) => url("/findings", { status, area, severity: sv, limit: 1 })));

  // Until the first scan is stored there is nothing to show; look again soon.
  const waiting = sources.data?.sources.length === 0;
  const { reload: reloadSources } = sources;
  useEffect(() => {
    if (!waiting) return;
    const t = setInterval(reloadSources, 3000);
    return () => {
      clearInterval(t);
      window.dispatchEvent(new Event(changedEvent));
    };
  }, [waiting, reloadSources]);

  const data = list.data;
  // Wide screens always show a finding next to the list, as a mail client does.
  const firstId = data?.findings[0]?.id;
  useEffect(() => {
    if (!selected && firstId && matchMedia("(min-width: 1280px)").matches) navigate(here(firstId), true);
  });

  return (
    <div className="grid grid-cols-[minmax(0,1fr)] xl:h-[calc(100vh-16px)] xl:grid-cols-[minmax(340px,420px)_minmax(0,1fr)]">
      <section className={cn("flex min-h-0 flex-col xl:border-r", selected && "max-xl:hidden")} aria-label="Findings">
        <div className="grid grid-cols-[minmax(0,1fr)] gap-4 px-4 pt-5 md:px-6 md:pt-6">
          <div className="flex items-start justify-between gap-3">
            <div className="min-w-0">
              <h1 className="text-2xl font-bold tracking-[-0.02em]">Inbox</h1>
              <p className="text-muted-foreground">
                {data ? (
                  status === "open" && data.total_saving_month > 0 ? (
                    <>
                      Save up to <strong className="font-semibold text-success-foreground">{usd(data.total_saving_month)}</strong> a month
                    </>
                  ) : (
                    count(data.total, statusNames[status].toLowerCase() + " finding")
                  )
                ) : (
                  "\u00a0"
                )}
              </p>
            </div>
            {area && (
              <Link to={here(0, { area: "", offset: 0 })} className="mt-1.5 flex shrink-0 items-center gap-1 rounded-full bg-muted py-0.5 pr-1.5 pl-2.5 text-xs font-medium shadow-field hover:bg-black/5" title="Show every area">
                {areaName(area)}
                <Icon name="close" className="size-3" />
                <span className="sr-only">: show every area</span>
              </Link>
            )}
          </div>
          <nav className="-mb-px flex gap-5 border-b" aria-label="Status">
            {statuses.map((st, i) => (
              <Link
                key={st}
                to={here(0, { status: st, offset: 0 })}
                aria-current={st === status ? "true" : undefined}
                className="flex h-8 items-start gap-1.5 border-b-2 border-transparent font-medium text-muted-foreground -outline-offset-2 transition-colors hover:text-foreground aria-[current]:border-accent aria-[current]:text-foreground"
              >
                {statusNames[st]}
                {byStatus[i] !== undefined && <span className="rounded-md bg-muted px-1.5 text-xs leading-5 tabular-nums ring-1 ring-black/5">{byStatus[i].toLocaleString("en-US")}</span>}
              </Link>
            ))}
          </nav>
          <nav className="grid grid-cols-4 gap-0.5 rounded-lg bg-muted p-0.5 ring-1 ring-black/5" aria-label="Severity">
            {severities.map(([sv, text], i) => (
              <Link
                key={sv}
                to={here(0, { severity: sv, offset: 0 })}
                aria-current={sv === severity ? "true" : undefined}
                className="flex h-7 items-center justify-center gap-1.5 rounded-md text-[13px] font-medium text-muted-foreground transition-colors hover:text-foreground aria-[current]:bg-background aria-[current]:text-foreground aria-[current]:shadow-raised"
              >
                {sv && <span className={cn("size-1.5 rounded-full", dot[sv])} aria-hidden="true" />}
                {text}
                {bySeverity[i] !== undefined && <span className="text-xs text-muted-foreground tabular-nums">{bySeverity[i]}</span>}
              </Link>
            ))}
          </nav>
        </div>
        <div className={cn("mt-3 flex-1 border-t", pane)}>
          {list.error && <div className="p-4"><Problem text={list.error} retry={list.reload} /></div>}
          {data && data.findings.length > 0 && (
            <ul className="divide-y">
              {data.findings.map((f) => (
                <li key={f.id}>
                  <Row finding={f} to={here(f.id)} current={f.id === selected} />
                </li>
              ))}
            </ul>
          )}
          {data?.total === 0 && (
            <div className="p-4">
              <Empty waiting={waiting} status={status} area={area} ai={sources.data?.sources.some((s) => (s.id === "litellm" || s.id === "vllm") && s.status !== "skipped")} />
            </div>
          )}
          {data && data.total > pageSize && (
            <div className="border-t px-4 py-3">
              <Pager offset={offset} size={pageSize} total={data.total} to={(o) => here(0, { offset: o })} />
            </div>
          )}
        </div>
      </section>
      {selected > 0 ? (
        <Detail key={selected} id={selected} back={here(0)} />
      ) : (
        <div className="hidden place-items-center bg-muted/40 p-8 text-center text-muted-foreground xl:grid">
          <div className="grid justify-items-center gap-2">
            <Icon name="inbox" className="size-8 text-off" />
            <p>{data?.total === 0 ? "Nothing to look at here." : "Choose a finding to see why it matters and how to fix it."}</p>
          </div>
        </div>
      )}
    </div>
  );
}

/** The totals of several finding lists; undefined until each is known. */
function useCounts(paths: string[]): (number | undefined)[] {
  // The number of lists never changes, so the hooks keep their order.
  return paths.map((p) => useLiveApi<FindingList>(p).data?.total); // eslint-disable-line react-hooks/rules-of-hooks
}

const dot: Record<string, string> = { high: "bg-danger", medium: "bg-warning", low: "bg-off" };
const chipTone: Record<string, string> = {
  high: "bg-danger/8 text-danger-foreground ring-danger/20",
  medium: "bg-warning/8 text-warning-foreground ring-warning/20",
  low: "bg-muted text-muted-foreground ring-black/8",
};

/** A small rounded label with a coloured dot. */
function Chip({ tone, children }: { tone?: string; children: ReactNode }) {
  return (
    <span className={cn("inline-flex h-5 shrink-0 items-center gap-1.5 rounded-full px-2 text-xs font-medium whitespace-nowrap ring-1", tone ?? "bg-muted text-muted-foreground ring-black/8")}>{children}</span>
  );
}

function SeverityChip({ severity }: { severity: string }) {
  return (
    <Chip tone={chipTone[severity]}>
      <span className={cn("size-1.5 rounded-full", dot[severity] ?? "bg-off")} aria-hidden="true" />
      {severity.charAt(0).toUpperCase() + severity.slice(1)}
    </Chip>
  );
}

/** A finding's source, as a badge on its icon. */
const sourceBadge: Record<string, [string, string]> = {
  do: ["D", "bg-[#0069ff]"],
  litellm: ["L", "bg-[#0f766e]"],
  vllm: ["V", "bg-[#7c3aed]"],
};

/** Clouds show their logo, with the kind of resource as a badge; other sources the reverse. */
function ResourceIcon({ finding: f }: { finding: Finding }) {
  const source = f.resource.source;
  if (hasLogo(source)) {
    return (
      <span className="relative shrink-0">
        <span className="grid size-9 place-items-center rounded-md bg-background ring-1 ring-border ring-inset shadow-badge">
          <SourceLogo source={source} className="size-6" />
        </span>
        <span className="absolute -right-1.5 -bottom-1.5 grid size-5 place-items-center rounded-full bg-muted text-muted-foreground ring-2 ring-background" aria-hidden="true">
          <Icon name={kindIcon(f.resource.kind)} className="size-3" />
        </span>
      </span>
    );
  }
  const [letter, color] = sourceBadge[source] ?? [source.slice(0, 1).toUpperCase(), "bg-off"];
  return (
    <span className="relative shrink-0">
      <KindIcon kind={f.resource.kind} />
      <span className={cn("absolute -right-1 -bottom-1 grid h-4 min-w-4 place-items-center rounded-full px-0.5 text-[9px] font-bold text-white ring-2 ring-background", color)} aria-hidden="true">
        {letter}
      </span>
    </span>
  );
}

function place(f: Finding): string {
  const r = f.resource;
  return [sourceName(r.source), r.region].filter(Boolean).join(", ");
}

function Row({ finding: f, to, current }: { finding: Finding; to: string; current: boolean }) {
  return (
    <Link
      to={to}
      aria-current={current ? "true" : undefined}
      className="relative flex gap-3 px-4 py-3.5 -outline-offset-2 transition-colors hover:bg-muted/70 aria-[current]:bg-accent-soft/70 md:px-6 aria-[current]:before:absolute aria-[current]:before:inset-y-0 aria-[current]:before:left-0 aria-[current]:before:w-0.5 aria-[current]:before:bg-accent"
    >
      <ResourceIcon finding={f} />
      <span className="grid min-w-0 flex-1 grid-cols-[minmax(0,1fr)] gap-0.5">
        <span className="flex items-baseline gap-2">
          <strong className="min-w-0 truncate font-semibold" title={f.resource.name}>{f.resource.name}</strong>
          <span className="shrink-0 text-xs text-muted-foreground">{sourceName(f.resource.source)}</span>
          <time className="ml-auto shrink-0 text-xs text-muted-foreground tabular-nums" dateTime={f.first_seen} title={`First seen ${date(f.first_seen)}`}>
            {short(f.first_seen)}
          </time>
        </span>
        <span className="truncate font-medium text-foreground/90">{f.title}</span>
        <span className="truncate text-muted-foreground">
          {f.est_saving_month > 0 ? `Saves ${usd(f.est_saving_month)} a month` : "No direct saving"}
          {f.resource.region && `, ${f.resource.region}`}
        </span>
        <span className="mt-1.5 flex flex-wrap gap-1.5">
          <SeverityChip severity={f.severity} />
          <Chip>{areaName(f.area)}</Chip>
          {f.fix_destructive && <Chip tone="bg-warning/8 text-warning-foreground ring-warning/20">Deletes data</Chip>}
          {f.status !== "open" && <Chip>{statusNames[f.status]}</Chip>}
        </span>
      </span>
    </Link>
  );
}

function Detail({ id, back }: { id: number; back: string }) {
  const { data, error, reload } = useLiveApi<FindingDetail>(`/findings/${id}`);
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
      window.dispatchEvent(new Event(changedEvent));
    } catch (e) {
      setFailed((e as Error).message);
    }
    setBusy(false);
  }

  const f = data?.finding;
  const cost = data?.evidence.find((e) => e.key === "monthly_cost_usd")?.value;
  const evidence = data ? [...data.evidence].filter((e) => e.key !== "monthly_cost_usd").sort(byImportance) : [];
  return (
    <aside className={cn("flex min-w-0 flex-col bg-background", pane)} aria-label="Finding">
      <div className="sticky top-0 z-10 flex flex-wrap items-center gap-x-4 gap-y-3 border-b bg-background/95 px-4 py-4 backdrop-blur md:px-6">
        <Button asChild variant="ghost" size="icon-sm" className="xl:hidden">
          <Link to={back} aria-label="Back to the list" title="Back to the list">
            <Icon name="left" />
          </Link>
        </Button>
        {f && (
          <>
            <ResourceIcon finding={f} />
            <div className="min-w-0 flex-1">
              <h2 className="truncate text-lg font-bold" title={f.resource.name}>{f.resource.name}</h2>
              <p className="truncate text-xs text-muted-foreground">
                {f.title} · {place(f)}
              </p>
            </div>
            <div className="flex gap-2 max-sm:basis-full">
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
          </>
        )}
      </div>
      {error && <div className="p-6"><Problem text={error} retry={reload} /></div>}
      {f && data && (
        <>
          <p className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b bg-accent-soft/60 px-4 py-2 text-[13px] md:px-6" aria-live="polite">
            <span className="flex items-center gap-1.5 font-medium text-accent-foreground">
              <Icon name="rules" className="size-3.5" />
              Rule {f.rule_id}
            </span>
            <span className="text-muted-foreground">{f.status === "snoozed" && f.snoozed_until ? `Snoozed until ${date(f.snoozed_until)}` : f.status === "open" ? `Found ${ago(f.first_seen)}` : statusNames[f.status]}</span>
            <span className="ml-auto text-xs text-muted-foreground">Checked {ago(f.last_seen)}</span>
          </p>
          <div className="mx-auto grid w-full max-w-[860px] gap-4 p-4 md:p-6">
            {failed && <Problem text={failed} />}
            <dl className="grid grid-cols-2 gap-3 lg:grid-cols-4">
              <Tile name="Saving">
                <span className={f.est_saving_month > 0 ? "text-success-foreground" : undefined}>{f.est_saving_month > 0 ? usd(f.est_saving_month) : "–"}</span>
                <span className="text-xs font-normal text-muted-foreground"> a month</span>
              </Tile>
              <Tile name="Costs now">
                {cost ? measure("monthly_cost_usd", cost) : "–"}
                {cost && <span className="text-xs font-normal text-muted-foreground"> a month</span>}
              </Tile>
              <Tile name="Severity">
                <SeverityChip severity={f.severity} />
              </Tile>
              <Tile name="Area">{areaName(f.area)}</Tile>
            </dl>

            <Panel icon="shield" title="Why it matters">
              <p className="text-pretty text-muted-foreground">{f.why}</p>
            </Panel>

            {f.fix_destructive && (
              <div className="rounded-xl bg-warning/8 px-4 py-3 ring-1 ring-warning/25">
                <p className="font-medium text-warning-foreground">This fix deletes something</p>
                <p className="text-warning-foreground/90">Read the command before you run it. Torqbit never runs it for you.</p>
              </div>
            )}

            <Panel icon="play" title="How to fix it" action={<CopyButton text={f.fix} />}>
              <Terminal text={f.fix} />
            </Panel>

            <Panel icon="rules" title="Evidence">
              <dl className="divide-y">
                {evidence.map((e) => (
                  <Fact key={e.key} name={label(e.key)}>
                    {measure(e.key, e.value)}
                  </Fact>
                ))}
                {f.resource.account && <Fact name="Account">{f.resource.account}</Fact>}
                {(f.resource.team || f.resource.owner) && <Fact name="Owner">{[f.resource.team, f.resource.owner].filter(Boolean).join(", ")}</Fact>}
              </dl>
            </Panel>
            <p className="text-xs text-muted-foreground">
              First seen {date(f.first_seen)}, last checked {ago(f.last_seen)}.
            </p>
          </div>
        </>
      )}
    </aside>
  );
}

function Tile({ name, children }: { name: string; children: ReactNode }) {
  return (
    <div className="grid content-start gap-1.5 rounded-xl bg-background px-3.5 py-3 shadow-raised">
      <dt className="text-xs font-medium text-muted-foreground">{name}</dt>
      <dd className="text-lg leading-6 font-semibold tabular-nums">{children}</dd>
    </div>
  );
}

function Panel({ icon, title, action, children }: { icon: "shield" | "play" | "rules"; title: string; action?: ReactNode; children: ReactNode }) {
  return (
    <section className="grid grid-cols-[minmax(0,1fr)] gap-3 rounded-xl bg-background p-4 shadow-raised">
      <div className="flex items-center gap-2">
        <span className="grid size-6 place-items-center rounded-md bg-muted text-muted-foreground ring-1 ring-black/5">
          <Icon name={icon} className="size-3.5" />
        </span>
        <h3 className="font-semibold">{title}</h3>
        {action && <div className="ml-auto">{action}</div>}
      </div>
      {children}
    </section>
  );
}

function Fact({ name, children }: { name: string; children: ReactNode }) {
  return (
    <div className="grid grid-cols-[minmax(0,2fr)_minmax(0,3fr)] gap-4 py-2 first:pt-0 last:pb-0">
      <dt className="text-muted-foreground">{name}</dt>
      <dd className="text-right font-medium wrap-anywhere tabular-nums">{children}</dd>
    </div>
  );
}

function Empty({ waiting, status, area, ai }: { waiting: boolean; status: FindingStatus; area: string; ai?: boolean }) {
  if (waiting) {
    return (
      <Note title="The first scan is running">
        <p>Findings appear here when it is done. Large accounts can take a few minutes.</p>
      </Note>
    );
  }
  if (area === "ai" && ai === false) {
    return (
      <Note title="No AI deployment is connected">
        <p>
          <TextLink to="/integrations">Connect LiteLLM or vLLM</TextLink> to find savings in model use.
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
