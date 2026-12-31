-- The built-in AI gateway was removed, and with it the "ai" source and its
-- only rule, AI-02. Nothing scans them any more, so their findings would stay
-- open for ever: remove what they left behind.
CREATE TEMP TABLE gone_finding AS
  SELECT f.id FROM finding f JOIN resource r ON r.id = f.resource_id
  WHERE f.rule_id = 'AI-02' OR r.source_id = 'ai';
DELETE FROM evidence WHERE finding_id IN (SELECT id FROM gone_finding);
DELETE FROM action_log WHERE finding_id IN (SELECT id FROM gone_finding);
DELETE FROM finding WHERE id IN (SELECT id FROM gone_finding);
DROP TABLE gone_finding;
DELETE FROM metric_daily WHERE resource_id IN (SELECT id FROM resource WHERE source_id = 'ai');
DELETE FROM resource WHERE source_id = 'ai' AND id NOT IN (SELECT resource_id FROM finding);
DELETE FROM source WHERE id = 'ai' AND id NOT IN (SELECT source_id FROM resource);
DELETE FROM rule WHERE id = 'AI-02';
