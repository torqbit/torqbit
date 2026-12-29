import { useCallback, useEffect, useState } from "react";
import { ApiError, changedEvent, type FindingList, request, type Session, setSession, useApi, type Version } from "./api.ts";
import { Icon, type IconName, Logo } from "./icons.tsx";
import { Link, navigate, useLocation } from "./router.tsx";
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
  return <Shell onLogout={() => setState(null)} />;
}

const itemClass =
  "flex h-8 w-full items-center gap-3 rounded-md px-3 font-medium text-muted-foreground transition-colors hover:bg-black/4 hover:text-primary aria-[current]:bg-black/5 aria-[current]:text-primary";
const groupClass = "px-3 pb-1.5 text-xs font-medium text-muted-foreground";

function Shell({ onLogout }: { onLogout: () => void }) {
  const { path } = useLocation();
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

  const { data: findings, reload: recount } = useApi<FindingList>("/findings?limit=1");
  useEffect(() => {
    window.addEventListener(changedEvent, recount);
    return () => window.removeEventListener(changedEvent, recount);
  }, [recount]);

  const item = (to: string, text: string, icon: IconName, count?: number) => (
    <li key={to}>
      <Link to={"/" + to} aria-current={first === to ? "page" : undefined} className={itemClass}>
        <Icon name={icon} />
        <span className="truncate">{text}</span>
        {count !== undefined && count > 0 && (
          <Badge className="ml-auto">
            {count.toLocaleString("en-US")}
            <span className="sr-only"> open findings</span>
          </Badge>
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
    <div className="min-h-screen md:grid md:grid-cols-[220px_minmax(0,1fr)]">
      <header className="flex flex-col px-3 md:sticky md:top-0 md:h-screen md:overflow-y-auto">
        <div className="flex min-h-14 items-center gap-2 px-3 md:min-h-0 md:pt-6 md:pb-5">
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
        <nav id="nav" className={cn("flex-1 flex-col gap-5 pb-3 md:flex", open ? "flex" : "hidden")} aria-label="Main">
          <ul className="grid gap-0.5">{item("inbox", "Inbox", "inbox", findings?.total)}</ul>
          <div>
            <p id="nav-resources" className={groupClass}>Resources</p>
            <ul className="grid gap-0.5" aria-labelledby="nav-resources">{views.map((v) => item(v.path, v.title, v.icon))}</ul>
          </div>
          <div>
            <p id="nav-setup" className={groupClass}>Setup</p>
            <ul className="grid gap-0.5" aria-labelledby="nav-setup">
              {item("integrations", "Integrations", "plug")}
              {item("rules", "Rules", "rules")}
              {item("tokens", "API tokens", "key")}
            </ul>
          </div>
          <div className="mt-auto grid gap-2">
            <button type="button" className={itemClass} onClick={logout}>
              <Icon name="signout" />
              Sign out
            </button>
            {version && <p className="px-3 text-xs font-medium wrap-anywhere text-muted-foreground">Version {version.version}</p>}
            {error && <Problem text={error} />}
          </div>
        </nav>
      </header>
      <main className="min-w-0 bg-background px-4 py-5 shadow-panel md:my-2 md:mr-2 md:rounded-lg md:px-8 md:py-7">
        <div className="mx-auto grid max-w-[1400px] grid-cols-[minmax(0,1fr)] gap-5">{screen ?? (first && <Note title="This page does not exist"><p><TextLink to="/inbox">Go to the inbox</TextLink></p></Note>)}</div>
      </main>
    </div>
  );
}
