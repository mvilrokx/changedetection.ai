package store

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"changedetection/internal/store/db"

	"github.com/pressly/goose/v3"
)

// TestMigrationGivesExistingMonitorsAndURLsToTheLocalUser opens a database made before users existed, with a monitor
// and default notification URLs, and migrates it.
func TestMigrationGivesExistingMonitorsAndURLsToTheLocalUser(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "monitor.db")
	params := url.Values{"_pragma": {"foreign_keys(1)"}}
	raw, err := sql.Open("sqlite", path+"?"+params.Encode())
	if err != nil {
		t.Fatal(err)
	}
	fsys, err := fs.Sub(migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, raw, fsys)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = provider.UpTo(ctx, 5); err != nil {
		t.Fatalf("migrate to 5: %v", err)
	}
	for _, stmt := range []string{
		"UPDATE settings SET default_notify_urls = 'ntfy://ntfy.example.com/alerts'",
		"INSERT INTO monitors (question, start_url, site, created_at) " +
			"VALUES ('Is it in stock?', 'https://shop.example.com/', 'example.com', '2026-12-01T09:00:00Z')",
	} {
		if _, err = raw.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err = raw.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	local, err := s.Q().GetUser(ctx, LocalUserID)
	if err != nil {
		t.Fatalf("GetUser(local): %v", err)
	}
	if local.Email.Valid || local.DefaultNotifyUrls != "ntfy://ntfy.example.com/alerts" {
		t.Errorf("local user = %+v, want no email and the old default URLs", local)
	}
	monitors, err := s.Q().ListOwnedMonitors(ctx, LocalUserID)
	if err != nil || len(monitors) != 1 {
		t.Fatalf("ListOwnedMonitors(local) = %d monitors, %v; want the old one", len(monitors), err)
	}
}

func TestNewDatabaseHasOnlyTheLocalUser(t *testing.T) {
	s := openTemp(t)
	users, err := s.Q().ListUsers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 1 || users[0].ID != LocalUserID || users[0].Email.Valid || users[0].DefaultNotifyUrls != "" {
		t.Errorf("users = %+v, want only the local user, without an email or URLs", users)
	}
}

func TestOwnedMonitorQueriesSeeOnlyTheOwnersMonitors(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	q := s.Q()
	other, err := q.CreateUser(ctx, sql.NullString{String: "ann@example.com", Valid: true})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	mine := createMonitor(t, s, "Mine?")
	theirs, err := q.CreateMonitor(ctx, db.CreateMonitorParams{
		OwnerID: other.ID, Question: "Theirs?", StartUrl: "https://www.example.com/", Site: "example.com",
		CreatedAt: ts(time.Now()),
	})
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}

	listed, err := q.ListOwnedMonitors(ctx, LocalUserID)
	if err != nil || len(listed) != 1 || listed[0].ID != mine.ID {
		t.Errorf("ListOwnedMonitors(local) = %v, %v; want only %d", listed, err, mine.ID)
	}
	if _, err = q.GetOwnedMonitor(ctx, db.GetOwnedMonitorParams{ID: theirs.ID, OwnerID: LocalUserID}); !errors.Is(
		err, sql.ErrNoRows) {
		t.Errorf("GetOwnedMonitor(theirs, local) err = %v, want no rows", err)
	}
	got, err := q.GetOwnedMonitor(ctx, db.GetOwnedMonitorParams{ID: theirs.ID, OwnerID: other.ID})
	if err != nil || got.ID != theirs.ID {
		t.Errorf("GetOwnedMonitor(theirs, other) = %d, %v; want %d", got.ID, err, theirs.ID)
	}
}

func TestClaimLocalUserWorksOnce(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	q := s.Q()
	claimed, err := q.ClaimLocalUser(ctx, sql.NullString{String: "admin@example.com", Valid: true})
	if err != nil || claimed.ID != LocalUserID || claimed.Email.String != "admin@example.com" {
		t.Fatalf("ClaimLocalUser = %+v, %v; want the local user with the email", claimed, err)
	}
	if _, err = q.ClaimLocalUser(ctx, sql.NullString{String: "bob@example.com", Valid: true}); !errors.Is(
		err, sql.ErrNoRows) {
		t.Errorf("second ClaimLocalUser err = %v, want no rows", err)
	}
}

func TestEmailsAreStoredInLowerCase(t *testing.T) {
	s := openTemp(t)
	if _, err := s.Q().
		CreateUser(context.Background(), sql.NullString{String: "Ann@Example.com", Valid: true}); err == nil {
		t.Error("CreateUser stored an email with capitals")
	}
}

func TestSessionsFindTheirUserUntilTheyExpire(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	q := s.Q()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	if err := q.CreateSession(ctx, db.CreateSessionParams{
		TokenHash: "abc", UserID: LocalUserID, ExpiresAt: ts(now.Add(time.Hour)),
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	u, err := q.GetSessionUser(ctx, db.GetSessionUserParams{TokenHash: "abc", Now: ts(now)})
	if err != nil || u.ID != LocalUserID {
		t.Errorf("GetSessionUser before expiry = %+v, %v; want the local user", u, err)
	}
	if _, err = q.GetSessionUser(
		ctx,
		db.GetSessionUserParams{TokenHash: "abc", Now: ts(now.Add(time.Hour))},
	); !errors.Is(
		err,
		sql.ErrNoRows,
	) {
		t.Errorf("GetSessionUser at expiry err = %v, want no rows", err)
	}
	if err = q.DeleteExpiredSessions(ctx, ts(now.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM sessions").Scan(&n); err != nil || n != 0 {
		t.Errorf("sessions after DeleteExpiredSessions = %d, %v; want 0", n, err)
	}
}
