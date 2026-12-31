-- Kubernetes, GitHub Actions and Trivy are no longer scanned, and their rules
-- K8S-01, K8S-02 and CI-01 are gone. Their findings would stay open for ever:
-- remove what they left behind, then the Kubernetes-only namespace column.
CREATE TEMP TABLE gone_finding AS
  SELECT f.id FROM finding f JOIN resource r ON r.id = f.resource_id
  WHERE f.rule_id IN ('K8S-01', 'K8S-02', 'CI-01') OR r.source_id IN ('k8s', 'github', 'trivy');
DELETE FROM evidence WHERE finding_id IN (SELECT id FROM gone_finding);
DELETE FROM action_log WHERE finding_id IN (SELECT id FROM gone_finding);
DELETE FROM finding WHERE id IN (SELECT id FROM gone_finding);
DROP TABLE gone_finding;
DELETE FROM metric_daily WHERE resource_id IN (SELECT id FROM resource WHERE source_id IN ('k8s', 'github', 'trivy'));
DELETE FROM resource WHERE source_id IN ('k8s', 'github', 'trivy') AND id NOT IN (SELECT resource_id FROM finding);
DELETE FROM source WHERE id IN ('k8s', 'github', 'trivy') AND id NOT IN (SELECT source_id FROM resource);
DELETE FROM rule WHERE id IN ('K8S-01', 'K8S-02', 'CI-01');
ALTER TABLE resource DROP COLUMN namespace;
