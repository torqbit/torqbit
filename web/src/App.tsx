import { useCallback, useEffect, useState } from "react";
import { ApiError, changedEvent, type FindingList, request, type Session, setSession, useApi, type Version } from "./api.ts";
import { Icon, type IconName, Logo } from "./icons.tsx";
import { Link, navigate, useLocation } from "./router.tsx";
import { Inbox } from "./screens/Inbox.tsx";
import { Integrations } from "./screens/Integrations.tsx";
import { Login } from "./screens/Login.tsx";
import { Resources, views } from "./screens/Resources.tsx";
import { Rules } from "./screens/Rules.tsx";
import { Tokens } from "./screens/Tokens.tsx";
import { Button, Note, Problem } from "./ui.tsx";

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

  if (error) return <main className="alone"><Problem text={error} retry={load} /></main>;
  if (session === undefined) return null;
  if (session === null) return <Login onLogin={setState} />;
  return <Shell onLogout={() => setState(null)} />;
}

function Shell({ onLogout }: { onLogout: () => void }) {
  const { path } = useLocation();
  const version = useApi<Version>("/version").data;
  const [open, setOpen] = useState(false);
  const [error, setError] = useState("");
  const [, first = ""] = path.split("/");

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
      <Link to={"/" + to} aria-current={first === to ? "page" : undefined}>
        <Icon name={icon} />
        <span>{text}</span>
        {count !== undefined && count > 0 && (
          <span className="count">
            {count.toLocaleString("en-US")}
            <span className="offscreen"> open findings</span>
          </span>
        )}
      </Link>
    </li>
  );
  const view = views.find((v) => v.path === first);
  let screen = view ? <Resources key={view.path} view={view} /> : null;
  if (first === "inbox") screen = <Inbox />;
  if (first === "integrations") screen = <Integrations />;
  if (first === "rules") screen = <Rules />;
  if (first === "tokens") screen = <Tokens />;

  return (
    <div className="shell">
      <header className="side">
        <div className="brand">
          <Link to="/inbox">
            <Logo />
            Torqbit
          </Link>
          {version?.demo && <span className="chip demo">Demo data</span>}
          <Button className="menu" aria-expanded={open} aria-controls="nav" onClick={() => setOpen(!open)}>
            <Icon name={open ? "close" : "menu"} />
            Menu
          </Button>
        </div>
        <nav id="nav" className={open ? "open" : ""} aria-label="Main">
          <ul>{item("inbox", "Inbox", "inbox", findings?.total)}</ul>
          <div>
            <p id="nav-resources">Resources</p>
            <ul aria-labelledby="nav-resources">{views.map((v) => item(v.path, v.title, v.icon))}</ul>
          </div>
          <div>
            <p id="nav-setup">Setup</p>
            <ul aria-labelledby="nav-setup">
              {item("integrations", "Integrations", "plug")}
              {item("rules", "Rules", "rules")}
              {item("tokens", "API tokens", "key")}
            </ul>
          </div>
          <div className="end">
            <button type="button" onClick={logout}>
              <Icon name="signout" />
              Sign out
            </button>
            {version && <small>Version {version.version}</small>}
            {error && <Problem text={error} />}
          </div>
        </nav>
      </header>
      <main>{screen ?? (first && <Note title="This page does not exist"><p><Link to="/inbox">Go to the inbox</Link></p></Note>)}</main>
    </div>
  );
}
