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

	Source, ResourceType, ResourceID, ResourceName string
	Account, Region, Namespace                     string
}

// Evidence is one observation behind a finding.
type Evidence struct {
	Key, Value string
	ObservedAt time.Time
}

// A snooze that ran out counts as open even before the next scan.
const findingQuery = `SELECT f.id, f.rule_id, CASE WHEN f.status = 'snoozed' AND f.snoozed_until <= ?1 THEN 'open' ELSE f.status END AS effective,
	f.severity, f.est_saving_month, f.title, f.why, f.fix_snippet, f.fix_destructive, f.first_seen, f.last_seen, f.snoozed_until,
	r.source_id, r.type, r.external_id, r.name, r.account, r.region, r.namespace
	FROM finding f JOIN resource r ON r.id = f.resource_id`

// Findings lists findings with the given status ("" = all), largest saving first.
func (s *Store) Findings(ctx context.Context, status string) ([]Finding, error) {
	rows, err := s.db.QueryContext(ctx, findingQuery+` WHERE ?2 = '' OR effective = ?2 ORDER BY f.est_saving_month DESC, f.id`, s.now().Unix(), status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Finding
	for rows.Next() {
		f, err := scanFinding(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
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
	err := row.Scan(&f.ID, &f.RuleID, &f.Status, &f.Severity, &f.EstSavingMonth, &f.Title, &f.Why, &f.Fix, &f.FixDestructive, &first, &last, &until,
		&f.Source, &f.ResourceType, &f.ResourceID, &f.ResourceName, &f.Account, &f.Region, &f.Namespace)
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

// Mute hides a finding for good.
func (s *Store) Mute(ctx context.Context, id int64, actor string) error {
	return s.setStatus(ctx, id, StatusMuted, sql.NullInt64{}, actor)
}

func (s *Store) setStatus(ctx context.Context, id int64, status string, until sql.NullInt64, actor string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, "UPDATE finding SET status = ?, snoozed_until = ? WHERE id = ?", status, until, id)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrNotFound
		}
		return logAction(ctx, tx, id, actor, status, s.now())
	})
}
