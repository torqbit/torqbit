export function usd(n: number): string {
  const digits = Math.abs(n) >= 100 || Number.isInteger(n) ? 0 : 2;
  return n.toLocaleString("en-US", { style: "currency", currency: "USD", minimumFractionDigits: digits, maximumFractionDigits: digits });
}

export function count(n: number, one: string, many = one + "s"): string {
  return `${n.toLocaleString("en-US")} ${n === 1 ? one : many}`;
}

export function date(iso: string): string {
  return new Date(iso).toLocaleDateString("en-GB", { day: "numeric", month: "short", year: "numeric" });
}

export function ago(iso: string, now = Date.now()): string {
  const min = Math.floor((now - Date.parse(iso)) / 60_000);
  if (min < 1) return "just now";
  if (min < 60) return `${min} min ago`;
  if (min < 48 * 60) return `${count(Math.floor(min / 60), "hour")} ago`;
  return `${Math.floor(min / 1440)} days ago`;
}

const names: Record<string, [label: string, unit?: string]> = {
  current: ["Now"],
  recommended: ["Recommended"],
  utilization: ["Usage"],
  monthly_cost_usd: ["Cost per month", "$"],
  cpu_avg_pct: ["Average CPU", "%"],
  cpu_p95_hourly_pct: ["CPU, 95th-percentile hour", "%"],
  cpu_max_hourly_pct: ["CPU, busiest hour", "%"],
  cpu_max_pct: ["CPU, peak", "%"],
  connections_max: ["Most connections"],
  replicas: ["Replicas"],
  peak_cpu_milli: ["CPU used, peak", "m"],
  peak_memory_mib: ["Memory used, peak", " MiB"],
  request_cpu_milli: ["CPU requested", "m"],
  request_mem_mib: ["Memory requested", " MiB"],
  request_cpu_pct: ["CPU requested", "%"],
  request_mem_pct: ["Memory requested", "%"],
  usage_cpu_pct: ["CPU used", "%"],
  usage_mem_pct: ["Memory used", "%"],
  spend_30d_usd: ["Spend, 30 days", "$"],
  coding_agent_spend_30d_usd: ["Coding agents, 30 days", "$"],
  requests: ["Requests"],
  requests_running: ["Running now"],
  requests_waiting: ["Waiting now"],
  avg_prompt_tokens: ["Tokens per prompt"],
  cached_prompt_pct: ["Prompt tokens cached", "%"],
  prefix_cache_hit_pct: ["Prefix cache hits", "%"],
  kv_cache_used_pct: ["KV cache used", "%"],
  prompt_tokens: ["Prompt tokens"],
  completion_tokens: ["Completion tokens"],
  projection_factor: ["Month projection", "×"],
  prefix_cache_queries: ["Prefix cache lookups, tokens"],
  prefix_cache_hits: ["Prefix cache hits, tokens"],
  flaky_runs: ["Flaky runs"],
  job_runs: ["Job runs, 14 days"],
  job_failures: ["Failed"],
  job_minutes: ["Minutes, 14 days"],
  wasted_minutes: ["Minutes wasted"],
  critical: ["Critical"],
  high: ["High"],
  fixable: ["Fix available"],
  misconfigurations: ["Misconfigurations"],
  secrets: ["Secrets"],
  report_age_days: ["Report age, days"],
};

const order = Object.keys(names);

/** Sorts evidence so that the conclusion comes before the measurements. */
export function byImportance(a: { key: string }, b: { key: string }): number {
  const rank = (k: string) => (order.indexOf(k) + 1 || order.length + 1);
  return rank(a.key) - rank(b.key) || a.key.localeCompare(b.key);
}

export function label(key: string): string {
  return names[key]?.[0] ?? key.replaceAll("_", " ");
}

export function measure(key: string, value: string | number | undefined): string {
  if (value === undefined || value === "") return "–";
  const n = Number(value);
  if (Number.isNaN(n)) return String(value);
  const unit = names[key]?.[1] ?? "";
  if (unit === "$") return usd(n);
  return n.toLocaleString("en-US", { maximumFractionDigits: unit === "%" ? 1 : n >= 1000 ? 0 : 2 }) + unit;
}

/** Some findings are about a risk and save nothing by themselves. */
export function saving(n: number): string {
  return n > 0 ? `Saves about ${usd(n)} a month` : "No direct saving";
}
