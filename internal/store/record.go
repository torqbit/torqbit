package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/torqbit/torqbit/internal/audit"
	"github.com/torqbit/torqbit/internal/rules"
)

const (
	retention = 30 * 24 * time.Hour
	// Usage counters restart monthly, so a missing AI resource proves nothing
	// until a full month has passed.
	aiStale = 31 * 24 * time.Hour

	actorSystem = "system"
)

// Finding statuses.
const (
	StatusOpen     = "open"
	StatusSnoozed  = "snoozed"
	StatusMuted    = "muted"
	StatusResolved = "resolved"
)

// SyncRules writes the loaded rules to the rule table.
func (s *Store) SyncRules(ctx context.Context, set *rules.Set) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		for _, r := range set.All() {
			params, err := json.Marshal(r.Params)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO rule (id, area, severity, params, enabled) VALUES (?, ?, ?, ?, ?)
				ON CONFLICT (id) DO UPDATE SET area = excluded.area, severity = excluded.severity, params = excluded.params, enabled = excluded.enabled`,
				r.ID, r.Area, r.Severity, string(params), r.Enabled); err != nil {
				return err
			}
		}
		return nil
	})
}

// Record stores an audit in one transaction. Findings are matched by
// fingerprint, so scanning again updates them. A finding that no longer
// triggers is resolved, but only if the scan actually judged its resource or
// listed the place where it used to be; failed, skipped and narrowed scans
// leave everything else alone.
func (s *Store) Record(ctx context.Context, sum *audit.AuditSummary) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		now := s.now()
		for _, res := range sum.Results {
			if err := recordScan(ctx, tx, res, now); err != nil {
				return fmt.Errorf("store %s results: %w", res.Provider, err)
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM metric_daily WHERE day < ?", day(now.Add(-retention))); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM resource WHERE last_seen < ? AND id NOT IN (SELECT resource_id FROM finding)", now.Add(-retention).Unix())
		return err
	})
}

func recordScan(ctx context.Context, tx *sql.Tx, res audit.ScanResult, now time.Time) error {
	source := string(res.Provider)
	var scannedAt any
	if res.Status != audit.StatusSkipped {
		scannedAt = now.Unix()
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO source (id, kind, status, last_scan_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET status = excluded.status, last_scan_at = COALESCE(excluded.last_scan_at, last_scan_at)`,
		source, source, res.Status, scannedAt); err != nil {
		return err
	}
	if res.Status == audit.StatusSkipped {
		return nil
	}

	judged := map[string]bool{} // resource fingerprint -> could be measured
	for _, r := range res.Resources {
		id := r.Fingerprint()
		judged[id] = !r.NoData
		if err := upsertResource(ctx, tx, source, id, r, now); err != nil {
			return err
		}
	}
	// A rule may have been turned off while this scan was running.
	off, err := disabledRules(ctx, tx)
	if err != nil {
		return err
	}
	triggered := map[string]bool{}
	for _, f := range res.Findings {
		if f.Resource == nil || f.RuleID == "" || off[f.RuleID] {
			continue
		}
		fp := fingerprint(f.RuleID, f.Resource.Fingerprint())
		triggered[fp] = true
		if err := upsertFinding(ctx, tx, fp, f, now); err != nil {
			return err
		}
	}
	return resolveGone(ctx, tx, source, res.Scopes, judged, triggered, now)
}

func upsertResource(ctx context.Context, tx *sql.Tx, source, id string, r *audit.Resource, now time.Time) error {
	tags := []byte("{}")
	if len(r.Tags) > 0 {
		var err error
		if tags, err = json.Marshal(r.Tags); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO resource (id, source_id, kind, type, external_id, name, account, region, namespace, owner, team, tags, monthly_cost, last_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET name = excluded.name, account = excluded.account, owner = excluded.owner, team = excluded.team,
			tags = excluded.tags, monthly_cost = excluded.monthly_cost, last_seen = excluded.last_seen`,
		id, source, string(r.Kind), r.Type, r.ID, r.Name, r.Account, r.Region, r.Namespace, r.Owner, r.Team, string(tags), cents(r.MonthlyCostUSD), now.Unix()); err != nil {
		return err
	}
	for name, v := range r.Metrics {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO metric_daily (resource_id, day, name, value) VALUES (?, ?, ?, ?)
			ON CONFLICT (resource_id, day, name) DO UPDATE SET value = excluded.value`, id, day(now), name, v); err != nil {
			return err
		}
	}
	return nil
}

func upsertFinding(ctx context.Context, tx *sql.Tx, fp string, f audit.WasteFinding, now time.Time) error {
	saving := cents(f.MonthlySavingsUSD)
	severity := f.Severity
	if severity == "" {
		severity = audit.SeverityFor(saving)
	}
	snippet, destructive := fixSnippet(f.Actions)

	var id int64
	var status string
	var until sql.NullInt64
	err := tx.QueryRowContext(ctx, "SELECT id, status, snoozed_until FROM finding WHERE fingerprint = ?", fp).Scan(&id, &status, &until)
	switch {
	case err == sql.ErrNoRows:
		r, err := tx.ExecContext(ctx, `INSERT INTO finding (rule_id, resource_id, fingerprint, status, severity, est_saving_month, title, why, fix_snippet, fix_destructive, first_seen, last_seen)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			f.RuleID, f.Resource.Fingerprint(), fp, StatusOpen, string(severity), saving, f.RuleTitle, f.Reason, snippet, destructive, now.Unix(), now.Unix())
		if err != nil {
			return err
		}
		if id, err = r.LastInsertId(); err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		next := status
		snoozeActive := until.Valid && until.Int64 > now.Unix()
		switch status {
		case StatusResolved: // it came back
			next = StatusOpen
			if snoozeActive {
				next = StatusSnoozed
			}
		case StatusSnoozed:
			if !snoozeActive {
				next = StatusOpen
			}
		}
		if next == StatusOpen {
			until = sql.NullInt64{}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE finding SET status = ?, snoozed_until = ?, severity = ?, est_saving_month = ?, title = ?, why = ?, fix_snippet = ?, fix_destructive = ?, last_seen = ? WHERE id = ?`,
			next, until, string(severity), saving, f.RuleTitle, f.Reason, snippet, destructive, now.Unix(), id); err != nil {
			return err
		}
		if next != status {
			if err := logAction(ctx, tx, id, actorSystem, "reopened", now); err != nil {
				return err
			}
		}
	}

	if _, err := tx.ExecContext(ctx, "DELETE FROM evidence WHERE finding_id = ?", id); err != nil {
		return err
	}
	evidence := map[string]string{"current": f.Current, "recommended": f.Recommended, "utilization": f.Utilization,
		"monthly_cost_usd": strconv.FormatFloat(cents(f.MonthlyCostUSD), 'f', 2, 64)}
	for k, v := range f.Metrics {
		evidence[k] = strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
	}
	for k, v := range evidence {
		if v == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO evidence (finding_id, key, value, observed_at) VALUES (?, ?, ?, ?)", id, k, v, now.Unix()); err != nil {
			return err
		}
	}
	return nil
}

// resolveGone resolves open and snoozed findings the scan disproved. Muted
// findings stay muted, so they do not come back if the problem does.
func resolveGone(ctx context.Context, tx *sql.Tx, source string, scopes []audit.Scope, judged, triggered map[string]bool, now time.Time) error {
	rows, err := tx.QueryContext(ctx, `SELECT f.id, f.fingerprint, f.resource_id, f.last_seen, r.kind, r.account, r.region, r.namespace
		FROM finding f JOIN resource r ON r.id = f.resource_id WHERE r.source_id = ? AND f.status IN ('open', 'snoozed')`, source)
	if err != nil {
		return err
	}
	defer rows.Close()
	var gone []int64
	for rows.Next() {
		var id, lastSeen int64
		var fp, resource, kind, account, region, namespace string
		if err := rows.Scan(&id, &fp, &resource, &lastSeen, &kind, &account, &region, &namespace); err != nil {
			return err
		}
		if triggered[fp] {
			continue
		}
		resolved, present := judged[resource]
		if !present {
			for _, sc := range scopes {
				resolved = resolved || sc.Covers(audit.Kind(kind), account, region, namespace)
			}
			if kind == string(audit.KindAIUsage) && now.Sub(time.Unix(lastSeen, 0)) > aiStale {
				resolved = true
			}
		}
		if resolved {
			gone = append(gone, id)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, id := range gone {
		if _, err := tx.ExecContext(ctx, "UPDATE finding SET status = 'resolved' WHERE id = ?", id); err != nil {
			return err
		}
		if err := logAction(ctx, tx, id, actorSystem, "resolved", now); err != nil {
			return err
		}
	}
	return nil
}

func logAction(ctx context.Context, tx *sql.Tx, id int64, actor, action string, at time.Time) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO action_log (finding_id, actor, action, at) VALUES (?, ?, ?, ?)", id, actor, action, at.Unix())
	return err
}

// fixSnippet joins the actions into text to copy: commands as they are, and
// steps without a command as comments.
func fixSnippet(actions []audit.DownsizeAction) (text string, destructive bool) {
	var lines []string
	for _, a := range actions {
		if a.Description != "" {
			lines = append(lines, "# "+strings.Join(strings.Fields(a.Description), " "))
		}
		if a.Command != "" {
			lines = append(lines, a.Command)
		}
		destructive = destructive || a.Destructive
	}
	return strings.Join(lines, "\n"), destructive
}

func fingerprint(ruleID, resource string) string {
	h := sha256.Sum256([]byte(ruleID + "\x00" + resource))
	return hex.EncodeToString(h[:])[:32]
}

func cents(v float64) float64 { return math.Round(v*100) / 100 }

func day(t time.Time) string { return t.UTC().Format(time.DateOnly) }
