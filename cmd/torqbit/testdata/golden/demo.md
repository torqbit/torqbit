# Torqbit Cost Audit (demo data)

_Generated TIME_

**Potential savings: $11,836.36/month ($142,036.32/year)** across 33 findings.

## Savings by category

| Category | Savings / month |
|---|---:|
| ai-model-downgrade | $3,718.22 |
| database-downsize | $3,681.81 |
| node-consolidation | $548.16 |
| orphaned-volume | $843.57 |
| pod-rightsizing | $1,553.20 |
| vm-downsize | $1,491.40 |

## Providers

| Provider | Status | Findings | Savings / month | Note |
|---|---|---:|---:|---|
| k8s | ok | 9 | $2,101.36 |  |
| aws | ok | 8 | $1,883.39 |  |
| gcp | ok | 4 | $873.07 |  |
| azure | ok | 7 | $2,982.32 |  |
| do | ok | 3 | $278.00 |  |
| ai | ok | 2 | $3,718.22 |  |

## Findings

| # | Severity | Provider | Resource | Current | Recommended | Utilization | Savings / month |
|---:|---|---|---|---|---|---|---:|
| 1 | high | ai | `team support-triage -> gpt-4o` | gpt-4o | gpt-4o-mini | 412000 req, avg 60 completion tok | $3,358.09 |
| 2 | high | azure | `rg-crm/sql-crm-prod/crm-archive (Azure SQL)` | GeneralPurpose 8 vCores | serverless, auto-pause 1h | cpu avg 0.4%, new conns 0 (7d) | $1,472.85 |
| 3 | high | aws | `orders-replica-analytics (postgres)` | db.r5.2xlarge multi-az | db.r5.xlarge | cpu avg 4.1%, max conns 34 (7d) | $730.00 |
| 4 | high | azure | `rg-orders/pg-orders-reporting (PostgreSQL 16)` | Standard_D8ds_v5 HA | Standard_D4ds_v5 HA | cpu avg 3.8%, max conns 22 (7d) | $519.76 |
| 5 | medium | k8s | `data/deployment/etl-worker [worker]` | cpu 2, mem 8Gi | cpu 190m, mem 1516Mi | cpu 8% / mem 15% peak | $495.46 |
| 6 | medium | gcp | `metrics-pg (POSTGRES_15)` | db-custom-8-30720 HA | db-custom-4-15360 | cpu avg 5.2%, max conns 12 (7d) | $394.49 |
| 7 | medium | aws | `legacy-jenkins` | c5.4xlarge | c5.xlarge | cpu avg 1.3% / p95 hour 4.6% / busiest hour 8.9% (7d) | $372.30 |
| 8 | medium | ai | `team search -> gpt-4.1` | gpt-4.1 | gpt-4.1-mini | 96000 req, avg 55 completion tok | $360.13 |
| 9 | medium | k8s | `payments/statefulset/ledger [postgres]` | cpu 4, mem 16Gi | cpu 775m, mem 6500Mi | cpu 16% / mem 32% peak | $312.82 |
| 10 | medium | aws | `pg-migration-scratch` | io1 200GiB, unattached | snapshot and delete | unattached, 61d old | $285.00 |
| 11 | medium | gcp | `airflow-scheduler-1` | n2-standard-16 | n2-standard-8 | cpu avg 3.1% / p95 hour 14.2% / busiest hour 21.7% (7d) | $283.58 |
| 12 | medium | azure | `rg-analytics/vm-powerbi-gateway` | Standard_D16s_v5 | Standard_D8s_v5 | cpu avg 2.2% / p95 hour 8.4% / busiest hour 14.1% (7d) | $280.32 |
| 13 | medium | k8s | `shop/deployment/checkout-api [api]` | cpu 2, mem 4Gi | cpu 390m, mem 1116Mi | cpu 16% / mem 22% peak | $276.92 |
| 14 | medium | azure | `rg-legacy/vm-build-agent-03` | Standard_E8s_v5 | Standard_E2s_v5 | cpu avg 1.1% / p95 hour 3.9% / busiest hour 9.6% (7d) | $275.94 |
| 15 | medium | k8s | `ip-10-0-2-55.ec2.internal` | m6i.2xlarge (7910m cpu, 30310Mi mem) | drain and remove | requests cpu 14% / mem 13%, usage cpu 3% / mem 7% | $274.08 |
| 16 | medium | k8s | `ip-10-0-3-09.ec2.internal` | m6i.2xlarge (7910m cpu, 30310Mi mem) | drain and remove | requests cpu 11% / mem 9%, usage cpu 2% / mem 5% | $274.08 |
| 17 | medium | azure | `rg-wordpress/mysql-wp-staging (MySQL)` | Standard_D4ds_v4 | stop server | cpu avg 0.9%, max conns 0 (7d) | $259.88 |
| 18 | medium | k8s | `ml/deployment/embedding-svc [server]` | cpu 4, mem 16Gi | cpu 1080m, mem 7320Mi | cpu 22% / mem 36% peak | $189.52 |
| 19 | medium | do | `sessions-db (pg)` | db-s-4vcpu-8gb x3 | db-s-2vcpu-4gb x3 | cpu max 4.3%, conns max 9 (peak over 28 samples / 7d) | $180.00 |
| 20 | medium | gcp | `spark-shuffle-ssd-3` | pd-ssd 1000GB, unattached | snapshot and delete | detached since 2026-09-14 | $170.00 |
| 21 | medium | k8s | `monitoring/daemonset/fluent-bit [fluent-bit]` | cpu 500m, mem 1Gi | cpu 50m, mem 148Mi | cpu 8% / mem 12% peak | $156.36 |
| 22 | medium | aws | `reporting-batch` | m5.2xlarge | m5.xlarge | cpu avg 2.4% / p95 hour 9.8% / busiest hour 13.5% (7d) | $140.16 |
| 23 | medium | azure | `rg-legacy/vm-build-agent-01_DataDisk_0` | Premium_LRS 1024GiB, unattached | snapshot and delete | unattached, 88d since last change | $135.17 |
| 24 | medium | aws | `staging-mysql-2023 (mysql)` | db.m5.large | snapshot and delete | cpu avg 1.2%, max conns 0 (7d) | $124.83 |
| 25 | medium | aws | `old-elasticsearch-data-2` | gp2 1000GiB, unattached | snapshot and delete | unattached, 142d old | $100.00 |
| 26 | medium | k8s | `shop/deployment/cart [cart]` | cpu 1, mem 2Gi | cpu 150m, mem 428Mi | cpu 12% / mem 17% peak | $98.03 |
| 27 | medium | aws | `bastion-old` | t3.xlarge | t3.medium | cpu avg 0.6% / p95 hour 1.1% / busiest hour 4.2% (7d) | $91.10 |
| 28 | medium | do | `minio-data-old` | 500GB, unattached | snapshot and delete | unattached, 97d old | $50.00 |
| 29 | low | do | `wp-marketing-01` | s-8vcpu-16gb | s-4vcpu-8gb | cpu avg 1.8% / p95 hour 6.3% / busiest hour 12.4% (7d) | $48.00 |
| 30 | low | aws | `vol-07f6e5d4c3b2a1908` | gp3 500GiB, unattached | snapshot and delete | unattached, 23d old | $40.00 |
| 31 | low | azure | `rg-analytics/sqlvm-old-logs` | StandardSSD_LRS 512GiB, unattached | snapshot and delete | unattached, 203d since last change | $38.40 |
| 32 | low | gcp | `ml-notebook-home-jdoe` | pd-balanced 250GB, unattached | snapshot and delete | never attached | $25.00 |
| 33 | low | k8s | `ml/deployment/embedding-svc [envoy]` | cpu 500m, mem 512Mi | cpu 35m, mem 76Mi | cpu 6% / mem 11% peak | $24.09 |

## Remediation

### `k8s/data/deployment-etl-worker.diff`

```diff
# Apply with:
#   kubectl -n data patch deployment etl-worker --type strategic -p '{"spec":{"template":{"spec":{"containers":[{"name":"worker","resources":{"requests":{"cpu":"190m","memory":"1516Mi"}}}]}}}}'
--- a/k8s/data/deployment-etl-worker.yaml
+++ b/k8s/data/deployment-etl-worker.yaml
@@ -10,5 +10,5 @@
       - name: worker
         resources:
           requests:
-            cpu: "2"
-            memory: "8Gi"
+            cpu: "190m"
+            memory: "1516Mi"
```

### `k8s/payments/statefulset-ledger.diff`

```diff
# Apply with:
#   kubectl -n payments patch statefulset ledger --type strategic -p '{"spec":{"template":{"spec":{"containers":[{"name":"postgres","resources":{"requests":{"cpu":"775m","memory":"6500Mi"}}}]}}}}'
--- a/k8s/payments/statefulset-ledger.yaml
+++ b/k8s/payments/statefulset-ledger.yaml
@@ -10,5 +10,5 @@
       - name: postgres
         resources:
           requests:
-            cpu: "4"
-            memory: "16Gi"
+            cpu: "775m"
+            memory: "6500Mi"
```

### `k8s/shop/deployment-checkout-api.diff`

```diff
# Apply with:
#   kubectl -n shop patch deployment checkout-api --type strategic -p '{"spec":{"template":{"spec":{"containers":[{"name":"api","resources":{"requests":{"cpu":"390m","memory":"1116Mi"}}}]}}}}'
--- a/k8s/shop/deployment-checkout-api.yaml
+++ b/k8s/shop/deployment-checkout-api.yaml
@@ -10,5 +10,5 @@
       - name: api
         resources:
           requests:
-            cpu: "2"
-            memory: "4Gi"
+            cpu: "390m"
+            memory: "1116Mi"
```

### `k8s/ml/deployment-embedding-svc.diff`

```diff
# Apply with:
#   kubectl -n ml patch deployment embedding-svc --type strategic -p '{"spec":{"template":{"spec":{"containers":[{"name":"envoy","resources":{"requests":{"cpu":"35m","memory":"76Mi"}}},{"name":"server","resources":{"requests":{"cpu":"1080m","memory":"7320Mi"}}}]}}}}'
--- a/k8s/ml/deployment-embedding-svc.yaml
+++ b/k8s/ml/deployment-embedding-svc.yaml
@@ -10,10 +10,10 @@
       - name: envoy
         resources:
           requests:
-            cpu: "500m"
-            memory: "512Mi"
+            cpu: "35m"
+            memory: "76Mi"
       - name: server
         resources:
           requests:
-            cpu: "4"
-            memory: "16Gi"
+            cpu: "1080m"
+            memory: "7320Mi"
```

### `k8s/monitoring/daemonset-fluent-bit.diff`

```diff
# Apply with:
#   kubectl -n monitoring patch daemonset fluent-bit --type strategic -p '{"spec":{"template":{"spec":{"containers":[{"name":"fluent-bit","resources":{"requests":{"cpu":"50m","memory":"148Mi"}}}]}}}}'
--- a/k8s/monitoring/daemonset-fluent-bit.yaml
+++ b/k8s/monitoring/daemonset-fluent-bit.yaml
@@ -10,5 +10,5 @@
       - name: fluent-bit
         resources:
           requests:
-            cpu: "500m"
-            memory: "1Gi"
+            cpu: "50m"
+            memory: "148Mi"
```

### `k8s/shop/deployment-cart.diff`

```diff
# Apply with:
#   kubectl -n shop patch deployment cart --type strategic -p '{"spec":{"template":{"spec":{"containers":[{"name":"cart","resources":{"requests":{"cpu":"150m","memory":"428Mi"}}}]}}}}'
--- a/k8s/shop/deployment-cart.yaml
+++ b/k8s/shop/deployment-cart.yaml
@@ -10,5 +10,5 @@
       - name: cart
         resources:
           requests:
-            cpu: "1"
-            memory: "2Gi"
+            cpu: "150m"
+            memory: "428Mi"
```

### `remediation.sh`

```bash
#!/usr/bin/env bash
# Generated by torqbit audit. Review every command before running it.
# Commands marked DESTRUCTIVE delete resources; snapshots are taken first.
set -euo pipefail

# azure/sql/rg-crm/sql-crm-prod/crm-archive — saves $1,472.85/month
# Switch to the serverless compute model with auto-pause
az sql db update --subscription 8f3e2a71-5c4d-4b9e-a1f0-2d6c7e9b4a13 -g rg-crm -s sql-crm-prod -n crm-archive --edition GeneralPurpose --compute-model Serverless --family Gen5 --capacity 8 --auto-pause-delay 60

# aws/rds/orders-replica-analytics — saves $730.00/month
# Change instance class to db.r5.xlarge in the next maintenance window
aws rds modify-db-instance --region us-east-1 --db-instance-identifier orders-replica-analytics --db-instance-class db.r5.xlarge --no-apply-immediately

# azure/postgres-flexible/rg-orders/pg-orders-reporting — saves $519.76/month
# Scale compute down one step
az postgres flexible-server update --subscription 8f3e2a71-5c4d-4b9e-a1f0-2d6c7e9b4a13 -g rg-orders -n pg-orders-reporting --sku-name Standard_D4ds_v5 --tier GeneralPurpose

# gcp/cloudsql/metrics-pg — saves $394.49/month
# Change the machine tier (causes a short restart)
gcloud sql instances patch metrics-pg --project acme-analytics-prod --tier=db-custom-4-15360

# aws/vm/i-0f1e2d3c4b5a69788 — saves $372.30/month
# Resize i-0f1e2d3c4b5a69788 from c5.4xlarge to c5.xlarge (requires a stop/start)
aws ec2 stop-instances --region us-east-1 --instance-ids i-0f1e2d3c4b5a69788 && aws ec2 wait instance-stopped --region us-east-1 --instance-ids i-0f1e2d3c4b5a69788 && aws ec2 modify-instance-attribute --region us-east-1 --instance-id i-0f1e2d3c4b5a69788 --instance-type '{"Value": "c5.xlarge"}' && aws ec2 start-instances --region us-east-1 --instance-ids i-0f1e2d3c4b5a69788

# aws/ebs/vol-0a9b8c7d6e5f4a3b2 [DESTRUCTIVE] — saves $285.00/month
# Snapshot the volume, wait for it to complete, then delete the volume
SNAP=$(aws ec2 create-snapshot --region us-east-1 --volume-id vol-0a9b8c7d6e5f4a3b2 --description "torqbit backup of vol-0a9b8c7d6e5f4a3b2" --query SnapshotId --output text) && aws ec2 wait snapshot-completed --region us-east-1 --snapshot-ids "$SNAP" && aws ec2 delete-volume --region us-east-1 --volume-id vol-0a9b8c7d6e5f4a3b2

# gcp/vm/airflow-scheduler-1 — saves $283.58/month
# Resize airflow-scheduler-1 from n2-standard-16 to n2-standard-8 (requires a stop/start)
gcloud compute instances stop airflow-scheduler-1 --project acme-analytics-prod --zone us-central1-a && gcloud compute instances set-machine-type airflow-scheduler-1 --project acme-analytics-prod --zone us-central1-a --machine-type n2-standard-8 && gcloud compute instances start airflow-scheduler-1 --project acme-analytics-prod --zone us-central1-a

# azure/vm/rg-analytics/vm-powerbi-gateway — saves $280.32/month
# Resize vm-powerbi-gateway from Standard_D16s_v5 to Standard_D8s_v5 (the VM restarts; deallocate first if the size is unavailable on its host)
az vm resize --subscription 8f3e2a71-5c4d-4b9e-a1f0-2d6c7e9b4a13 -g rg-analytics -n vm-powerbi-gateway --size Standard_D8s_v5

# azure/vm/rg-legacy/vm-build-agent-03 — saves $275.94/month
# Resize vm-build-agent-03 from Standard_E8s_v5 to Standard_E2s_v5 (the VM restarts; deallocate first if the size is unavailable on its host)
az vm resize --subscription 8f3e2a71-5c4d-4b9e-a1f0-2d6c7e9b4a13 -g rg-legacy -n vm-build-agent-03 --size Standard_E2s_v5

# k8s/node/ip-10-0-2-55.ec2.internal — saves $274.08/month
# Cordon and drain the node, then remove it from its node pool
kubectl cordon ip-10-0-2-55.ec2.internal && kubectl drain ip-10-0-2-55.ec2.internal --ignore-daemonsets --delete-emptydir-data --timeout=10m

# k8s/node/ip-10-0-3-09.ec2.internal — saves $274.08/month
# Cordon and drain the node, then remove it from its node pool
kubectl cordon ip-10-0-3-09.ec2.internal && kubectl drain ip-10-0-3-09.ec2.internal --ignore-daemonsets --delete-emptydir-data --timeout=10m

# azure/mysql-flexible/rg-wordpress/mysql-wp-staging — saves $259.88/month
# Stop the server (it restarts automatically after 30 days)
az mysql flexible-server stop --subscription 8f3e2a71-5c4d-4b9e-a1f0-2d6c7e9b4a13 -g rg-wordpress -n mysql-wp-staging

# do/db/9cc10173-e9ea-4176-9dbc-a4cee4c4ff30 — saves $180.00/month
# Resize the cluster to the smaller plan
doctl databases resize 9cc10173-e9ea-4176-9dbc-a4cee4c4ff30 --size db-s-2vcpu-4gb --num-nodes 3 --wait

# gcp/disk/spark-shuffle-ssd-3 [DESTRUCTIVE] — saves $170.00/month
# Snapshot the disk, then delete it
gcloud compute snapshots create spark-shuffle-ssd-3-torqbit-backup --project acme-analytics-prod --source-disk spark-shuffle-ssd-3 --source-disk-zone us-central1-b && gcloud compute disks delete spark-shuffle-ssd-3 --project acme-analytics-prod --zone us-central1-b --quiet

# aws/vm/i-0a7c3e5b9d1f24680 — saves $140.16/month
# Resize i-0a7c3e5b9d1f24680 from m5.2xlarge to m5.xlarge (requires a stop/start)
aws ec2 stop-instances --region us-east-1 --instance-ids i-0a7c3e5b9d1f24680 && aws ec2 wait instance-stopped --region us-east-1 --instance-ids i-0a7c3e5b9d1f24680 && aws ec2 modify-instance-attribute --region us-east-1 --instance-id i-0a7c3e5b9d1f24680 --instance-type '{"Value": "m5.xlarge"}' && aws ec2 start-instances --region us-east-1 --instance-ids i-0a7c3e5b9d1f24680

# azure/disk/rg-legacy/vm-build-agent-01_DataDisk_0 [DESTRUCTIVE] — saves $135.17/month
# Create an incremental snapshot, then delete the disk
az snapshot create --subscription 8f3e2a71-5c4d-4b9e-a1f0-2d6c7e9b4a13 -g rg-legacy -n vm-build-agent-01_DataDisk_0-torqbit-backup --source /subscriptions/8f3e2a71-5c4d-4b9e-a1f0-2d6c7e9b4a13/resourceGroups/rg-legacy/providers/Microsoft.Compute/disks/vm-build-agent-01_DataDisk_0 --incremental true && az disk delete --subscription 8f3e2a71-5c4d-4b9e-a1f0-2d6c7e9b4a13 -g rg-legacy -n vm-build-agent-01_DataDisk_0 --yes

# aws/rds/staging-mysql-2023 [DESTRUCTIVE] — saves $124.83/month
# Delete with a final snapshot (restorable at any time)
aws rds delete-db-instance --region us-east-1 --db-instance-identifier staging-mysql-2023 --final-db-snapshot-identifier staging-mysql-2023-torqbit-final-DATE

# aws/ebs/vol-0bb1c2d3e4f5a6b7c [DESTRUCTIVE] — saves $100.00/month
# Snapshot the volume, wait for it to complete, then delete the volume
SNAP=$(aws ec2 create-snapshot --region us-east-1 --volume-id vol-0bb1c2d3e4f5a6b7c --description "torqbit backup of vol-0bb1c2d3e4f5a6b7c" --query SnapshotId --output text) && aws ec2 wait snapshot-completed --region us-east-1 --snapshot-ids "$SNAP" && aws ec2 delete-volume --region us-east-1 --volume-id vol-0bb1c2d3e4f5a6b7c

# aws/vm/i-02468ace13579bdf0 — saves $91.10/month
# Resize i-02468ace13579bdf0 from t3.xlarge to t3.medium (requires a stop/start)
aws ec2 stop-instances --region us-east-1 --instance-ids i-02468ace13579bdf0 && aws ec2 wait instance-stopped --region us-east-1 --instance-ids i-02468ace13579bdf0 && aws ec2 modify-instance-attribute --region us-east-1 --instance-id i-02468ace13579bdf0 --instance-type '{"Value": "t3.medium"}' && aws ec2 start-instances --region us-east-1 --instance-ids i-02468ace13579bdf0

# do/volume/506f78a4-e098-11e5-ad9f-000f53306ae1 [DESTRUCTIVE] — saves $50.00/month
# Snapshot the volume, then delete it
doctl compute volume snapshot 506f78a4-e098-11e5-ad9f-000f53306ae1 --snapshot-name minio-data-old-torqbit-backup && doctl compute volume delete 506f78a4-e098-11e5-ad9f-000f53306ae1 --force

# do/vm/381245097 — saves $48.00/month
# Resize 381245097 from s-8vcpu-16gb to s-4vcpu-8gb (requires a stop/start)
doctl compute droplet-action power-off 381245097 --wait && doctl compute droplet-action resize 381245097 --size s-4vcpu-8gb --wait && doctl compute droplet-action power-on 381245097 --wait

# aws/ebs/vol-07f6e5d4c3b2a1908 [DESTRUCTIVE] — saves $40.00/month
# Snapshot the volume, wait for it to complete, then delete the volume
SNAP=$(aws ec2 create-snapshot --region us-east-1 --volume-id vol-07f6e5d4c3b2a1908 --description "torqbit backup of vol-07f6e5d4c3b2a1908" --query SnapshotId --output text) && aws ec2 wait snapshot-completed --region us-east-1 --snapshot-ids "$SNAP" && aws ec2 delete-volume --region us-east-1 --volume-id vol-07f6e5d4c3b2a1908

# azure/disk/rg-analytics/sqlvm-old-logs [DESTRUCTIVE] — saves $38.40/month
# Create an incremental snapshot, then delete the disk
az snapshot create --subscription 8f3e2a71-5c4d-4b9e-a1f0-2d6c7e9b4a13 -g rg-analytics -n sqlvm-old-logs-torqbit-backup --source /subscriptions/8f3e2a71-5c4d-4b9e-a1f0-2d6c7e9b4a13/resourceGroups/rg-analytics/providers/Microsoft.Compute/disks/sqlvm-old-logs --incremental true && az disk delete --subscription 8f3e2a71-5c4d-4b9e-a1f0-2d6c7e9b4a13 -g rg-analytics -n sqlvm-old-logs --yes

# gcp/disk/ml-notebook-home-jdoe [DESTRUCTIVE] — saves $25.00/month
# Snapshot the disk, then delete it
gcloud compute snapshots create ml-notebook-home-jdoe-torqbit-backup --project acme-analytics-prod --source-disk ml-notebook-home-jdoe --source-disk-zone us-central1-a && gcloud compute disks delete ml-notebook-home-jdoe --project acme-analytics-prod --zone us-central1-a --quiet
```

