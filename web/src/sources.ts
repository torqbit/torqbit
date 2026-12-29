import type { IconName } from "./icons.tsx";

export interface SourceInfo {
  icon: IconName;
  id: string;
  name: string;
  reads: string;
  access: string;
}

/** What Torqbit can read today, and the least access it needs. */
export const sources: SourceInfo[] = [
  { id: "k8s", icon: "kubernetes", name: "Kubernetes", reads: "Container requests and usage, nodes", access: "The chart's ClusterRole (get, list and watch only) and metrics-server" },
  { id: "aws", icon: "cloud", name: "AWS", reads: "EC2, RDS, EBS volumes", access: "Describe calls for EC2 and RDS, cloudwatch:GetMetricData and sts:GetCallerIdentity, or the ReadOnlyAccess policy" },
  { id: "gcp", icon: "cloud", name: "Google Cloud", reads: "Compute Engine, Cloud SQL, persistent disks", access: "roles/compute.viewer, roles/cloudsql.viewer and roles/monitoring.viewer" },
  { id: "azure", icon: "cloud", name: "Azure", reads: "Virtual machines, managed disks, PostgreSQL, MySQL and SQL databases", access: "The built-in Reader role on each subscription" },
  { id: "do", icon: "cloud", name: "DigitalOcean", reads: "Droplets, volumes, managed databases", access: "A read-only API token in DIGITALOCEAN_TOKEN" },
  { id: "ai", icon: "ai", name: "AI gateway", reads: "Requests, tokens and cost per team and model", access: "Nothing. It is part of this server, and prompts are never stored" },
  { id: "litellm", icon: "ai", name: "LiteLLM", reads: "Keys, budgets, spend and token counts per key and model", access: "audit.litellm.url and the key of a user with the role proxy_admin_viewer in LITELLM_API_KEY" },
  { id: "vllm", icon: "ai", name: "vLLM", reads: "Load, tokens and prefix cache of self-hosted models", access: "audit.vllm.endpoints and network access to /metrics" },
  { id: "github", icon: "jobs", name: "GitHub Actions", reads: "Workflow runs and jobs of the last 14 days", access: "audit.github.repositories and a fine-grained token with read access to Actions in GITHUB_TOKEN" },
  { id: "trivy", icon: "shield", name: "Trivy", reads: "Vulnerability, misconfiguration and secret counts from JSON reports", access: "audit.trivy.reports, a directory the server can read" },
];

export function sourceName(id: string): string {
  return sources.find((s) => s.id === id)?.name ?? id;
}
