import { type ResourceKind, type ResourceList, useApi } from "../api.ts";
import { count, label, measure, usd } from "../format.ts";
import type { IconName } from "../icons.tsx";
import { Link, url, useLocation } from "../router.tsx";
import { sourceName } from "../sources.ts";
import { Filters, Heading, Note, Pager, Problem, Stats } from "../ui.tsx";

interface Kind {
  kind: ResourceKind;
  name: string;
  one: string;
  metrics: string[];
  /** Said instead of the monthly cost for kinds that have none. */
  heading?: string;
  /** No rule looks at this kind, so "no findings" would sound like "all fine". */
  unjudged?: boolean;
}

export interface View {
  path: string;
  title: string;
  icon: IconName;
  kinds: [Kind, ...Kind[]];
}

export const views: View[] = [
  { path: "virtual-machines", title: "Virtual machines", icon: "vm", kinds: [{ kind: "vm", name: "Virtual machines", one: "virtual machine", metrics: ["cpu_avg_pct", "cpu_max_hourly_pct"] }] },
  { path: "storage", title: "Storage", icon: "volume", kinds: [{ kind: "volume", name: "Volumes", one: "unattached volume", metrics: [] }] },
  { path: "databases", title: "Databases", icon: "database", kinds: [{ kind: "database", name: "Databases", one: "database", metrics: ["cpu_avg_pct", "connections_max"] }] },
  {
    path: "kubernetes",
    title: "Kubernetes",
    icon: "kubernetes",
    kinds: [
      { kind: "container", name: "Containers", one: "container", metrics: ["request_cpu_milli", "peak_cpu_milli", "request_mem_mib", "peak_memory_mib"] },
      { kind: "node", name: "Nodes", one: "node", metrics: ["request_cpu_pct", "usage_cpu_pct", "request_mem_pct", "usage_mem_pct"] },
    ],
  },
  {
    path: "ai-deployments",
    title: "AI deployments",
    icon: "ai",
    kinds: [
      { kind: "ai-usage", name: "Models", one: "model in use", metrics: ["requests", "avg_prompt_tokens", "cached_prompt_pct"] },
      { kind: "ai-key", name: "Keys", one: "key", metrics: ["spend_30d_usd", "coding_agent_spend_30d_usd"], heading: "Keys that can spend" },
      { kind: "ai-model", name: "Self-hosted", one: "self-hosted model", metrics: ["requests_running", "requests_waiting", "kv_cache_used_pct", "prefix_cache_hit_pct"], heading: "Models you serve" },
    ],
  },
  { path: "security-scans", title: "Security scans", icon: "shield", kinds: [{ kind: "security-scan", name: "Scanned artifacts", one: "scan", metrics: ["critical", "high", "fixable", "misconfigurations", "secrets", "report_age_days"], heading: "Latest scan of each artifact", unjudged: true }] },
  { path: "github-jobs", title: "GitHub jobs", icon: "jobs", kinds: [{ kind: "ci-job", name: "Jobs", one: "job", metrics: ["job_runs", "job_failures", "flaky_runs", "wasted_minutes"] }] },
];

const pageSize = 50;

export function Resources({ view }: { view: View }) {
  const [first] = view.kinds;
  const { query } = useLocation();
  const kind = view.kinds.find((k) => k.kind === query.get("kind")) ?? first;
  const source = query.get("source") ?? "";
  const flagged = query.get("flagged") === "true";
  const offset = Number(query.get("offset")) || 0;
  const { data, error, reload } = useApi<ResourceList>(url("/resources", { kind: kind.kind, source, flagged: flagged ? "true" : "", offset, limit: pageSize }));
  const here = (change: { kind?: string; source?: string; flagged?: string; offset?: number }) => {
    const q = { kind: kind.kind as string, source, flagged: flagged ? "true" : "", offset: 0, ...change };
    return url("/" + view.path, { ...q, kind: q.kind === first.kind ? "" : q.kind });
  };
  const sum = data?.summary;

  return (
    <>
      <Heading soft={view.title + "."}>{sum ? (kind.heading ?? `${usd(sum.monthly_cost)} a month at list price`) : ""}</Heading>
      {kind.unjudged && <p className="lead">Counts from the reports. Torqbit has no rules for them yet, so they do not appear in the inbox.</p>}
      {sum && (
        <Stats
          items={[
            [kind.name, sum.resources.toLocaleString("en-US")],
            ...(kind.unjudged
              ? []
              : ([
                  ["With open findings", sum.flagged.toLocaleString("en-US")],
                  ["Possible saving per month", usd(sum.saving_month)],
                ] as [string, string][])),
          ]}
        />
      )}
      <div className="toolbar">
        {view.kinds.length > 1 && <Filters label="Kind" items={view.kinds.map((k) => ({ to: here({ kind: k.kind, source: "" }), text: k.name, active: k === kind }))} />}
        {!kind.unjudged && <Filters
          label="Filter"
          items={[
            { to: here({ source: "", flagged: "" }), text: "All", active: !source && !flagged },
            { to: here({ flagged: flagged ? "" : "true" }), text: "With findings", active: flagged },
            ...(sum && sum.sources.length > 1 ? sum.sources.map((s) => ({ to: here({ source: s === source ? "" : s }), text: sourceName(s), active: s === source })) : []),
          ]}
        />}
      </div>
      {error && <Problem text={error} retry={reload} />}
      {data?.total === 0 && (
        <Note title={sum?.resources ? "Nothing matches these filters" : `No ${kind.one}s found`}>
          {!sum?.resources && (
            <p>
              <Link to="/integrations">Check that the source is connected</Link>
            </p>
          )}
        </Note>
      )}
      {data && data.total > 0 && (
        <div className="card scroll" tabIndex={0} role="region" aria-label={count(data.total, kind.one)}>
          <table className="data">
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col">Source</th>
                {kind.metrics.map((m) => (
                  <th scope="col" className="num" key={m}>
                    {label(m)}
                  </th>
                ))}
                {!kind.heading && (
                  <th scope="col" className="num">
                    Cost per month
                  </th>
                )}
                {!kind.unjudged && <th scope="col">Finding</th>}
              </tr>
            </thead>
            <tbody>
              {data.resources.map((r) => (
                <tr key={r.resource.id}>
                  <th scope="row">
                    {r.resource.name}
                    <span className="sub">{[r.resource.team, r.resource.namespace, r.resource.kind === "container" ? r.resource.external_id.split("/")[1] : r.resource.region].filter(Boolean).join(", ")}</span>
                  </th>
                  <td>
                    {sourceName(r.resource.source)}
                    <span className="sub">{r.resource.account}</span>
                  </td>
                  {kind.metrics.map((m) => (
                    <td className="num" key={m}>
                      {measure(m, r.metrics[m])}
                    </td>
                  ))}
                  {!kind.heading && <td className="num">{r.monthly_cost > 0 ? usd(r.monthly_cost) : "–"}</td>}
                  {!kind.unjudged && <td>
                    {r.open_findings[0] !== undefined ? <Link to={`/inbox/${r.open_findings[0]}`}>{r.open_findings.length > 1 ? `View first of ${r.open_findings.length}` : "View finding"}</Link> : <span className="sub">None</span>}
                  </td>}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {data && <Pager offset={offset} size={pageSize} total={data.total} to={(o) => here({ offset: o })} />}
    </>
  );
}
