# Integrations reference

Torqbit reads clouds and AI deployments, and only reads. Give it the access below and nothing more. The **Integrations** page of the web interface shows which sources work.

For AWS, Google Cloud and Azure, **Set up** on that page opens a form. It writes the settings and commands for the sign-in method you choose, to copy and run yourself. The form saves nothing and never asks for a secret.

One server reads one AWS account. It can read several Google Cloud projects or Azure subscriptions, if one identity has access to them all.

Without `audit.providers` (or `--providers`), Torqbit uses every cloud whose credentials it finds, and every other source that you configured. A list there limits it to those sources and scans them even when no credentials are detected.

| Name | Reads | Needs |
|---|---|---|
| `aws` | EC2, RDS, EBS volumes | `ReadOnlyAccess`, or the calls listed below |
| `gcp` | Compute Engine, Cloud SQL, persistent disks | `roles/compute.viewer`, `roles/cloudsql.viewer`, `roles/monitoring.viewer` |
| `azure` | Virtual machines, managed disks, databases, blob containers | The built-in Reader role |
| `do` | Droplets, volumes, managed databases | A read-only API token |
| `litellm` | Keys, budgets, spend and token counts | A key of a user with the role `proxy_admin_viewer` |
| `vllm` | Load, tokens and prefix cache | Network access to `/metrics` |

## Clouds

- **AWS** uses the default credential chain. Inside a cluster, use IRSA or EKS Pod Identity. Without `ReadOnlyAccess`, allow `ec2:DescribeInstances`, `ec2:DescribeVolumes`, `ec2:DescribeRegions`, `rds:DescribeDBInstances`, `cloudwatch:GetMetricData` and `sts:GetCallerIdentity`. Regions: `audit.aws.regions`.
- **Google Cloud** uses application default credentials, or Workload Identity on GKE. On a Compute Engine virtual machine with an attached service account, name the provider: `--providers gcp`. Projects: `audit.gcp.projects`. The Compute Engine, Cloud SQL Admin and Cloud Monitoring APIs must be on.
- **Azure** uses the standard `AZURE_*` variables, Workload Identity, or `az login`. For a managed identity, name the provider: `--providers azure`. Subscriptions: `audit.azure.subscriptions`.
- **DigitalOcean** uses `DIGITALOCEAN_TOKEN`.

The README has [step-by-step instructions](../README.md#configuring-credentials).

## LiteLLM

```yaml
audit:
  litellm:
    url: http://litellm:4000
    api_key: ${LITELLM_API_KEY}
```

Create a user with the role `proxy_admin_viewer` and a key for them. That role can see all keys and spend but change nothing. Torqbit reads `/key/list`, `/team/list`, `/user/daily/activity` and `/tag/daily/activity` for the last 30 days. It never sees prompts, and it stores the hash that LiteLLM uses to identify a key, not the key. Used by AI-01, AI-03 and AI-04.

## vLLM

```yaml
audit:
  vllm:
    endpoints: [http://vllm-chat:8000, http://vllm-code:8000]
```

Torqbit adds `/metrics` to each address. The counters start at zero when a server restarts. Used by AI-01.

## Running Torqbit in Kubernetes

Put the credentials in the Secret named by `existingSecret` (`torqbit-secrets`), and the rest under `config:`:

```yaml
config:
  audit:
    litellm:
      url: http://litellm.ai:4000
      api_key: ${LITELLM_API_KEY}
    vllm:
      endpoints: [http://vllm-chat.ai:8000]
```

Torqbit reads nothing from the cluster itself, so the chart creates no ClusterRole.
