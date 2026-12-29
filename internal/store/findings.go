package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Finding is a stored finding with the resource it is about.
type Finding struct {
	ID             int64
	RuleID         string
	Area           string
	Status         string
	Severity       string
	EstSavingMonth float64
	Title          string
	Why            string
	Fix            string
	FixDestructive bool
	FirstSeen      time.Time
	LastSeen       time.Time
	SnoozedUntil   time.Time // zero unless snoozed

	ResourceKey                                                  string // Resource.Key
	Source, ResourceKind, ResourceType, ResourceID, ResourceName string
	Account, Region, Namespace, Owner, Team                      string
}

// Evidence is one observation behind a finding.
type Evidence struct {
	Key, Value string
	ObservedAt time.Time
}

// A snooze that ran out counts as open even before the next scan.
const (
	effectiveStatus = `CASE WHEN f.status = 'snoozed' AND f.snoozed_until <= ?1 THEN 'open' ELSE f.status END`
	findingFrom     = ` FROM finding f JOIN resource r ON r.id = f.resource_id JOIN rule u ON u.id = f.rule_id`
	findingQuery    = `SELECT f.id, f.rule_id, u.area, ` + effectiveStatus + `,
	f.severity, f.est_saving_month, f.title, f.why, f.fix_snippet, f.fix_destructive, f.first_seen, f.last_seen, f.snoozed_until,
	r.id, r.source_id, r.kind, r.type, r.external_id, r.name, r.account, r.region, r.namespace, r.owner, r.team` + findingFrom
)

// FindingFilter selects findings. Empty fields match everything.
type FindingFilter struct {
	Status, Area, Severity, RuleID string
	Limit, Offset                  int // Limit 0 = no limit
}

// FindingPage is part of a list of findings. The totals cover the whole list.
type FindingPage struct {
	Findings    []Finding
	Total       int
	TotalSaving float64
}

// ListFindings returns matching findings, largest saving first.
func (s *Store) ListFindings(ctx context.Context, q FindingFilter) (FindingPage, error) {
	const where = ` WHERE (?2 = '' OR ` + effectiveStatus + ` = ?2) AND (?3 = '' OR u.area = ?3) AND (?4 = '' OR f.severity = ?4) AND (?5 = '' OR f.rule_id = ?5)`
	var p FindingPage
	args := []any{s.now().Unix(), q.Status, q.Area, q.Severity, q.RuleID}
	if err := s.db.QueryRowContext(ctx, "SELECT count(*), COALESCE(sum(f.est_saving_month), 0)"+findingFrom+where, args...).Scan(&p.Total, &p.TotalSaving); err != nil {
		return p, err
	}
	p.TotalSaving = cents(p.TotalSaving)
	limit := q.Limit
	if limit <= 0 {
		limit = -1
	}
	rows, err := s.db.QueryContext(ctx, findingQuery+where+" ORDER BY f.est_saving_month DESC, f.id LIMIT ?6 OFFSET ?7", append(args, limit, q.Offset)...)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		f, err := scanFinding(rows)
		if err != nil {
			return p, err
		}
		p.Findings = append(p.Findings, f)
	}
	return p, rows.Err()
}

// OpenCount adds up the open findings of one rule and severity.
type OpenCount struct {
	Rule, Severity string
	Count          int
	SavingMonth    float64
}

// OpenCounts returns totals of the open findings.
func (s *Store) OpenCounts(ctx context.Context) ([]OpenCount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT f.rule_id, f.severity, count(*), sum(f.est_saving_month) FROM finding f
		WHERE `+openCond+` GROUP BY f.rule_id, f.severity ORDER BY f.rule_id, f.severity`, s.now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpenCount
	for rows.Next() {
		var c OpenCount
		if err := rows.Scan(&c.Rule, &c.Severity, &c.Count, &c.SavingMonth); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Findings lists all findings with the given status ("" = any).
func (s *Store) Findings(ctx context.Context, status string) ([]Finding, error) {
	p, err := s.ListFindings(ctx, FindingFilter{Status: status})
	return p.Findings, err
}

// Finding returns one finding and its evidence.
func (s *Store) Finding(ctx context.Context, id int64) (Finding, []Evidence, error) {
	f, err := scanFinding(s.db.QueryRowContext(ctx, findingQuery+` WHERE f.id = ?2`, s.now().Unix(), id))
	if errors.Is(err, sql.ErrNoRows) {
		return f, nil, ErrNotFound
	} else if err != nil {
		return f, nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT key, value, observed_at FROM evidence WHERE finding_id = ? ORDER BY key", id)
	if err != nil {
		return f, nil, err
	}
	defer rows.Close()
	var out []Evidence
	for rows.Next() {
		var e Evidence
		var at int64
		if err := rows.Scan(&e.Key, &e.Value, &at); err != nil {
			return f, nil, err
		}
		e.ObservedAt = time.Unix(at, 0).UTC()
		out = append(out, e)
	}
	return f, out, rows.Err()
}

func scanFinding(row interface{ Scan(...any) error }) (Finding, error) {
	var f Finding
	var first, last int64
	var until sql.NullInt64
	err := row.Scan(&f.ID, &f.RuleID, &f.Area, &f.Status, &f.Severity, &f.EstSavingMonth, &f.Title, &f.Why, &f.Fix, &f.FixDestructive, &first, &last, &until,
		&f.ResourceKey, &f.Source, &f.ResourceKind, &f.ResourceType, &f.ResourceID, &f.ResourceName, &f.Account, &f.Region, &f.Namespace, &f.Owner, &f.Team)
	f.FirstSeen, f.LastSeen = time.Unix(first, 0).UTC(), time.Unix(last, 0).UTC()
	if until.Valid && f.Status == StatusSnoozed {
		f.SnoozedUntil = time.Unix(until.Int64, 0).UTC()
	}
	return f, err
}

// Snooze hides a finding until the given time.
func (s *Store) Snooze(ctx context.Context, id int64, until time.Time, actor string) error {
	return s.setStatus(ctx, id, StatusSnoozed, sql.NullInt64{Int64: until.Unix(), Valid: true}, actor)
}

// Mute hides a finding until it is reopened.
func (s *Store) Mute(ctx context.Context, id int64, actor string) error {
	return s.setStatus(ctx, id, StatusMuted, sql.NullInt64{}, actor)
}

// Reopen undoes a snooze or mute.
func (s *Store) Reopen(ctx context.Context, id int64, actor string) error {
	return s.setStatus(ctx, id, StatusOpen, sql.NullInt64{}, actor)
}

// setStatus changes a finding by hand. Resolved findings cannot be changed:
// the problem is gone, and only a scan can say that it is back.
func (s *Store) setStatus(ctx context.Context, id int64, status string, until sql.NullInt64, actor string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var was string
		err := tx.QueryRowContext(ctx, "SELECT status FROM finding WHERE id = ?", id).Scan(&was)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return err
		case was == StatusResolved:
			return ErrResolved
		}
		if _, err := tx.ExecContext(ctx, "UPDATE finding SET status = ?, snoozed_until = ? WHERE id = ?", status, until, id); err != nil {
			return err
		}
		action := status
		if status == StatusOpen {
			action = "reopened"
		}
		return logAction(ctx, tx, id, actor, action, s.now())
	})
}
