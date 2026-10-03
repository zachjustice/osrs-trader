package journal

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/preferences"
)

func prefsFor(t *testing.T, j *Journal, userID string) (preferences.Stored, error) {
	t.Helper()
	u, err := j.ForUser(auth.UserID(userID))
	if err != nil {
		t.Fatal(err)
	}
	return u.Preferences().Get(context.Background())
}

func template(minProfit int64) preferences.Preferences {
	p := preferences.FallbackTemplate()
	p.MinProfitPerSlot = minProfit
	p.BlacklistIDs = []int64{4151, 2}
	return p
}

func TestBootstrapCreatesTheVersionOneRowFromTheTemplate(t *testing.T) {
	j, err := Open(filepath.Join(t.TempDir(), "journal.db"), WithPreferencesTemplate(template(777)))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	res, err := j.Accounts().Bootstrap(context.Background(), validBootstrapRequest())
	if err != nil {
		t.Fatal(err)
	}
	got, err := prefsFor(t, j, string(res.UserID))
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != 1 || got.UpdatedAtMS != validBootstrapRequest().NowMS {
		t.Errorf("version/updated = %d/%d", got.Version, got.UpdatedAtMS)
	}
	if got.MinProfitPerSlot != 777 || len(got.BlacklistIDs) != 2 || got.BlacklistIDs[0] != 4151 || got.BlacklistIDs[1] != 2 {
		t.Errorf("row = %+v, want the template's values in order", got)
	}
	if got.Display.Theme != "system" || got.Display.Timezone != "UTC" || !got.Notifications.Fills || got.Notifications.Sound {
		t.Errorf("fixed defaults = %+v / %+v", got.Display, got.Notifications)
	}
}

func TestRegistrationCreatesAnIndependentCopyOfTheTemplateAtItsOwnTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	first, err := Open(path, WithPreferencesTemplate(template(100)))
	if err != nil {
		t.Fatal(err)
	}
	a, err := first.Accounts().Register(context.Background(), registrationWrite(t, "a@example.com", "A", 1))
	if err != nil || a.Outcome != RegistrationCreated {
		t.Fatalf("register a: %v %v", a.Outcome, err)
	}
	first.Close()

	second, err := Open(path, WithPreferencesTemplate(template(200)))
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if _, err := second.Accounts().Register(context.Background(), registrationWrite(t, "b@example.com", "B", 2)); err != nil {
		t.Fatal(err)
	}
	users, err := second.Accounts().AllUsers()
	if err != nil || len(users) != 2 {
		t.Fatalf("users = %v %v", users, err)
	}
	want := map[string]int64{"a@example.com": 100, "b@example.com": 200}
	for _, u := range users {
		got, err := prefsFor(t, second, string(u.UserID))
		if err != nil {
			t.Fatal(err)
		}
		if got.MinProfitPerSlot != want[u.Email] {
			t.Errorf("%s min_profit_per_slot = %d, want %d", u.Email, got.MinProfitPerSlot, want[u.Email])
		}
	}
}

func TestAccountCreationLeavesNoAccountWhenThePreferenceRowCannotBeWritten(t *testing.T) {
	for name, create := range map[string]func(*Journal) error{
		"bootstrap": func(j *Journal) error {
			_, err := j.Accounts().Bootstrap(context.Background(), validBootstrapRequest())
			return err
		},
		"registration": func(j *Journal) error {
			_, err := j.Accounts().Register(context.Background(), registrationWrite(t, "x@example.com", "X", 1))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			j := newTestJournal(t)
			if _, err := j.db.Exec(`DROP TABLE user_preferences`); err != nil {
				t.Fatal(err)
			}
			err := create(j)
			var storage *StorageError
			if !errors.As(err, &storage) || storage.Op != StorageOpCreatePreferences {
				t.Fatalf("err = %v, want a create-preferences StorageError", err)
			}
			for _, q := range []string{`SELECT count(*) FROM users`, `SELECT count(*) FROM password_credentials`, `SELECT count(*) FROM security_events`} {
				if n := countRegistrationRows(t, j, q); n != 0 {
					t.Errorf("%s = %d, want 0", q, n)
				}
			}
		})
	}
}

func TestBootstrapIsAtomicAroundThePreferenceRow(t *testing.T) {
	j := newTestJournal(t)
	bootstrapStageHook = func(s bootstrapStage) error {
		if s == bootstrapStageAfterPrefs {
			return errors.New("injected")
		}
		return nil
	}
	t.Cleanup(func() { bootstrapStageHook = nil })
	if _, err := j.Accounts().Bootstrap(context.Background(), validBootstrapRequest()); err == nil {
		t.Fatal("want the injected failure")
	}
	for _, q := range []string{`SELECT count(*) FROM users`, `SELECT count(*) FROM user_preferences`} {
		if n := countRegistrationRows(t, j, q); n != 0 {
			t.Errorf("%s = %d, want 0", q, n)
		}
	}
}

func TestDeletingAnAccountRemovesItsPreferenceRow(t *testing.T) {
	j := newTestJournal(t)
	res, err := j.Accounts().Bootstrap(context.Background(), validBootstrapRequest())
	if err != nil {
		t.Fatal(err)
	}
	// Every physical connection must enforce the cascade, not just one.
	var conns []*sql.Conn
	for i := 0; i < 3; i++ {
		c, err := j.db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		conns = append(conns, c)
		var on int
		if err := c.QueryRowContext(context.Background(), `PRAGMA foreign_keys`).Scan(&on); err != nil || on != 1 {
			t.Fatalf("connection %d foreign_keys = %d, %v", i, on, err)
		}
	}
	if _, err := conns[2].ExecContext(context.Background(), `DELETE FROM users WHERE user_id = ?`, string(res.UserID)); err != nil {
		t.Fatal(err)
	}
	if n := countRegistrationRows(t, j, `SELECT count(*) FROM user_preferences`); n != 0 {
		t.Fatalf("user_preferences rows = %d after deleting the Account", n)
	}
}

func TestReadDoesNotCreateAMissingRow(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "u1@example.com", "U1", "active", "user", 1)
	if _, err := prefsFor(t, j, "u1"); !errors.Is(err, ErrPreferencesMissing) {
		t.Fatalf("err = %v, want ErrPreferencesMissing", err)
	}
	if n := countRegistrationRows(t, j, `SELECT count(*) FROM user_preferences`); n != 0 {
		t.Fatalf("a read created %d rows", n)
	}
}

func TestReadFailsLoudlyOnCorruptStoredData(t *testing.T) {
	for name, set := range map[string]string{
		"unknown display member":           `display_json = '{"theme":"dark","timezone":"UTC","extra":1}'`,
		"missing display member":           `display_json = '{"theme":"dark"}'`,
		"case variant display member":      `display_json = '{"Theme":"dark","timezone":"UTC"}'`,
		"duplicate display member":         `display_json = '{"theme":"dark","theme":"light","timezone":"UTC"}'`,
		"invalid stored theme":             `display_json = '{"theme":"neon","timezone":"UTC"}'`,
		"unknown timezone":                 `display_json = '{"theme":"dark","timezone":"Mars/Olympus"}'`,
		"display not an object":            `display_json = '"dark"'`,
		"unknown notification member":      `notifications_json = '{"fills":true,"sound":false,"push":true}'`,
		"missing notification member":      `notifications_json = '{"fills":true}'`,
		"case variant notification member": `notifications_json = '{"Fills":true,"sound":false}'`,
		"duplicate notification member":    `notifications_json = '{"fills":true,"fills":false,"sound":false}'`,
		"non-boolean notification":         `notifications_json = '{"fills":"yes","sound":false}'`,
		"null notifications":               `notifications_json = 'null'`,
		"duplicate blacklist":              `blacklist_ids_json = '[1,1]'`,
		"non-positive blacklist":           `blacklist_ids_json = '[0]'`,
		"blacklist not an array":           `blacklist_ids_json = '{}'`,
		"null blacklist":                   `blacklist_ids_json = 'null'`,
		"text horizon":                     `default_horizon_minutes = 'sixty'`,
		"blob display":                     `display_json = CAST('{"theme":"dark","timezone":"UTC"}' AS BLOB)`,
	} {
		t.Run(name, func(t *testing.T) {
			j := newTestJournal(t)
			res, err := j.Accounts().Bootstrap(context.Background(), validBootstrapRequest())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := j.db.Exec(`UPDATE user_preferences SET ` + set); err != nil {
				t.Fatal(err)
			}
			_, err = prefsFor(t, j, string(res.UserID))
			var corrupt *CorruptPreferencesError
			if !errors.As(err, &corrupt) {
				t.Fatalf("err = %v, want *CorruptPreferencesError", err)
			}
			for _, stored := range []string{"sixty", "neon", "Mars", "push"} {
				if strings.Contains(err.Error(), stored) {
					t.Errorf("error %q quotes the stored value %q", err, stored)
				}
			}
		})
	}
}

func TestUpgradeFromV14GivesEveryAccountOneDefaultRowAndIsIdempotent(t *testing.T) {
	captureNotice(t)
	_, golden := readGolden(t, 14)
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path+"?_foreign_keys=on&_journal_mode=WAL")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(golden); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version = 14"); err != nil {
		t.Fatal(err)
	}
	seedBaseRows(t, db)
	if _, err := db.Exec(`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
		VALUES ('u2', 'b@example.com', 'b@example.com', 'Bob', 'pending', 'user', 1, 2)`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	upgradedAt := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC).UnixMilli()
	upgradeClock = func() time.Time { return time.UnixMilli(upgradedAt) }
	t.Cleanup(func() { upgradeClock = time.Now })

	for pass := 0; pass < 2; pass++ {
		// The second open finds the journal current and changes nothing,
		// even with a different template in hand.
		opts := WithPreferencesTemplate(template(999))
		if pass == 1 {
			opts = WithPreferencesTemplate(template(5))
		}
		j, err := Open(path, opts)
		if err != nil {
			t.Fatalf("open pass %d: %v", pass, err)
		}
		for _, id := range []string{"u1", "u2"} {
			got, err := prefsFor(t, j, id)
			if err != nil {
				t.Fatalf("pass %d %s: %v", pass, id, err)
			}
			// The opener's template, not the code defaults: the upgrade
			// seeds existing Accounts from the operator's configuration.
			want := template(999)
			if got.Version != 1 || got.UpdatedAtMS != upgradedAt ||
				!reflect.DeepEqual(got.Preferences, want) {
				t.Errorf("pass %d %s = %+v, want the version-1 template row", pass, id, got)
			}
		}
		if n := countRegistrationRows(t, j, `SELECT count(*) FROM user_preferences`); n != 2 {
			t.Errorf("pass %d rows = %d, want 2", pass, n)
		}
		j.Close()
	}
}

func TestOpenWithoutTemplateRefusesV14UpgradeUnchanged(t *testing.T) {
	_, golden := readGolden(t, 14)
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(golden); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version = 14"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "requires an explicit Personal preferences template") {
		t.Fatalf("Open without template = %v, want migration refusal", err)
	}
	if backups, err := filepath.Glob(path + ".v14-pre-v15-*"); err != nil || len(backups) != 0 {
		t.Fatalf("backups after refusal = %v, %v", backups, err)
	}
	check, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()
	var version int
	if err := check.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 14 {
		t.Fatalf("version after refusal = %d, %v", version, err)
	}
}

func TestOpenRefusesATemplateThatBreaksTheRules(t *testing.T) {
	bad := preferences.FallbackTemplate()
	bad.MinNetMargin = 2
	if _, err := Open(filepath.Join(t.TempDir(), "journal.db"), WithPreferencesTemplate(bad)); err == nil {
		t.Fatal("Open accepted a template no row could hold")
	}
}

func TestReplaceComparesTheVersionAndIncrementsItOnEverySuccess(t *testing.T) {
	j, err := Open(filepath.Join(t.TempDir(), "journal.db"), WithPreferencesTemplate(template(1)))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	a, err := j.Accounts().Bootstrap(context.Background(), validBootstrapRequest())
	if err != nil {
		t.Fatal(err)
	}
	ua, err := j.ForUser(a.UserID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	want := template(5)
	want.Members = !want.Members
	want.Display.Theme = "dark"

	got, err := ua.Preferences().Replace(ctx, 1, want, 42)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != 2 || got.UpdatedAtMS != 42 || !reflect.DeepEqual(got.Preferences, want) {
		t.Fatalf("replace = %+v, want version 2 at 42 with %+v", got, want)
	}

	// An identical body with the current version still succeeds and counts.
	again, err := ua.Preferences().Replace(ctx, 2, want, 43)
	if err != nil || again.Version != 3 || again.UpdatedAtMS != 43 {
		t.Fatalf("identical replace = %+v, %v; want version 3 at 43", again, err)
	}

	// A stale version changes nothing.
	other := template(99)
	if _, err := ua.Preferences().Replace(ctx, 2, other, 44); !errors.Is(err, ErrPreferencesVersionConflict) {
		t.Fatalf("stale replace error = %v, want ErrPreferencesVersionConflict", err)
	}
	after, err := ua.Preferences().Get(ctx)
	if err != nil || after.Version != 3 || after.UpdatedAtMS != 43 || !reflect.DeepEqual(after.Preferences, want) {
		t.Fatalf("after a stale replace = %+v, %v; want it untouched", after, err)
	}

	// A value the rules refuse is not written and does not move the version.
	bad := template(1)
	bad.MinNetMargin = 2
	if _, err := ua.Preferences().Replace(ctx, 3, bad, 45); err == nil {
		t.Fatal("an invalid value was written")
	}
	if after, _ := ua.Preferences().Get(ctx); after.Version != 3 {
		t.Fatalf("version after an invalid replace = %d, want 3", after.Version)
	}
}

func TestReplaceNeverTouchesAnotherAccountAndReportsAMissingRow(t *testing.T) {
	j, err := Open(filepath.Join(t.TempDir(), "journal.db"), WithPreferencesTemplate(template(1)))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	for i, email := range []string{"a@example.com", "b@example.com"} {
		if _, err := j.Accounts().Register(context.Background(), registrationWrite(t, email, "X", int64(i+1))); err != nil {
			t.Fatal(err)
		}
	}
	users, err := j.Accounts().AllUsers()
	if err != nil || len(users) != 2 {
		t.Fatalf("users = %v %v", users, err)
	}
	aID, bID := users[0].UserID, users[1].UserID
	ua, _ := j.ForUser(aID)
	if _, err := ua.Preferences().Replace(context.Background(), 1, template(500), 9); err != nil {
		t.Fatal(err)
	}
	gotB, err := prefsFor(t, j, string(bID))
	if err != nil || gotB.Version != 1 || gotB.MinProfitPerSlot != 1 {
		t.Fatalf("B = %+v, %v; want its own untouched version-1 row", gotB, err)
	}

	if _, err := j.db.Exec(`DELETE FROM user_preferences WHERE user_id = ?`, string(aID)); err != nil {
		t.Fatal(err)
	}
	if _, err := ua.Preferences().Replace(context.Background(), 2, template(1), 10); !errors.Is(err, ErrPreferencesMissing) {
		t.Fatalf("replace without a row = %v, want ErrPreferencesMissing", err)
	}
}
