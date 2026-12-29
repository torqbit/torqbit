package ext

import "testing"

func TestDefaults(t *testing.T) {
	d := Defaults()
	if !d.Access.Allowed(t.Context(), User{ID: AdminID}, "findings.snooze") {
		t.Error("the local admin is refused")
	}
	for _, u := range []User{{}, {ID: "Admin"}, {ID: "someone", Name: AdminID}} {
		if d.Access.Allowed(t.Context(), u, "findings.snooze") {
			t.Errorf("%+v is allowed", u)
		}
	}
	if err := d.Audit.Record(t.Context(), AuditEvent{}); err != nil {
		t.Error(err)
	}
	if err := d.Notifier.Notify(t.Context(), Notification{}); err != nil {
		t.Error(err)
	}
}
