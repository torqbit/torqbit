import { type ResourceKind, type ResourceList, useApi } from "../api.ts";
import { count, label, measure, usd } from "../format.ts";
import type { IconName } from "../icons.tsx";
import { url, useLocation } from "../router.tsx";
import { sourceName } from "../sources.ts";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "../components/ui/table.tsx";
import { Card, Filters, Heading, Note, Pager, Problem, Stats, Sub, Tabs, TextLink } from "../ui.tsx";

interface Kind {
  kind: ResourceKind;
  name: string;
  one: string;
  metrics: string[];
  /** Said instead of the monthly cost for kinds that have none. */
  heading?: string;
  /** No rule looks at this kind, so "no findings" would sound like "all fine". */
  unjudged?: boolean;
  /** Said after the heading, e.g. where the numbers come from. */
  note?: string;
}

export interface View {
  path: string;
  title: string;
  icon: IconName;
  kinds: [Kind, ...Kind[]];
}

export const views: View[] = [
  { path: "virtual-machines", title: "Virtual machines", icon: "vm", kinds: [{ kind: "vm", name: "Virtual machines", one: "virtual machine", metrics: ["cpu_avg_pct", "cpu_max_hourly_pct"] }] },
  {
    path: "storage",
    title: "Storage",
    icon: "volume",
    kinds: [
      { kind: "volume", name: "Volumes", one: "volume", metrics: ["size_gib", "attached"] },
      {
        kind: "blob-container",
        name: "Blob containers",
        one: "blob container",
        metrics: ["account_blob_gib", "days_since_modified", "public_access"],
        heading: "Containers in your Azure storage accounts",
        unjudged: true,
        note: " Azure reports no size per container, so the size shown is all the blob data of its storage account. Torqbit has no rules for containers yet, so they do not appear in the inbox.",
      },
    ],
  },
  { path: "databases", title: "Databases", icon: "database", kinds: [{ kind: "database", name: "Databases", one: "database", metrics: ["cpu_avg_pct", "connections_max"] }] },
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
      <Heading title={view.title}>
        {/* Keeps its height while loading. */}
        {sum ? (kind.heading ?? `${usd(sum.monthly_cost)} a month at list price`) + "." : "\u00a0"}
        {sum && kind.note}
      </Heading>
      {view.kinds.length > 1 && <Tabs label="Kind" items={view.kinds.map((k) => ({ to: here({ kind: k.kind, source: "" }), text: k.name, active: k === kind }))} />}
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
        {!kind.unjudged && <Filters
          label="Filter"
          items={[
            { to: here({ source: "", flagged: "" }), text: "All", active: !source && !flagged },
            { to: here({ flagged: flagged ? "" : "true" }), text: "With findings", active: flagged },
            ...(sum && sum.sources.length > 1 ? sum.sources.map((s) => ({ to: here({ source: s === source ? "" : s }), text: sourceName(s), active: s === source })) : []),
          ]}
        />}
      {error && <Problem text={error} retry={reload} />}
      {data?.total === 0 && (
        <Note title={sum?.resources ? "Nothing matches these filters" : `No ${kind.one}s found`}>
          {!sum?.resources && (
            <p>
              <TextLink to="/integrations">Check that the source is connected</TextLink>
            </p>
          )}
        </Note>
      )}
      {data && data.total > 0 && (
        <Card className="overflow-x-auto" tabIndex={0} role="region" aria-label={count(data.total, kind.one)}>
          <Table>
            <TableHeader>
              <tr>
                <TableHead>Name</TableHead>
                <TableHead>Source</TableHead>
                {kind.metrics.map((m) => (
                  <TableHead className="text-right" key={m}>
                    {label(m)}
                  </TableHead>
                ))}
                {!kind.heading && <TableHead className="text-right">Cost per month</TableHead>}
                {!kind.unjudged && <TableHead>Finding</TableHead>}
              </tr>
            </TableHeader>
            <TableBody>
              {data.resources.map((r) => (
                <TableRow key={r.resource.id}>
                  <th scope="row" className="min-w-52 px-4 py-2 text-left font-medium wrap-anywhere">
                    {r.resource.name}
                    <Sub>{[r.resource.team, r.resource.region].filter(Boolean).join(", ")}</Sub>
                  </th>
                  <TableCell className="whitespace-nowrap">
                    {sourceName(r.resource.source)}
                    <Sub>{r.resource.account}</Sub>
                  </TableCell>
                  {kind.metrics.map((m) => (
                    <TableCell className="text-right whitespace-nowrap tabular-nums" key={m}>
                      {measure(m, r.metrics[m])}
                    </TableCell>
                  ))}
                  {!kind.heading && <TableCell className="text-right whitespace-nowrap tabular-nums">{r.monthly_cost > 0 ? usd(r.monthly_cost) : "–"}</TableCell>}
                  {!kind.unjudged && (
                    <TableCell className="whitespace-nowrap">
                      {r.open_findings[0] !== undefined ? <TextLink to={`/inbox/${r.open_findings[0]}`}>{r.open_findings.length > 1 ? `View first of ${r.open_findings.length}` : "View finding"}</TextLink> : <Sub>None</Sub>}
                    </TableCell>
                  )}
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </Card>
      )}
      {data && <Pager offset={offset} size={pageSize} total={data.total} to={(o) => here({ offset: o })} />}
    </>
  );
}
