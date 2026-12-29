# Rules reference

Torqbit finds waste and risks with the ten rules below. Each one is a YAML file in [`rules/`](../rules). A rule never changes anything: it produces a finding with evidence and a command that you can run yourself.

## Change a rule

Put a file with the same `id` and only the fields you want to change in a directory, and set `server.rules_dir` in `quotas.yaml`:

```yaml
# my-rules/vm.yaml
id: CLOUD-01
trigger:
  params:
    avg_cpu_below_pct: 8
```

`enabled: false` turns a rule off. With a [data directory](data-and-auth.md), the **Rules** page has a switch for this too, and that switch wins over the files.

- Some thresholds can also be set under `audit:` in `quotas.yaml`. That value wins over the rule file, and Torqbit logs a warning when they differ.
- An unknown field or parameter stops Torqbit at startup, with the file and the mistake in the message.
- Fix commands are templates that people copy into a shell. Treat the rules directory as trusted.
- In Kubernetes, mount the directory with `extraVolumes` and `extraVolumeMounts`, and set `config.server.rules_dir`.

## Severity

Rules marked *from the saving* are low below $50 a month, medium below $500 and high from $500. The others have a fixed severity.

`audit.min_monthly_savings_usd` (`--min-savings`) hides smaller findings, except those of AI-01, AI-03, AI-04 and CI-01, which can matter without a saving.

## Cloud

### CLOUD-01 Idle virtual machine

EC2, Compute Engine, Azure and DigitalOcean machines that are much larger than their workload needs. Severity: from the saving.

Triggers when the average CPU over the lookback window (`audit.lookback_days`, 7) is below the limit and the busy hours leave room for a smaller size. Sizing uses hourly averages, so short spikes do not count. A machine needs data for at least half of the window.

| Parameter | Default | Meaning |
|---|---|---|
| `avg_cpu_below_pct` | 5 | Average CPU limit. Also `audit.vm_idle_cpu_percent` |
| `one_step_p95_below_pct` | 30 | One size smaller: limit for the 95th-percentile hour |
| `one_step_busiest_below_pct` | 50 | One size smaller: limit for the busiest hour |
| `two_step_avg_below_pct` | 2 | Two sizes smaller: average CPU limit |
| `two_step_p95_below_pct` | 15 | Two sizes smaller: limit for the 95th-percentile hour |
| `two_step_busiest_below_pct` | 25 | Two sizes smaller: limit for the busiest hour |

Saving: list price of the current size minus the recommended one, over 730 hours.

### CLOUD-02 Orphaned storage volume

EBS volumes, persistent disks, Azure managed disks and DigitalOcean volumes that are not attached to any machine. Severity: from the saving. No parameters.

Saving: the full list price of the volume. The cost of a snapshot is not subtracted. The fix takes a snapshot, then **deletes** the volume.

### CLOUD-03 Idle database

RDS, Cloud SQL, Azure and DigitalOcean databases without clients, or with so little CPU use that a smaller size would do. Severity: from the saving.

| Parameter | Default | Meaning |
|---|---|---|
| `avg_cpu_below_pct` | 10 | Average CPU limit. Also `audit.db_idle_cpu_percent` |
| `busiest_hour_below_pct` | 40 | Limit for the busiest hour |

DigitalOcean only reports samples, so there the highest sample has to be below `avg_cpu_below_pct`.

Saving: the full compute price for unused databases, otherwise the difference to one size smaller. The fix for an unused RDS database **deletes** it with a final snapshot.

## Kubernetes

### K8S-01 Oversized container requests

Containers that reserve far more CPU or memory than they use at their peak. Severity: from the saving.

| Parameter | Default | Meaning |
|---|---|---|
| `headroom_pct` | 25 | Added to the peak. Also `audit.kubernetes.headroom_percent` |
| `min_reduction_pct` | 10 | Ignore smaller reductions |
| `min_cpu_millicores` | 10 | Never recommend less CPU. Also `audit.kubernetes.min_cpu_millicores` |
| `min_memory_mib` | 32 | Never recommend less memory. Also `audit.kubernetes.min_memory_mib` |

Saving: freed requests across all replicas at the rates in `audit.pricing`.

### K8S-02 Node can be removed

A node that is mostly empty, whose pods fit on the other nodes. Severity: from the saving.

| Parameter | Default | Meaning |
|---|---|---|
| `low_request_pct` | 30 | Limit for requested CPU and memory |
| `low_usage_pct` | 30 | Limit for used CPU and memory |
| `target_fill_pct` | 80 | The other nodes have to stay below this |

Saving: the node's CPU and memory at the rates in `audit.pricing`.

## AI

### AI-01 Uncached repeated prompt

Long prompts that hardly use a prompt cache. Needs LiteLLM or vLLM. Severity: from the saving.

| Parameter | Default | Meaning |
|---|---|---|
| `min_requests` | 200 | Ignore models with fewer requests |
| `min_avg_prompt_tokens` | 2000 | Ignore shorter prompts |
| `max_cached_pct` | 10 | LiteLLM: cached share of the prompt tokens |
| `repeated_share_pct` | 50 | Assumed share of the uncached tokens that repeats |
| `cached_discount_pct` | 50 | Assumed discount for cached tokens |

The saving is an estimate built on the last two values: LiteLLM reports how much was cached, not whether prompts repeat. On vLLM, the rule fires only when prefix caching is off, and the saving is $0 because GPU time has no price in Torqbit.

### AI-02 Premium model for short answers

A premium model that mostly gives short answers in Torqbit's own [AI gateway](../README.md#ai-gateway). Severity: from the saving.

| Parameter | Default | Meaning |
|---|---|---|
| `min_requests` | 50 | Ignore models with fewer requests this month |
| `max_avg_completion_tokens` | 350 | Average answer length |

Saving: the same tokens at the price of the cheaper sibling, projected to a full month.

### AI-03 Shared key without a budget

A LiteLLM key that belongs to no person, where neither the key nor its team has a budget. Severity: medium.

| Parameter | Default | Meaning |
|---|---|---|
| `min_monthly_spend_usd` | 10 | Ignore keys that spent less in 30 days |
| `budget_headroom_pct` | 50 | Added to the current spend for the suggested budget |

Saving: none. This is a risk, not waste.

### AI-04 Unusual coding-agent spend

A LiteLLM key that spends far more on coding agents than the others. Severity: medium.

| Parameter | Default | Meaning |
|---|---|---|
| `min_monthly_spend_usd` | 100 | Ignore keys that spent less on coding agents in 30 days |
| `times_median` | 3 | How many times the median counts as unusual |
| `min_keys` | 5 | Fewer keys with coding agents are too few to compare |

Agents are recognised by the User-Agent that LiteLLM records. Saving: none, because high spend can be justified.

## CI

### CI-01 Flaky CI job

A GitHub Actions job that fails and then passes when the same run is started again. Looks at the last 14 days. Severity: medium.

| Parameter | Default | Meaning |
|---|---|---|
| `min_flaky_runs` | 3 | Ignore jobs that were flaky in fewer runs |

Saving: the minutes of the failed attempts at GitHub's list price for standard runners, projected to a month. Public repositories, self-hosted runners and larger runners count as $0.
