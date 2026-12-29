import { type Source, type SourceList, useApi } from "../api.ts";
import { ago, count } from "../format.ts";
import { providers } from "../setup.ts";
import { Badge } from "../components/ui/badge.tsx";
import { Button } from "../components/ui/button.tsx";
import { Tile } from "../icons.tsx";
import { Link } from "../router.tsx";
import { type SourceInfo, sources } from "../sources.ts";
import { Heading, Problem, Rows, Sub } from "../ui.tsx";

export function Integrations() {
  const { data, error, reload } = useApi<SourceList>("/sources");
  if (!data) return error ? <Problem text={error} retry={reload} /> : null;

  const state = new Map(data.sources.map((s) => [s.id, s]));
  const connected = sources.filter((s) => (state.get(s.id)?.status ?? "skipped") !== "skipped");
  const available = sources.filter((s) => !connected.includes(s));
  return (
    <>
      <Heading title="Integrations">
        {count(connected.length, "source")} connected. Torqbit only reads. Sources are connected through the server's environment, <code>quotas.yaml</code> or the Helm values. For AWS, Google Cloud and Azure, a form here writes the settings for you.
      </Heading>
      {error && <Problem text={error} retry={reload} />}
      {connected.length > 0 && (
        <section className="grid gap-3">
          <h2 className="font-medium">Connected</h2>
          <Rows>
            {connected.map((s) => (
              <Item key={s.id} info={s} source={state.get(s.id)} />
            ))}
          </Rows>
        </section>
      )}
      {available.length > 0 && (
        <section className="grid gap-3">
          <div>
            <h2 className="font-medium">Available</h2>
            <p className="text-muted-foreground">These are not connected. Give the server the settings and access listed, then restart it.</p>
          </div>
          <Rows>
            {available.map((s) => (
              <Item key={s.id} info={s} />
            ))}
          </Rows>
        </section>
      )}
    </>
  );
}

function Item({ info, source }: { info: SourceInfo; source?: Source }) {
  return (
    <li className="grid gap-x-7 gap-y-3 px-4 py-3 lg:grid-cols-[1fr_1.4fr_1fr_4.5rem]">
      <div className="flex gap-4">
        <Tile icon={info.icon} />
        <div className="min-w-0">
          <strong className="font-medium">{info.name}</strong>
          <Sub>{info.reads}</Sub>
        </div>
      </div>
      <div className="wrap-anywhere">
        <Sub>Access it needs</Sub>
        {info.access}
      </div>
      {source && (
        <div className="grid content-start gap-1">
          {source.status === "error" ? <Badge variant="danger">Last scan had errors</Badge> : <Badge variant="success">Working</Badge>}
          <Sub>
            {source.last_scan_at && `Scanned ${ago(source.last_scan_at)}. `}
            {count(source.resources, "resource")}, {count(source.open_findings, "finding")}.
            {source.status === "error" && " The server log has the reason."}
          </Sub>
        </div>
      )}
      {providers.some((p) => p.id === info.id) && (
        <Button asChild size="sm" className="justify-self-start lg:col-start-4 lg:justify-self-end">
          <Link to={`/integrations/${info.id}`} aria-label={`Set up ${info.name}`}>
            Set up
          </Link>
        </Button>
      )}
    </li>
  );
}
