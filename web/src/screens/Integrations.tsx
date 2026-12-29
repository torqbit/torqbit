import { type Source, type SourceList, useApi } from "../api.ts";
import { ago, count } from "../format.ts";
import { Icon } from "../icons.tsx";
import { type SourceInfo, sources } from "../sources.ts";
import { Heading, Problem } from "../ui.tsx";

export function Integrations() {
  const { data, error, reload } = useApi<SourceList>("/sources");
  if (!data) return error ? <Problem text={error} retry={reload} /> : null;

  const state = new Map(data.sources.map((s) => [s.id, s]));
  const connected = sources.filter((s) => (state.get(s.id)?.status ?? "skipped") !== "skipped");
  const available = sources.filter((s) => !connected.includes(s));
  return (
    <>
      <Heading soft="Integrations.">{count(connected.length, "source")} connected</Heading>
      <p className="lead">
        Torqbit only reads. Sources are connected through the server's environment, <code>quotas.yaml</code> or the Helm values, not here.
      </p>
      {error && <Problem text={error} retry={reload} />}
      {connected.length > 0 && (
        <section>
          <h2>Connected</h2>
          <ul className="card rows">
            {connected.map((s) => (
              <Item key={s.id} info={s} source={state.get(s.id)} />
            ))}
          </ul>
        </section>
      )}
      {available.length > 0 && (
        <section>
          <h2>Available</h2>
          <p className="sub">These are not set up. Give the server the settings and access listed, then restart it.</p>
          <ul className="card rows">
            {available.map((s) => (
              <Item key={s.id} info={s} />
            ))}
          </ul>
        </section>
      )}
    </>
  );
}

function Item({ info, source }: { info: SourceInfo; source?: Source }) {
  return (
    <li className="integration">
      <div className="title">
        <span className="tile">
          <Icon name={info.icon} />
        </span>
        <div>
          <strong>{info.name}</strong>
          <span className="sub">{info.reads}</span>
        </div>
      </div>
      <div>
        <span className="sub">Access it needs</span>
        {info.access}
      </div>
      {source && (
        <div>
          {source.status === "error" ? <span className="chip high">Last scan had errors</span> : <span className="chip good">Working</span>}
          <span className="sub">
            {source.last_scan_at && `Scanned ${ago(source.last_scan_at)}. `}
            {count(source.resources, "resource")}, {count(source.open_findings, "finding")}.
            {source.status === "error" && " The server log has the reason."}
          </span>
        </div>
      )}
    </li>
  );
}
