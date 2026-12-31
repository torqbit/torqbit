import { useCallback, useEffect, useState } from "react";
import { ApiError, type FindingList, request, type RuleList, type Session, setSession, type SourceList, useApi, useLiveApi, type Version } from "./api.ts";
import { areas } from "./areas.ts";
import { ago, count, usd } from "./format.ts";
import { Icon, type IconName, Logo } from "./icons.tsx";
import { Link, navigate, url, useLocation } from "./router.tsx";
import { Inbox } from "./screens/Inbox.tsx";
import { Integrations } from "./screens/Integrations.tsx";
import { IntegrationSetup } from "./screens/IntegrationSetup.tsx";
import { Login } from "./screens/Login.tsx";
import { Resources, views } from "./screens/Resources.tsx";
import { Rules } from "./screens/Rules.tsx";
import { Tokens } from "./screens/Tokens.tsx";
import { providers } from "./setup.ts";
import { Badge } from "./components/ui/badge.tsx";
import { Button } from "./components/ui/button.tsx";
import { cn } from "cn";
import { Note, Problem, TextLink } from "./ui.tsx";

export function App() {
  // undefined = not known yet, null = signed out
  const [session, setState] = useState<Session | null>();
  const [error, setError] = useState("");

  const load = useCallback(() => {
    setError("");
    request<Session>("GET", "/session").then(setState, (e: unknown) => {
      if (e instanceof ApiError && e.status === 401) setState(null);
      else setError((e as Error).message);
    });
  }, []);
  useEffect(load, [load]);
  setSession(session?.csrf_token ?? "", () => setState(null));

  if (error) return <main className="grid min-h-screen place-items-center p-5"><Problem text={error} retry={load} /></main>;
  if (session === undefined) return null;
  if (session === null) return <Login onLogin={setState} />;
  return <Shell user={session.user} onLogout={() => setState(null)} />;
}

const itemClass =
  "group flex h-8 w-full items-center gap-2.5 rounded-lg px-2.5 font-medium text-muted-foreground transition-colors hover:bg-black/4 hover:text-foreground aria-[current]:bg-background aria-[current]:text-foreground aria-[current]:shadow-raised";
const groupClass = "px-2.5 pb-1.5 text-xs font-medium text-muted-foreground";
const countClass = "ml-auto rounded-full px-1.5 text-xs font-medium tabular-nums text-muted-foreground group-aria-[current]:bg-accent-soft group-aria-[current]:text-accent-foreground group-aria-[current]:ring-1 group-aria-[current]:ring-accent/20";

function Shell({ user, onLogout }: { user: string; onLogout: () => void }) {
  const { path, query } = useLocation();
  const version = useApi<Version>("/version").data;
  const [open, setOpen] = useState(false);
  const [error, setError] = useState("");
  const [, first = "", second = ""] = path.split("/");

  useEffect(() => {
    if (path === "/") navigate("/inbox", true);
    setOpen(false);
  }, [path]);

  async function logout() {
    try {
      await request("DELETE", "/session");
      onLogout();
    } catch (e) {
      setError((e as Error).message);
    }
  }

  const findings = useLiveApi<FindingList>("/findings?limit=1").data;
  const rules = useLiveApi<RuleList>("/rules").data;
  const sources = useLiveApi<SourceList>("/sources").data;
  const byArea = (a: string) => rules?.rules.reduce((n, r) => n + (r.area === a ? r.open_findings : 0), 0) ?? 0;
  const inInbox = first === "inbox";
  const area = inInbox ? (query.get("area") ?? "") : undefined;

  const item = (to: string, text: string, icon: IconName, count?: number) => (
    <li key={to}>
      <Link to={"/" + to} aria-current={first === to && (to !== "inbox" || !area) ? "page" : undefined} className={itemClass}>
        <Icon name={icon} />
        <span className="truncate">{text}</span>
        {count !== undefined && count > 0 && (
          <span className={countClass}>
            {count.toLocaleString("en-US")}
            <span className="sr-only"> open findings</span>
          </span>
        )}
      </Link>
    </li>
  );
  const view = views.find((v) => v.path === first);
  let screen = view ? <Resources key={view.path} view={view} /> : null;
  if (first === "inbox") screen = <Inbox />;
  if (first === "integrations") {
    const provider = providers.find((p) => p.id === second);
    screen = provider ? <IntegrationSetup key={provider.id} provider={provider} demo={version?.demo ?? false} /> : <Integrations />;
  }
  if (first === "rules") screen = <Rules />;
  if (first === "tokens") screen = <Tokens />;

  return (
    <div className="min-h-screen md:grid md:grid-cols-[248px_minmax(0,1fr)]">
      <header className="flex flex-col px-3 [scrollbar-width:thin] md:sticky md:top-0 md:h-screen md:overflow-y-auto">
        <div className="flex min-h-14 items-center gap-2 px-2.5 md:min-h-0 md:pt-4 md:pb-3">
          <Link to="/inbox" className="flex items-center gap-2 font-brand text-lg font-medium tracking-[-0.03em] text-[#111]">
            <Logo />
            Torqbit
          </Link>
          {version?.demo && <Badge>Demo data</Badge>}
          <Button className="ml-auto md:hidden" aria-expanded={open} aria-controls="nav" onClick={() => setOpen(!open)}>
            <Icon name={open ? "close" : "menu"} />
            Menu
          </Button>
        </div>
        <nav id="nav" className={cn("flex-1 flex-col gap-3.5 pb-3 md:flex", open ? "flex" : "hidden")} aria-label="Main">
          <SourcesCard sources={sources} active={first === "integrations"} />
          <ul className="grid grid-cols-[minmax(0,1fr)] gap-0.5">{item("inbox", "Inbox", "inbox", findings?.total)}</ul>
          <div>
            <p id="nav-findings" className={groupClass}>Findings by area</p>
            <ul className="grid grid-cols-[minmax(0,1fr)] gap-0.5" aria-labelledby="nav-findings">
              {areas.map((a) => (
                <li key={a.id}>
                  <Link to={url("/inbox", { area: a.id })} aria-current={area === a.id ? "page" : undefined} className={itemClass}>
                    <span className={cn("grid size-4.5 place-items-center rounded-[5px] text-white", a.tile)}>
                      <Icon name={a.icon} className="size-3" />
                    </span>
                    <span className="truncate">{a.name}</span>
                    <span className={countClass}>
                      {byArea(a.id).toLocaleString("en-US")}
                      <span className="sr-only"> open findings</span>
                    </span>
                  </Link>
                </li>
              ))}
            </ul>
          </div>
          <div>
            <p id="nav-resources" className={groupClass}>Resources</p>
            <ul className="grid grid-cols-[minmax(0,1fr)] gap-0.5" aria-labelledby="nav-resources">{views.map((v) => item(v.path, v.title, v.icon))}</ul>
          </div>
          <div>
            <p id="nav-setup" className={groupClass}>Setup</p>
            <ul className="grid grid-cols-[minmax(0,1fr)] gap-0.5" aria-labelledby="nav-setup">
              {item("integrations", "Integrations", "plug")}
              {item("rules", "Rules", "rules")}
              {item("tokens", "API tokens", "key")}
            </ul>
          </div>
          <div className="mt-auto grid grid-cols-[minmax(0,1fr)] gap-3">
            {findings && rules && <SavingsCard saving={findings.total_saving_month} total={findings.total} byArea={byArea} />}
            <div className="flex items-center gap-2.5 border-t px-1 pt-2.5">
              <span className="grid size-8 shrink-0 place-items-center rounded-full bg-linear-to-br from-[#f59e0b] to-[#3b5bdb] text-xs font-bold text-white uppercase" aria-hidden="true">
                {user.slice(0, 1)}
              </span>
              <span className="min-w-0 flex-1">
                <span className="block truncate font-medium capitalize">{user}</span>
                {version && <span className="block truncate text-xs text-muted-foreground" title={`Version ${version.version}`}>Version {version.version}</span>}
              </span>
              <Button variant="ghost" size="icon" onClick={logout} aria-label="Sign out" title="Sign out">
                <Icon name="signout" />
              </Button>
            </div>
            {error && <Problem text={error} />}
          </div>
        </nav>
      </header>
      <main className={cn("min-w-0 bg-background px-4 py-5 shadow-panel md:my-2 md:mr-2 md:rounded-xl md:px-8 md:py-7", inInbox && "md:p-0 xl:overflow-hidden")}>
        <div className={cn("mx-auto grid grid-cols-[minmax(0,1fr)] gap-5", inInbox ? "h-full" : "max-w-[1400px]")}>
          {screen ?? (first && <Note title="This page does not exist"><p><TextLink to="/inbox">Go to the inbox</TextLink></p></Note>)}
        </div>
      </main>
    </div>
  );
}

/** Which sources answered the latest scan; opens the integrations. */
function SourcesCard({ sources, active }: { sources?: SourceList; active: boolean }) {
  const used = sources?.sources.filter((s) => s.status !== "skipped") ?? [];
  const failed = used.filter((s) => s.status === "error").length;
  const last = used.map((s) => s.last_scan_at).filter((t): t is string => !!t).sort().at(-1);
  return (
    <Link
      to="/integrations"
      aria-current={active ? "page" : undefined}
      className="flex items-center gap-2.5 rounded-xl bg-background p-2 shadow-raised transition-shadow hover:shadow-card aria-[current]:ring-2 aria-[current]:ring-accent/25"
    >
      <span className="grid size-9 shrink-0 place-items-center rounded-lg bg-primary text-white shadow-primary">
        <Icon name="cloud" />
      </span>
      <span className="min-w-0 flex-1">
        <span className="flex items-center gap-1.5 font-medium">
          <span className={cn("size-1.5 shrink-0 rounded-full", !sources ? "bg-off" : failed ? "bg-danger" : used.length ? "bg-success" : "bg-off")} aria-hidden="true" />
          <span className="truncate">{!sources ? "\u00a0" : failed ? `${count(failed, "source")} failing` : `${count(used.length, "source")} connected`}</span>
        </span>
        <span className="block truncate text-xs text-muted-foreground">{last ? `Scanned ${ago(last)}` : "No scan yet"}</span>
      </span>
    </Link>
  );
}

/** What the open findings would save, split by area. */
function SavingsCard({ saving, total, byArea }: { saving: number; total: number; byArea: (a: string) => number }) {
  return (
    <Link to="/inbox" className="block rounded-xl bg-[#1d1b2e] bg-linear-to-br from-[#2a2552] to-[#15141f] p-3 text-white shadow-dialog transition-transform hover:-translate-y-px">
      <span className="flex items-center gap-2 text-xs font-medium text-white/70">
        <span className="size-1.5 rounded-full bg-success shadow-[0_0_0_3px_#22c54333]" aria-hidden="true" />
        Possible savings
      </span>
      <span className="mt-1 flex items-baseline gap-1">
        <span className="text-2xl font-bold tabular-nums">{usd(saving)}</span>
        <span className="text-xs text-white/60">a month</span>
      </span>
      {total > 0 && (
        <>
          <span className="sr-only">{count(total, "open finding")}</span>
          <span className="mt-2.5 flex h-1.5 gap-0.5 overflow-hidden rounded-full" aria-hidden="true">
            {areas.map((a) => byArea(a.id) > 0 && <span key={a.id} className={cn("h-full", a.dot)} style={{ flexGrow: byArea(a.id) }} />)}
          </span>
        </>
      )}
    </Link>
  );
}
