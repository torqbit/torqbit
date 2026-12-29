// Package ext defines the points where enterprise code can extend Torqbit,
// with the defaults the open-source build uses. Core code depends on these
// interfaces only, never on ee/.
package ext

import (
	"context"
	"time"
)

// AdminID is the single local account of the open-source build.
const AdminID = "admin"

// User is someone who is signed in.
type User struct {
	ID   string
	Name string
}

// Permission names something a user may do, for example "findings.snooze".
type Permission string

// Access decides what a signed-in user may do.
type Access interface {
	Allowed(ctx context.Context, u User, p Permission) bool
}

// AuditEvent records that a user did something. It must not contain secrets.
type AuditEvent struct {
	At     time.Time
	Actor  string
	Action string
	Target string
}

// AuditSink receives audit events.
type AuditSink interface {
	Record(ctx context.Context, e AuditEvent) error
}

// Notification is a message about a finding.
type Notification struct {
	FindingID int64
	Severity  string
	Title     string
	Text      string
}

// Notifier delivers notifications.
type Notifier interface {
	Notify(ctx context.Context, n Notification) error
}

// Set is one implementation of every extension point.
type Set struct {
	Access   Access
	Audit    AuditSink
	Notifier Notifier
}

// Defaults returns the open-source implementations: the local admin may do
// everything and nobody else may do anything, and audit events and
// notifications go nowhere.
func Defaults() Set { return Set{Access: localAdmin{}, Audit: noAudit{}, Notifier: noNotifier{}} }

type localAdmin struct{}

func (localAdmin) Allowed(_ context.Context, u User, _ Permission) bool { return u.ID == AdminID }

type noAudit struct{}

func (noAudit) Record(context.Context, AuditEvent) error { return nil }

type noNotifier struct{}

func (noNotifier) Notify(context.Context, Notification) error { return nil }
