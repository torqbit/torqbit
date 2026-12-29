package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/torqbit/torqbit/internal/rules"
)

// Resource is a stored resource with its latest measurements.
type Resource struct {
	Key                          string // fingerprint
	Source, Kind, Type, ID, Name string
	Account, Region, Namespace   string
	Owner, Team                  string
	Tags                         map[string]string
	MonthlyCost                  float64
	LastSeen                     time.Time
	Metrics                      map[string]float64
	OpenFindings                 []int64
}

// open is true for findings that need attention now; ?1 is the time.
const openCond = `(f.status = 'open' OR (f.status = 'snoozed' AND f.snoozed_until <= ?1))`

// current leaves out resources that the latest complete scan did not see.
const currentCond = `(s.status <> 'ok' OR r.last_seen >= s.last_scan_at)`

// ResourceFilter selects resources. Empty fields match everything.
type ResourceFilter struct {
	Kind, Source  string
	Flagged       bool // only with open findings
	Limit, Offset int
}

// ResourcePage is part of a list of resources.
type ResourcePage struct {
	Resources []Resource
	Total     int // matching the whole filter
	Summary   ResourceSummary
}

// ResourceSummary covers everything of the requested kind.
type ResourceSummary struct {
	Resources   int
	MonthlyCost float64
	Flagged     int
	Saving      float64
	Sources     []string
}

// Resources returns matching resources, most expensive first.
func (s *Store) Resources(ctx context.Context, q ResourceFilter) (p ResourcePage, err error) {
	const (
		flagged = `EXISTS (SELECT 1 FROM finding f WHERE f.resource_id = r.id AND ` + openCond + `)`
		ofKind  = ` FROM resource r JOIN source s ON s.id = r.source_id WHERE (?2 = '' OR r.kind = ?2) AND ` + currentCond
		from    = ofKind + ` AND (?3 = '' OR r.source_id = ?3) AND (NOT ?4 OR ` + flagged + `)`
	)
	now := s.now().Unix()
	var sources string
	if err = s.db.QueryRowContext(ctx, `SELECT count(*), COALESCE(sum(r.monthly_cost), 0), COALESCE(sum(`+flagged+`), 0),
		COALESCE(sum((SELECT COALESCE(sum(f.est_saving_month), 0) FROM finding f WHERE f.resource_id = r.id AND `+openCond+`)), 0),
		json_group_array(DISTINCT r.source_id)`+ofKind, now, q.Kind).
		Scan(&p.Summary.Resources, &p.Summary.MonthlyCost, &p.Summary.Flagged, &p.Summary.Saving, &sources); err != nil {
		return p, err
	}
	if err = json.Unmarshal([]byte(sources), &p.Summary.Sources); err != nil {
		return p, err
	}
	slices.Sort(p.Summary.Sources)
	p.Summary.MonthlyCost, p.Summary.Saving = cents(p.Summary.MonthlyCost), cents(p.Summary.Saving)
	if err = s.db.QueryRowContext(ctx, `SELECT count(*) + 0 * ?1`+from, now, q.Kind, q.Source, q.Flagged).Scan(&p.Total); err != nil {
		return p, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT r.id, r.source_id, r.kind, r.type, r.external_id, r.name, r.account, r.region, r.namespace, r.owner, r.team, r.tags, r.monthly_cost, r.last_seen,
		(SELECT json_group_object(m.name, m.value) FROM metric_daily m WHERE m.resource_id = r.id AND m.day = (SELECT max(day) FROM metric_daily WHERE resource_id = r.id)),
		(SELECT json_group_array(f.id) FROM finding f WHERE f.resource_id = r.id AND `+openCond+`)`+from+`
		ORDER BY r.monthly_cost DESC, r.name, r.id LIMIT ?5 OFFSET ?6`, now, q.Kind, q.Source, q.Flagged, q.Limit, q.Offset)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var r Resource
		var tags, metrics, findings string
		var seen int64
		if err := rows.Scan(&r.Key, &r.Source, &r.Kind, &r.Type, &r.ID, &r.Name, &r.Account, &r.Region, &r.Namespace, &r.Owner, &r.Team, &tags, &r.MonthlyCost, &seen, &metrics, &findings); err != nil {
			return p, err
		}
		r.LastSeen = time.Unix(seen, 0).UTC()
		if err := errors.Join(json.Unmarshal([]byte(tags), &r.Tags), json.Unmarshal([]byte(metrics), &r.Metrics), json.Unmarshal([]byte(findings), &r.OpenFindings)); err != nil {
			return p, err
		}
		p.Resources = append(p.Resources, r)
	}
	return p, rows.Err()
}

// Source is a provider and its latest scan.
type Source struct {
	ID, Kind, Status string
	LastScan         time.Time // zero = never scanned
	Resources        int
	OpenFindings     int
}

// Sources lists every provider that was part of a scan.
func (s *Store) Sources(ctx context.Context) ([]Source, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT s.id, s.kind, s.status, s.last_scan_at,
		(SELECT count(*) FROM resource r WHERE r.source_id = s.id AND `+currentCond+`),
		(SELECT count(*) FROM finding f JOIN resource r ON r.id = f.resource_id WHERE r.source_id = s.id AND `+openCond+`)
		FROM source s ORDER BY s.id`, s.now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Source
	for rows.Next() {
		var src Source
		var at sql.NullInt64
		if err := rows.Scan(&src.ID, &src.Kind, &src.Status, &at, &src.Resources, &src.OpenFindings); err != nil {
			return nil, err
		}
		if at.Valid {
			src.LastScan = time.Unix(at.Int64, 0).UTC()
		}
		out = append(out, src)
	}
	return out, rows.Err()
}

// RuleState is what the store knows about a rule.
type RuleState struct {
	Enabled      bool
	OpenFindings int
}

// RuleStates returns the state of every rule by id.
func (s *Store) RuleStates(ctx context.Context) (map[string]RuleState, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.id, COALESCE(r.enabled_override, r.enabled),
		(SELECT count(*) FROM finding f WHERE f.rule_id = r.id AND `+openCond+`) FROM rule r`, s.now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]RuleState{}
	for rows.Next() {
		var id string
		var st RuleState
		if err := rows.Scan(&id, &st.Enabled, &st.OpenFindings); err != nil {
			return nil, err
		}
		out[id] = st
	}
	return out, rows.Err()
}

// ApplyRuleSwitches turns the rules in set on or off as chosen with
// SetRuleEnabled. Call it after SyncRules and before each scan.
func (s *Store) ApplyRuleSwitches(ctx context.Context, set *rules.Set) error {
	states, err := s.RuleStates(ctx)
	if err != nil {
		return err
	}
	for _, r := range set.All() {
		if st, ok := states[r.ID]; ok {
			r.Enabled = st.Enabled
		}
	}
	return nil
}

// SetRuleEnabled turns a rule on or off, over what the rule files say.
// Turning it off resolves its open and snoozed findings.
func (s *Store) SetRuleEnabled(ctx context.Context, id string, enabled bool, actor string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, "UPDATE rule SET enabled_override = CASE WHEN enabled = ?1 THEN NULL ELSE ?1 END WHERE id = ?2", enabled, id)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrNotFound
		}
		if enabled {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO action_log (finding_id, actor, action, at)
			SELECT id, ?, 'resolved', ? FROM finding WHERE rule_id = ? AND status IN ('open', 'snoozed')`, actor, s.now().Unix(), id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE finding SET status = 'resolved' WHERE rule_id = ? AND status IN ('open', 'snoozed')", id)
		return err
	})
}

func disabledRules(ctx context.Context, tx *sql.Tx) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, "SELECT id FROM rule WHERE NOT COALESCE(enabled_override, enabled)")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}
