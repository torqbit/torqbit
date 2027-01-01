# Torqbit

**Torqbit finds the cloud servers, databases, disks and AI deployments you pay for but hardly use, and shows how much you would save by shrinking or removing them.**

It runs on your own computer or server with read-only access, so it never changes anything, and no names or secrets from your accounts leave your network. It checks AWS, Google Cloud, Azure and DigitalOcean, and the AI models you run through LiteLLM or vLLM.

![The Torqbit dashboard with demo data: a list of findings sorted by saving, next to an idle Azure SQL database with its evidence and the command that fixes it](docs/images/dashboard.png)

---

## Get started

### Step 1: Download Torqbit

Run the command for your operating system. It downloads Torqbit, verifies it and puts it on your `PATH`:

| Operating system                          | Command                                          |
| ----------------------------------------- | ------------------------------------------------ |
| macOS (Apple Silicon and Intel)           | `curl -fsSL https://get.torqbit.com \| sh`       |
| Linux (any distribution, x86-64 or ARM64) | `curl -fsSL https://get.torqbit.com \| sh`       |
| Windows 10 or 11 (in PowerShell)          | `irm https://get.torqbit.com/install.ps1 \| iex` |

These commands always install the latest full release (pre-releases are skipped). To pin a version, use `sh -s -- --version v0.2.1` on macOS and Linux, or set `$env:TORQBIT_VERSION = "v0.2.1"` before the PowerShell command.

Check that it works:

```bash
torqbit version
```

### Step 2: Connect your cloud and AI accounts

Torqbit reads its settings from a file called `quotas.yaml`. Make a folder for Torqbit and download the example file into it:

```bash
mkdir torqbit && cd torqbit
curl -fsSLO https://raw.githubusercontent.com/torqbit/torqbit/main/quotas.yaml
```

In PowerShell on Windows:

```powershell
mkdir torqbit; cd torqbit
Invoke-WebRequest https://raw.githubusercontent.com/torqbit/torqbit/main/quotas.yaml -OutFile quotas.yaml
```

Then sign in to each provider you use. Torqbit finds these sign-ins by itself, and read-only access is enough. Your keys stay in your environment, not in `quotas.yaml`:

| Provider     | Sign in with                                                                       | Then, in `quotas.yaml`                                                     |
| ------------ | ---------------------------------------------------------------------------------- | -------------------------------------------------------------------------- |
| AWS          | `aws configure` or `aws sso login`                                                 | under `audit.aws`, set `regions`, and `profile` if you don't use `default` |
| Google Cloud | `gcloud auth application-default login`                                            | under `audit.gcp`, list your `projects`                                    |
| Azure        | `az login`                                                                         | optional: under `audit.azure`, list the `subscriptions` to check           |
| DigitalOcean | a read-only API token: `export DIGITALOCEAN_TOKEN=dop_v1_...` (PowerShell: `$env:DIGITALOCEAN_TOKEN = "dop_v1_..."`)| nothing                                                                    |
| LiteLLM      | the key of a LiteLLM user with the read-only role `proxy_admin_viewer`, in `LITELLM_API_KEY` | uncomment `audit.litellm` and set its `url`                  |
| vLLM         | nothing: Torqbit reads each server's `/metrics`                                    | uncomment `audit.vllm` and list your servers under `endpoints`             |

Clouds you haven't signed in to are skipped, and LiteLLM and vLLM are read only once they are set in `quotas.yaml`. To check what Torqbit can reach, run a first audit from the same folder:

```bash
torqbit audit
```

The table at the top lists each provider as `ok`, or as `skipped` with the reason. The exact permissions are in [Configuring credentials](#configuring-credentials) and [Privacy and permissions](#privacy-and-permissions).

### Step 3: Open the dashboard

From the same folder, start Torqbit:

```bash
torqbit serve --data-dir ./data
```

Open **http://127.0.0.1:8081** and sign in. Torqbit creates the admin password on first start; read it with:

```bash
cat ./data/admin-password
```

The first scan starts straight away, and its findings appear within a few minutes. Leave Torqbit running: it scans again every 6 hours (`audit.interval` in `quotas.yaml`) and keeps the history in `./data`. Stop it with Ctrl+C.

To look around before connecting anything, start it with demo data instead:

```bash
torqbit serve --demo --data-dir ./demo-data
```

---

## More ways to install

### macOS and Linux installer

```bash
curl -fsSL https://get.torqbit.com | sh
```

The script:

1. Detects your OS and CPU (`darwin`/`linux`, `amd64`/`arm64`; on Apple Silicon it picks the native build even from a Rosetta terminal).
2. Downloads the latest release from [GitHub](https://github.com/torqbit/torqbit/releases) and verifies its SHA-256 checksum. It stops if the checksum doesn't match.
3. Installs `torqbit` into `/usr/local/bin`. If that folder isn't writable, it asks for your password once (sudo). Without sudo it installs into `~/.local/bin` instead and tells you how to add that to your `PATH`.

No `curl`? Use `wget -qO- https://get.torqbit.com | sh` (on Ubuntu, `curl` is `sudo apt install curl`).

To install into your own folder, or without sudo, put the option after `sh -s --`:

```bash
curl -fsSL https://get.torqbit.com | sh -s -- --dir "$HOME/bin"
curl -fsSL https://get.torqbit.com | sh -s -- --no-sudo
```

To read the script before running it:

```bash
curl -fsSL https://get.torqbit.com -o install-torqbit.sh
less install-torqbit.sh
sh install-torqbit.sh
```

### Windows installer

In **PowerShell** (no administrator rights needed):

```powershell
irm https://get.torqbit.com/install.ps1 | iex
```

This installs `torqbit.exe` into `%LOCALAPPDATA%\Programs\torqbit`, verifies the checksum and adds that folder to your user `PATH`. Open a new terminal afterwards so every window sees the new `PATH`.

To install into another folder, set it first:

```powershell
$env:TORQBIT_INSTALL_DIR = "C:\tools\torqbit"
irm https://get.torqbit.com/install.ps1 | iex
```

If PowerShell blocks scripts, run `Set-ExecutionPolicy -Scope CurrentUser RemoteSigned` once. With **WSL**, use the Linux command inside your Linux shell. In **Git Bash**, `curl -fsSL https://get.torqbit.com | sh` also works if `unzip` is installed.

### Manual download

The latest release is [v0.2.1](https://github.com/torqbit/torqbit/releases/tag/v0.2.1). Download the file for your system:

| OS      | CPU                                       | File                                                                                                                                   |
| ------- | ----------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------- |
| macOS   | Apple Silicon                             | [`torqbit_0.2.1_darwin_arm64.tar.gz`](https://github.com/torqbit/torqbit/releases/download/v0.2.1/torqbit_0.2.1_darwin_arm64.tar.gz) |
| macOS   | Intel                                     | [`torqbit_0.2.1_darwin_amd64.tar.gz`](https://github.com/torqbit/torqbit/releases/download/v0.2.1/torqbit_0.2.1_darwin_amd64.tar.gz) |
| Linux   | x86-64                                    | [`torqbit_0.2.1_linux_amd64.tar.gz`](https://github.com/torqbit/torqbit/releases/download/v0.2.1/torqbit_0.2.1_linux_amd64.tar.gz)   |
| Linux   | ARM64 (Graviton, Raspberry Pi 4/5 64-bit) | [`torqbit_0.2.1_linux_arm64.tar.gz`](https://github.com/torqbit/torqbit/releases/download/v0.2.1/torqbit_0.2.1_linux_arm64.tar.gz)   |
| Windows | x86-64                                    | [`torqbit_0.2.1_windows_amd64.zip`](https://github.com/torqbit/torqbit/releases/download/v0.2.1/torqbit_0.2.1_windows_amd64.zip)     |
| Windows | ARM64                                     | [`torqbit_0.2.1_windows_arm64.zip`](https://github.com/torqbit/torqbit/releases/download/v0.2.1/torqbit_0.2.1_windows_arm64.zip)     |
| all     | SHA-256 checksums                         | [`torqbit_0.2.1_checksums.txt`](https://github.com/torqbit/torqbit/releases/download/v0.2.1/torqbit_0.2.1_checksums.txt)             |

On Linux (x86-64), for example:

```bash
curl -fsSLO https://github.com/torqbit/torqbit/releases/download/v0.2.1/torqbit_0.2.1_linux_amd64.tar.gz
curl -fsSLO https://github.com/torqbit/torqbit/releases/download/v0.2.1/torqbit_0.2.1_checksums.txt
sha256sum --ignore-missing -c torqbit_0.2.1_checksums.txt   # macOS: shasum -a 256 --ignore-missing -c ...
tar -xzf torqbit_0.2.1_linux_amd64.tar.gz
sudo install -m 755 torqbit_0.2.1_linux_amd64/torqbit /usr/local/bin/torqbit
```

On macOS, if you downloaded the archive with a browser, Gatekeeper may block the unsigned binary. Allow it with `xattr -d com.apple.quarantine /usr/local/bin/torqbit`. Installs through `curl` aren't affected.

### With Go, or from source

```bash
go install github.com/torqbit/torqbit/cmd/torqbit@latest   # needs Go 1.27+
```

```bash
git clone git@github.com:torqbit/torqbit.git && cd torqbit && make build   # binary in ./bin; also needs Node.js 22.18+
```

`go install` and a plain `go build` include everything except the [web interface](#web-interface). Release binaries, the container image and `make build` include it.

### Update and uninstall

To update, run the same install command again. It replaces the binary in place.

| OS            | Uninstall                                                                                                                                                                                 |
| ------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| macOS / Linux | `sudo rm "$(command -v torqbit)"` (no `sudo` if it's in `~/.local/bin`)                                                                                                                   |
| Windows       | `Remove-Item -Recurse "$env:LOCALAPPDATA\Programs\torqbit"`, then remove that folder from your user `PATH` (Settings → System → About → Advanced system settings → Environment Variables) |

---

## Use it from the terminal

### A report in the terminal, with demo data

```bash
torqbit audit --demo --generate-patches
```

```text
Torqbit Cost Audit (demo data)
Potential savings: $6,016.78/month ($72,201.36/year) across 22 findings; affected spend $8,839.55/month

#   SEV   PROVIDER  CATEGORY           RESOURCE                                       CURRENT                  RECOMMENDED                SAVINGS/MO
1   HIGH  azure     database-downsize  rg-crm/sql-crm-prod/crm-archive (Azure SQL)    GeneralPurpose 8 vCores  serverless, auto-pause 1h  $1,472.85
2   HIGH  aws       database-downsize  orders-replica-analytics (postgres)            db.r5.2xlarge multi-az   db.r5.xlarge               $730.00
3   HIGH  azure     database-downsize  rg-orders/pg-orders-reporting (PostgreSQL 16)  Standard_D8ds_v5 HA      Standard_D4ds_v5 HA        $519.76
...
==> remediation.sh <==
#!/usr/bin/env bash
# Generated by torqbit audit. Review every command before running it.
# Commands marked DESTRUCTIVE delete resources; snapshots are taken first.
set -euo pipefail

# azure/sql/rg-crm/sql-crm-prod/crm-archive — saves $1,472.85/month
# Switch to the serverless compute model with auto-pause
az sql db update --subscription 8f3e2a71-... -g rg-crm -s sql-crm-prod -n crm-archive --compute-model Serverless --auto-pause-delay 60 ...
```

The demo data is produced by the same rules as live scans, so the math is real.

### A report of your own accounts

```bash
torqbit audit                       # auto-detects AWS, GCP, Azure and DigitalOcean credentials
torqbit audit --providers aws,litellm --output markdown --generate-patches > cost-report.md
torqbit audit --output json | jq '.findings[] | select(.severity=="high")'
torqbit audit --patch-dir ./fixes   # writes remediation.sh with every fix command
```

Providers without credentials are skipped, never fatal. Torqbit only reads; you review the commands and run them yourself.

---

## Run it in Kubernetes

You can run Torqbit inside a cluster with the Helm chart. It audits your clouds and AI deployments from there; it does not look at the cluster itself.

```bash
kubectl create namespace torqbit
kubectl -n torqbit create secret generic torqbit-secrets \
  --from-literal=DIGITALOCEAN_TOKEN=dop_v1_...   # only the credentials of the sources you use
helm install torqbit deploy/helm/torqbit -n torqbit -f my-values.yaml
```

The output shows how to open the web interface and read the admin password. To choose the password and keep the findings history when the pod is replaced:

```yaml
# my-values.yaml
ui:
  adminSecret: { name: torqbit-admin-password } # key "password", at least 12 characters
persistence:
  enabled: true
```

The chart creates a ServiceAccount without access to the Kubernetes API, a ConfigMap holding `quotas.yaml`, and a Deployment running `torqbit serve` as non-root with a read-only root filesystem. One Service exposes `:9090` (metrics), another `:8081` (web interface). An Ingress is available but off. Import [`deploy/grafana-dashboard.json`](deploy/grafana-dashboard.json) into Grafana.

**Upgrading from an earlier chart:**

- The web interface is now on, so `:9090/torqbit/v1/audit` is off. Set `ui.enabled=false` to go back.
- More than one replica needs `ui.enabled=false`.
- With `persistence.enabled=true`, the default size grew from 64Mi to 1Gi. If your storage class cannot expand volumes, set `persistence.size` to the size you have.
- The AI gateway is gone: the `:8080` port and `service.gatewayPort` were removed, and the readiness probe moved to `:9090/healthz`. Remove `config.proxy`, `config.upstreams` and `config.teams` from your values, or Torqbit refuses to start.
- Kubernetes, GitHub Actions and Trivy are no longer audited (chart 0.3.0). The ClusterRole and `rbac.create` are gone, and the pod no longer mounts a Kubernetes API token. `config.audit.kubernetes`, `config.audit.pricing`, `config.audit.github` and `config.audit.trivy` are ignored with a warning; delete them when convenient.

---

## Configuring credentials

### DigitalOcean (auditor)

Torqbit needs a DigitalOcean API token to audit Droplets, managed databases and volumes. It only makes read calls.

**1. Create a token.** In the DigitalOcean control panel, go to **API → Tokens → Generate New Token**.

- Select **Read** scope only. Torqbit never needs write access.
- If you use custom scopes, grant read access to account, Droplets, sizes, monitoring, databases and block storage.
- Copy the token (`dop_v1_...`). It is shown only once.

**2. Give the token to Torqbit.** Torqbit reads it from the first of these that is set:

| Source                                           | Example                                                          |
| ------------------------------------------------ | ---------------------------------------------------------------- |
| `audit.digitalocean.token` in `quotas.yaml`      | `token: ${DIGITALOCEAN_TOKEN}` (the default in the example file) |
| `DIGITALOCEAN_TOKEN` environment variable        | `export DIGITALOCEAN_TOKEN=dop_v1_...`                           |
| `DIGITALOCEAN_ACCESS_TOKEN` environment variable | the variable `doctl` users often already have set                |

Keep the token in the environment or a Kubernetes Secret, not as plain text in `quotas.yaml`.

**3. Run it locally.**

```bash
export DIGITALOCEAN_TOKEN=dop_v1_...
torqbit audit --providers do
```

The provider table should show `do  ok`. If it shows `skipped`, the note says why:

- `DIGITALOCEAN_TOKEN not set`: no token was found.
- `token rejected`: the token is wrong, expired or revoked.

**4. Run it in Kubernetes.** Add the token to the Secret the chart loads into the pod. No change to `values.yaml` is needed, because an empty `audit.digitalocean.token` falls back to the environment variable.

```bash
kubectl -n torqbit create secret generic torqbit-secrets \
  --from-literal=DIGITALOCEAN_TOKEN=dop_v1_... \
  --dry-run=client -o yaml | kubectl apply -f -
kubectl -n torqbit rollout restart deploy/torqbit
```

`kubectl apply` replaces the whole Secret. If it already holds other keys (other provider keys), pass them again with more `--from-literal` flags.

**Notes:**

- **Droplet CPU:** Droplet utilization comes from DigitalOcean Monitoring, so the metrics agent must be installed on each Droplet. Droplets without it are skipped.
- **Managed databases:** utilization is read from each cluster's metrics endpoint on port 9273. Torqbit must be able to reach that endpoint over the network (for example, by running in the same VPC). If it can't, database findings are skipped and the run is not affected.
- **DOKS nodes:** Droplets tagged `k8s` are skipped, because their node pool sizes them.

### Azure (auditor)

Torqbit audits these Azure resources with read-only access:

| Resource                                                           | Flagged when                              |
| ------------------------------------------------------------------ | ----------------------------------------- |
| Virtual Machines (running; scale-set and AKS-managed VMs excluded) | average `Percentage CPU` < 5% over 7 days |
| Azure Database for PostgreSQL and MySQL Flexible Server            | CPU < 10%, or no active connections       |
| Azure SQL Database (provisioned vCore)                             | CPU < 10%, or no successful connections   |
| Managed disks                                                      | state `Unattached`                        |
| Blob containers of storage accounts                                | listed only, no rule yet                  |

The Storage page also shows every blob container with its access level, its last change and the blob data of its storage account. Torqbit reads containers through Azure Resource Manager and never reads the blobs. Premium file share accounts (`FileStorage`) have no blob containers and are skipped.

**1. Create a read-only identity.** The built-in **Reader** role is enough. It includes reading Azure Monitor metrics.

```bash
az ad sp create-for-rbac --name torqbit-auditor --role Reader \
  --scopes /subscriptions/<subscription-id>
```

The output contains `appId`, `password` and `tenant`. To cover several subscriptions, add more `--scopes`, or assign Reader on a management group.

**2. Give the credentials to Torqbit.** Torqbit uses the standard Azure SDK credential chain. Nothing goes in `quotas.yaml`, and the first method that works is used:

| Method                               | Set                                                                   | Typical use       |
| ------------------------------------ | --------------------------------------------------------------------- | ----------------- |
| Service principal with a secret      | `AZURE_TENANT_ID`, `AZURE_CLIENT_ID`, `AZURE_CLIENT_SECRET`           | any cluster or CI |
| Service principal with a certificate | `AZURE_TENANT_ID`, `AZURE_CLIENT_ID`, `AZURE_CLIENT_CERTIFICATE_PATH` | any cluster or CI |
| AKS Workload Identity                | injected by AKS (see step 5)                                          | AKS, no secrets   |
| Managed identity                     | nothing; pass `--providers azure`                                     | Azure VMs         |
| Azure CLI login                      | `az login`                                                            | your laptop       |

Auto-detection covers every method except managed identity. Probing for a managed identity would stall for seconds off Azure, so on an Azure VM name the provider with `--providers azure`.

**3. Choose subscriptions.** Torqbit uses the first of these that is set:

1. `audit.azure.subscriptions` in `quotas.yaml`
2. `AZURE_SUBSCRIPTION_ID`
3. every enabled subscription the identity can read

**4. Run it locally.**

```bash
az login
torqbit audit --providers azure
```

The provider table should show `azure  ok`. If it shows something else:

| Status / message                                          | Fix                                                                      |
| --------------------------------------------------------- | ------------------------------------------------------------------------ |
| `skipped` with `no Azure credentials found`               | set one of the methods from step 2                                       |
| `skipped` with `provider credentials not configured: ...` | the credential could not get a token; check tenant, client ID and secret |
| `error` with `AuthorizationFailed`                        | the identity lacks Reader on that subscription                           |
| `error` with `no enabled subscriptions`                   | assign Reader, or set `audit.azure.subscriptions`                        |

**Why wasn't a VM flagged?** Every audit logs a one-line summary per subscription, with how many VMs were flagged and how many were skipped for each reason. To see the reason for each VM, add `--log-level debug`:

```bash
torqbit audit --providers azure --log-level debug 2>&1 | grep "azure vm"
```

| Reason in the log                                                                         | Meaning                                                                                      |
| ----------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------- |
| `not running: compute is not billed`                                                      | the VM is stopped or deallocated (`power_state` says which)                                  |
| `average CPU at or above vm_idle_cpu_percent`                                             | the 7-day average is 5% or more; raise `audit.vm_idle_cpu_percent` to flag busier VMs        |
| `busy hours: 95th-percentile hour is 30% CPU or more, or the busiest hour is 50% or more` | the average is low, but the VM has sustained busy hours that a smaller size could not absorb |
| `already the smallest size Torqbit recommends in its series`                              | 2 vCPUs, or 1 vCPU for original B-series sizes such as `B1ms`                                |
| `vCPU count is not a power of two, so there is no size with half the vCPUs`               | sizes such as `D48s_v5` or `E20s_v5`                                                         |
| `size name not recognised or not priced`                                                  | GPU, HPC, A-series and constrained-vCPU sizes                                                |
| `not enough CPU history` or `created less than 7 days ago`                                | Azure Monitor has under half the hourly data points for the window                           |
| `scale set member`, `AKS node`, `tagged torqbit-ignore=true`                              | excluded on purpose                                                                          |

**5. Run it in Kubernetes.** You can use a service principal secret or AKS Workload Identity.

_With a service principal_, add its values to the Secret the chart loads:

```bash
kubectl -n torqbit create secret generic torqbit-secrets \
  --from-literal=AZURE_TENANT_ID=<tenant> \
  --from-literal=AZURE_CLIENT_ID=<appId> \
  --from-literal=AZURE_CLIENT_SECRET=<password> \
  --from-literal=AZURE_SUBSCRIPTION_ID=<subscription-id> \
  --dry-run=client -o yaml | kubectl apply -f -
kubectl -n torqbit rollout restart deploy/torqbit
```

`kubectl apply` replaces the whole Secret. If it already holds other keys, pass them again with more `--from-literal` flags.

_With AKS Workload Identity_ (no secret to rotate):

```bash
RG=<aks-resource-group>; AKS=<aks-cluster>; SUB=<subscription-id>
az aks update -g $RG -n $AKS --enable-oidc-issuer --enable-workload-identity
az identity create -g $RG -n torqbit-auditor
CLIENT_ID=$(az identity show -g $RG -n torqbit-auditor --query clientId -o tsv)
az role assignment create --assignee "$CLIENT_ID" --role Reader --scope /subscriptions/$SUB
az identity federated-credential create -g $RG --identity-name torqbit-auditor --name torqbit \
  --issuer "$(az aks show -g $RG -n $AKS --query oidcIssuerProfile.issuerUrl -o tsv)" \
  --subject system:serviceaccount:torqbit:torqbit --audience api://AzureADTokenExchange
```

```yaml
# my-values.yaml
serviceAccount:
  annotations:
    azure.workload.identity/client-id: <CLIENT_ID>
podLabels:
  azure.workload.identity/use: "true"
env:
  - name: AZURE_SUBSCRIPTION_ID
    value: <subscription-id>
```

The `--subject` must match the namespace and service account name. With release name `torqbit` in namespace `torqbit`, both are `torqbit`.

**Notes:**

- **Excluding resources:** tag a resource `torqbit-ignore=true` to skip it.
- **AKS nodes:** they belong to scale sets that their node pool sizes, so they are skipped.
- **Peaks:** VMs are sized from hourly CPU averages, not Azure's per-hour "Maximum" (the busiest minute); see [How the audit decides](#how-the-audit-decides). The busiest minute still appears as `cpu_busiest_minute_pct` in debug logs.
- **VM sizes:** current sizes step down within their series by halving the vCPUs (`D8s_v5` → `D4s_v5`). Older Dv2/DSv2 sizes, whose numbers aren't vCPU counts, follow their own chains (`DS12_v2` → `DS11_v2`, `D4_v2` → `D3_v2`). B-series v2 sizes (`B2als_v2`, `B4as_v2` ...) stop at 2 vCPUs, because only the original B-series has 1-vCPU sizes. Moves to a different series are not suggested, because Torqbit does not check memory use.
- **Prices:** estimates are East US pay-as-you-go list prices.
  - VM prices are Linux, so savings on Windows VMs are understated.
  - Reservations, savings plans and Azure Hybrid Benefit are not detected.
  - Database figures count compute only, not storage.
- **Skipped SQL databases:** serverless databases (already pay-per-use), DTU tiers and elastic pool members.
- **Read-only:** the scanner only sends GET requests. Every change comes as an `az` command in `remediation.sh`:
  - `az vm resize`
  - `az postgres|mysql flexible-server update/stop`
  - `az sql db update`
  - `az snapshot create` + `az disk delete`
- **Stopped flexible servers restart automatically:** Azure restarts them after 7 days (PostgreSQL) or 30 days (MySQL). The finding says so, so delete the server instead if it's no longer needed.

---

## How the audit decides

| Resource                                                                  | Signal                                                                                    | Recommendation                                                                                                                                                                                             |
| ------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| EC2 / Compute Engine / Azure VMs / Droplets                               | average CPU < 5% over 7 days (CloudWatch, Cloud Monitoring, Azure Monitor, DO Monitoring) | one size smaller if the 95th-percentile hour is under 30% CPU and the busiest hour under 50%; two sizes if the average is also under 2%, the 95th-percentile hour under 15% and the busiest hour under 25% |
| RDS / Cloud SQL / Azure flexible servers and SQL Database / DO Managed DB | average CPU < 10% and busiest hour < 40%, or zero connections                             | one tier smaller; zero connections → delete with final snapshot (RDS), stop (Cloud SQL, Azure flexible servers) or serverless with auto-pause (Azure SQL)                                                  |
| EBS / Persistent Disk / Azure managed disks / DO Volumes                  | not attached                                                                              | snapshot, then delete                                                                                                                                                                                      |

The Storage page lists every volume of every cloud, attached or not, with its size and price. Only unattached volumes become findings, and volumes tagged to be ignored are listed but never flagged.

**Peaks come from hourly averages.** The per-hour "Maximum" that every cloud reports is the busiest single minute (or 5 minutes), and almost every VM briefly reaches 90–100% during boots, patching or cron jobs. Sizing on it would rule out nearly every VM, so it appears in findings and debug logs as the busiest sample but never blocks a recommendation. A VM needs at least half the lookback window (84 hourly points over 7 days) to be judged. `--log-level debug` logs the reason for each VM that was not flagged, on every cloud.

Monthly cost uses 730 hours and built-in on-demand list prices (us-east-1 / us-central1 / East US / DigitalOcean list), so discounts and reservations are not reflected.

Skip any cloud resource with the tag/label `torqbit.io/ignore=true` (AWS) or `torqbit-ignore=true` (GCP, Azure, DigitalOcean).

Kubernetes nodes in the clouds (EKS, GKE, AKS and DOKS machines) are not judged, because their node pool decides their size.

### AI deployments: LiteLLM and vLLM

The [integrations reference](docs/integrations.md) lists the access that every source needs.

These sources are read only when you add them to `quotas.yaml`:

```yaml
audit:
  litellm:
    url: http://litellm:4000
    api_key: ${LITELLM_API_KEY} # key of a user with the role proxy_admin_viewer
  vllm:
    endpoints: [http://vllm:8000]
```

- **LiteLLM**: keys, budgets, spend and token counts of the last 30 days. Prompts are not read. Coding agents are recognised by the User-Agent tags that LiteLLM records.
- **vLLM**: the counters on `/metrics`, which start at zero when the server restarts.

Known limits of the estimates: LiteLLM reports how much of a prompt was cached, not whether prompts repeat. `AI-01` therefore assumes that half of the uncached part repeats and that caching halves its price. Change `repeated_share_pct` and `cached_discount_pct` in the rule if you know better.

### Changing the rules

The [rules reference](docs/rules.md) lists every rule with its parameters.

Each check is a YAML file in [`rules/`](rules), with its thresholds, the savings estimate and the fix commands. To change one, put a file with the same `id` and only the fields you want to change in a directory, and set `server.rules_dir` in `quotas.yaml`:

```yaml
# my-rules/vm.yaml
id: CLOUD-01
trigger:
  params:
    avg_cpu_below_pct: 8
```

```yaml
# my-rules/ai.yaml
id: AI-01
enabled: false
```

| Rule       | Finds                                                       |
| ---------- | ----------------------------------------------------------- |
| `CLOUD-01` | Idle virtual machines                                       |
| `CLOUD-02` | Orphaned storage volumes                                    |
| `CLOUD-03` | Idle databases                                              |
| `AI-01`    | Long prompts that do not use a prompt cache (LiteLLM, vLLM) |
| `AI-03`    | Shared LiteLLM keys without a budget                        |
| `AI-04`    | LiteLLM keys with unusually high coding-agent spend         |

Values set under `audit:` in `quotas.yaml` (such as `vm_idle_cpu_percent`) win over these files, and Torqbit logs a warning when they differ. The example `quotas.yaml` sets them, so remove the line there if you want the rule file to decide. Mistakes such as an unknown parameter stop Torqbit at startup. Fix commands are templates: treat the directory as trusted, because people copy those commands into a shell.

### Keeping a history of findings

By default, nothing is stored. With `--data-dir <directory>` (or `TORQBIT_DATA_DIR`, or `server.data_dir`), `audit` and `serve` also record findings in an SQLite database, `torqbit.db`:

- Scanning again updates a finding instead of adding a new one.
- A finding is resolved when the scan shows the problem is gone. If a scan fails, or covers only some regions or providers, the rest is left as it was.
- Daily metric values are kept for 30 days.
- The database holds resource names, tags and costs, but no credentials. Only the user running Torqbit can read it. Use a local disk and one Torqbit replica.
- `--demo` uses a separate file, `torqbit-demo.db`.

[Data directory and sign-in](docs/data-and-auth.md) has the details, including backups.

### Web interface

`torqbit serve` with a data directory also opens a web interface on `127.0.0.1:8081` (`--listen` or `server.listen`):

```bash
torqbit serve --demo --data-dir ./data   # then open http://127.0.0.1:8081
cat ./data/admin-password                 # the admin password, generated on first start
```

Sign in with the admin password. Torqbit takes it from, in this order:

1. `TORQBIT_ADMIN_PASSWORD`, if you set it.
2. The file named by `TORQBIT_ADMIN_PASSWORD_FILE` or `server.admin_password_file`, such as a mounted Secret.
3. Otherwise, the password Torqbit generated on first start in `<data directory>/admin-password`. The startup log gives this path but never the password.

On Kubernetes, `helm install` prints the `kubectl` command that reads the password from the chart's Secret. See [Signing in](#api) and [`docs/data-and-auth.md`](docs/data-and-auth.md#the-admin-password).

- **Inbox** lists the findings with their evidence and the command that fixes them. You can copy the fix, snooze a finding for 7 days or mute it. Torqbit never runs a fix.
- **Resource pages** show virtual machines, storage, databases, and AI models and keys with their cost, usage and findings.
- **Integrations** shows which sources are connected and the read-only access each one needs. For AWS, Google Cloud and Azure, a form writes the settings and commands for you to copy.
- **Rules** turns rules on and off, and **API tokens** manages access for scripts.

The interface is part of the binary and loads nothing from other servers. In a container, or to reach it from other machines, listen on all interfaces:

```bash
torqbit serve --demo --data-dir ./data --listen 0.0.0.0:8081
```

With Docker, publish the port on the host's loopback only, `docker run -p 127.0.0.1:8081:8081 ...`, unless other machines should reach it. Torqbit speaks plain HTTP, so put a TLS proxy in front of it for access over a network.

### API

The same address serves the API that the web interface uses, under `/api/v1`. It is described in [`api/openapi.yaml`](api/openapi.yaml).

**Signing in.** There is one admin account. Its password comes from `TORQBIT_ADMIN_PASSWORD` or the file in `TORQBIT_ADMIN_PASSWORD_FILE` (or `server.admin_password_file`), and needs at least 12 characters. If neither is set, Torqbit generates one in `<data directory>/admin-password` and logs only that path. Changing the password signs everyone out. After 10 failed attempts, a client has to wait up to 15 minutes; behind a proxy, all clients count as one.

**Scripts** use an API token, which a signed-in admin creates with `POST /api/v1/tokens`. The token is shown once, can do everything the admin can except manage tokens, and works until it is deleted, even if the password changes:

```bash
curl -H "Authorization: Bearer $TORQBIT_TOKEN" http://127.0.0.1:8081/api/v1/findings
```

- Torqbit speaks plain HTTP. To reach the interface or the API from other machines, put a proxy with TLS in front of it and have it set `X-Forwarded-Proto`.
- While the API is on, `GET :9090/torqbit/v1/audit` is off, because it has no login. `/metrics` and `/healthz` stay.
- Turning a rule off through the API resolves its findings. The choice is kept in the data directory, wins over rule files and also applies to `torqbit audit` with the same data directory.

### `torqbit audit` flags

| Flag                 | Default                        |                                                                                                                                                                             |
| -------------------- | ------------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `--demo`             | false                          | Use the built-in multi-cloud dataset                                                                                                                                        |
| `--providers`        | auto-detect                    | `aws,gcp,azure,do,litellm,vllm`. Explicit providers are scanned even when no credentials are detected (e.g. EC2 instance profiles, Azure managed identity) |
| `--output`           | `table`                        | `table`, `json` or `markdown`                                                                                                                                               |
| `--generate-patches` | false                          | A `remediation.sh` with every fix command                                                                                                                                   |
| `--patch-dir`        |                                | Also write `remediation.sh` to this directory                                                                                                                               |
| `--min-savings`      | 1                              | Hide findings below this USD/month. Findings of AI-01, AI-03 and AI-04 are always shown, because some are risks without a saving                                     |
| `--data-dir`         | off                            | Also store findings in this directory (see [Keeping a history of findings](#keeping-a-history-of-findings))                                                                 |
| `--fail-above`       | 0 (off)                        | Exit with code 3 when total savings exceed this, for CI gates                                                                                                               |
| `--timeout`          | 5m                             | Per-provider timeout                                                                                                                                                        |

---

## Metrics

`GET :9090/metrics` (Prometheus) and `GET :9090/torqbit/v1/audit` (latest audit as JSON; off when the [API](#api) is on).

| Metric                                                                                 | Labels                       |
| -------------------------------------------------------------------------------------- | ---------------------------- |
| `torqbit_audit_monthly_waste_usd`                                                      | provider, category           |
| `torqbit_audit_findings`                                                               | provider, category, severity |
| `torqbit_audit_total_monthly_waste_usd`, `_last_run_timestamp_seconds`, `_provider_up` |                              |
| `torqbit_findings_open`                                                                | rule, severity               |
| `torqbit_estimated_savings_monthly`                                                    |                              |

The last two count what still needs attention: with a data directory, snoozed and muted findings are left out at once. The `torqbit_audit_*` metrics describe the last scan and always include them. A rule without open findings has no `torqbit_findings_open` series.

---

## Privacy and permissions

- **Nothing leaves your network by default.** Torqbit Cloud shipping is off unless both `TORQBIT_CLOUD_URL` and `TORQBIT_CLOUD_TOKEN` are set.
- **When shipping is on**, the payload contains only audit **totals** by provider and category. Never API keys, resource IDs or names. HTTPS is required.
- **The web interface needs a sign-in** and has no anonymous mode. Findings stay in your [data directory](docs/data-and-auth.md), which never holds credentials.
- **Logs** contain resource names and audit results. Never credentials.
- **Read-only credentials are enough:**
  - AWS: `ec2:DescribeInstances`, `ec2:DescribeVolumes`, `ec2:DescribeRegions`, `rds:DescribeDBInstances`, `cloudwatch:GetMetricData`, `sts:GetCallerIdentity` (or the managed `ReadOnlyAccess` policy). Use IRSA or EKS Pod Identity in-cluster.
  - GCP: `roles/compute.viewer`, `roles/cloudsql.viewer`, `roles/monitoring.viewer`. Use Workload Identity on GKE.
  - Azure: the built-in **Reader** role on each subscription (see [Azure (auditor)](#azure-auditor)). Use Workload Identity on AKS.
  - DigitalOcean: a read-only API token in `DIGITALOCEAN_TOKEN`. Database utilization is read from each cluster's metrics endpoint, which must be reachable from Torqbit.
  - LiteLLM: a key of a user with the role `proxy_admin_viewer`. vLLM needs no credentials.

---

## Open source vs Torqbit Cloud

|                                                                  | Torqbit OSS (this repo) |              Torqbit Cloud               |
| ---------------------------------------------------------------- | :---------------------: | :--------------------------------------: |
| AWS + GCP + Azure + DigitalOcean waste audit                     |           ✅            |                    ✅                    |
| CLI remediation scripts                                          |           ✅            |                    ✅                    |
| LiteLLM and vLLM as AI sources                                   |           ✅            |                    ✅                    |
| Web interface and API with one admin account, 30 days of history |           ✅            |                    ✅                    |
| Prometheus metrics and Grafana dashboard                         |           ✅            |                    ✅                    |
| Runs fully air-gapped                                            |           ✅            | agent ✅, dashboard needs outbound HTTPS |
| Multi-account rollup                                             |            —            |                    ✅                    |
| Historical savings and spend trends beyond Prometheus retention  |            —            |                    ✅                    |
| Budget alerts to Slack / email / PagerDuty                       |            —            |                    ✅                    |
| Chargeback / showback reports per team                           |            —            |                    ✅                    |
| SSO, RBAC, audit log                                             |            —            |                    ✅                    |
| Data sent off your network                                       |          none           |        anonymized aggregates only        |

---

## Architecture

```text
cmd/torqbit/main.go          CLI: audit, serve, license, version
internal/config              quotas.yaml loader: ${ENV} expansion, TORQBIT_* overrides, strict validation
rules                        audit rules as YAML: thresholds, savings estimate, fix templates
internal/rules               rule loader, user rules directory
internal/audit               collectors for clouds and AI deployments, rules engine, concurrent runner,
                             demo dataset, table/markdown/JSON renderers, remediation script
internal/store               SQLite findings history (only with a data directory)
api                          OpenAPI specification
internal/api                 API server (types and routes generated by make generate), serves web/
web                          web interface (React), embedded with -tags ui
internal/auth                admin login, sessions and API tokens
internal/ext                 extension points with open-source defaults
internal/license             offline verification of enterprise licenses
ee                           reserved for enterprise code, own license, only built with -tags ee
internal/pricing             LLM price table with longest-prefix model matching
internal/telemetry           Prometheus collectors, batched gzip uploader to Torqbit Cloud
deploy/helm/torqbit          Helm chart, tested by deploy/helm/chart_test.go
deploy/grafana-dashboard.json
docs                         rules, integrations, data directory and sign-in
```

Every collector implements:

```go
type Collector interface {
    Name() Provider
    Detect() (ok bool, reason string)                  // cheap credential check, no network
    Discover(ctx context.Context) (*Inventory, error)  // list resources
    Metrics(ctx context.Context, rs []*Resource) error // measure them
}
```

Collectors only read. The engine then evaluates the rules. `audit.Run` runs providers concurrently, isolates failures and panics, keeps partial results and reports a status per provider.

Collectors are tested against fixtures in `internal/audit/testdata`. `go test ./internal/audit ./cmd/torqbit -update` rewrites the expected output; review that diff, because it is what users will see.

## Development

```bash
make test         # go test -race ./...
make lint         # golangci-lint if present, otherwise go vet + gofmt check
make demo         # audit --demo --generate-patches
make build        # static binary for this machine in ./bin (CGO_ENABLED=0)
make ui           # only the web interface, into ./web/dist
make test-ui      # its tests
make dist         # macOS, Linux and Windows archives + checksums in ./dist
make site         # the get.torqbit.com files in ./_site
make docker-build # distroless/static image
make docker-check # build it and run it as the Helm chart would
make helm-lint    # lint and test the Helm chart; needs helm, but no cluster
```

Requires Go 1.27+. The web interface also requires Node.js 22.18+; running Torqbit does not.

To work on the web interface, start the server with demo data from the repository root:

```bash
go run ./cmd/torqbit serve --demo --data-dir ./data --config /dev/null
```

`--config /dev/null` skips the sample `quotas.yaml`, so no credentials are needed. Then start the interface in a second terminal and open the address it prints:

```bash
cd web
npm ci --include=dev   # the first time
npm run dev
```

The interface uses Tailwind CSS and shadcn components in the style of Clerk's Mosaic theme: the tokens are in `web/src/styles.css`, the components in `web/src/components/ui`.

It reloads on changes and passes API requests to port 8081. The admin password is in `data/admin-password`, unless you set `TORQBIT_ADMIN_PASSWORD`.

### Publishing a release

The installers always fetch the newest [GitHub release](https://github.com/torqbit/torqbit/releases). Until one is published, they stop with "could not find a release of torqbit/torqbit". Anonymous downloads also need the repository to be **public**, because GitHub doesn't serve a private repository's release files without a token.

Releases are built and published by the [Release workflow](.github/workflows/release.yml). Start it in either of two ways:

```bash
# 1. Push a version tag
git tag v1.2.0
git push origin v1.2.0
```

2. Or, on GitHub, open **Actions → Release → Run workflow**. Pick the branch, enter the version (`v1.2.0`), and optionally a commit and the pre-release box. The workflow creates the tag for you.

The workflow runs these jobs, and nothing is published unless all the others pass:

| Job             | What it does                                                                                                                                                                                                                                                                                                                                        |
| --------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Test            | checks the version format (`v1.2.0`, or `v1.2.0-rc.1` for a pre-release), then runs `go vet`, the gofmt check and `go test -race`                                                                                                                                                                                                                   |
| Build           | runs `scripts/build.sh` to cross-compile six static binaries (macOS, Linux and Windows, each amd64 and arm64), archive them with `README.md` and `quotas.yaml`, and write `torqbit_<version>_checksums.txt`                                                                                                                                         |
| Smoke test      | on real Linux, macOS (Apple Silicon) and Windows runners, installs its own build through `install.sh` (piped into `sh`) or `install.ps1` (Windows PowerShell 5.1), then runs `torqbit version` and the demo audit. The Linux ARM64 runner is used only when the repository is public, because GitHub provides it free only for public repositories. |
| Container image | builds the image for amd64 and arm64 and runs the amd64 one with the restrictions of the Helm chart (`scripts/check-image.sh`)                                                                                                                                                                                                                      |
| Publish         | pushes that image to `ghcr.io/torqbit/torqbit:1.2.0` (without the `v`), then creates the GitHub release with all seven files, install instructions and auto-generated release notes. `latest` follows the release that GitHub marks as latest. Versions containing `-` (such as `v1.2.0-rc.1`) are marked as pre-releases.                          |

**Helm chart:** it installs the image of its `appVersion`. Set that in `deploy/helm/torqbit/Chart.yaml` before you release; the workflow warns if it differs.

**After the first release**, make the image public once, or clusters need a pull secret: open the package on GitHub, then **Package settings → Change visibility**.

Re-running a version that is already released fails on purpose. Delete the release first (`gh release delete v1.2.0 --cleanup-tag`), or use a new version.

The workflow checks out code with `git clone` instead of `actions/checkout`, because `actions/checkout` can't handle repositories that use SHA-256 commit hashes, as this one does.

To build or release from your own machine instead:

```bash
make dist                       # build the archives into ./dist only
make release VERSION=v1.2.0     # build and publish with the GitHub CLI (gh auth login first); needs a clean working tree
make docker-push VERSION=v1.2.0 # build and push the container image (docker login ghcr.io first)
```

`TARGETS="linux/amd64 darwin/arm64" scripts/build.sh v1.2.0` limits the platforms.

### Hosting the installer on get.torqbit.com

`curl -fsSL https://get.torqbit.com | sh` downloads whatever is served at the root of the domain, so the root must serve `scripts/install.sh`. `make site` builds the whole site in `./_site`:

| File                 | Serves                                                                              |
| -------------------- | ----------------------------------------------------------------------------------- |
| `index.html`         | a copy of `install.sh`, so hosts that serve `index.html` at `/` hand out the script |
| `install.sh`         | the macOS / Linux installer                                                         |
| `install.ps1`        | the Windows installer                                                               |
| `CNAME`, `.nojekyll` | GitHub Pages settings                                                               |

The site only holds the scripts. They always download binaries from GitHub releases, so you don't need to redeploy the site for a new release, only when the scripts change.

**With GitHub Pages:**

1. Create a repository such as `torqbit/get` and push the contents of `_site` to it.
2. Turn on Pages for it (Settings → Pages → deploy from branch `main`, folder `/`).
3. In DNS, add a `CNAME` record: `get` → `torqbit.github.io`.
4. In Settings → Pages, set the custom domain to `get.torqbit.com` and tick **Enforce HTTPS**.

**Any other static host** (Cloudflare Pages, Netlify, S3 + CloudFront, nginx) works too. Upload `_site` and make sure `/` returns the script. The `Content-Type` doesn't matter to `curl | sh`, but HTTPS is required.

To serve the installer from a different domain, build the site with `make site GET_DOMAIN=get.example.com`. Then replace `get.torqbit.com` in the `scripts/install.*` comments and in this README.

Check the hosted copy:

```bash
curl -fsSL https://get.torqbit.com | head -3          # should print "#!/bin/sh"
curl -fsSL https://get.torqbit.com | sh -s -- --help
```

## Known limitations

- The web interface has one admin account and runs in one replica. It speaks plain HTTP, so put a TLS proxy in front of it.
- `AI-01` cannot tell whether prompts really repeat; its saving is an assumption.

- Azure credential auto-detection does not probe managed identity; on Azure VMs pass `--providers azure`. Azure SQL Database is audited only for provisioned vCore databases.

- Built-in cloud prices are on-demand list prices for one region per cloud; reserved, spot and negotiated discounts are not detected.
- AWS credential auto-detection does not probe EC2 instance metadata (that would stall for seconds off-EC2). On nodes that rely only on an instance profile, pass `--providers aws`.
- DigitalOcean Droplets can only be resized down in place if they were last resized as "CPU and RAM only". Otherwise Torqbit recommends snapshot-and-recreate instead of emitting a resize command.
- DigitalOcean managed database usage is a point-in-time sample on each audit; `serve` accumulates the peak over the lookback window.

## License

Apache License 2.0, see [LICENSE](LICENSE). It does not cover an `ee/` directory at the root of the repository, which has its own terms.

There are no enterprise features yet, and everything in this README works without a license. `torqbit license status` shows the state of an enterprise license if `TORQBIT_LICENSE_FILE` or `server.license_file` names one. Licenses are checked offline.
