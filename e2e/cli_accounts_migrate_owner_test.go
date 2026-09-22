package e2e

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
	"golang.org/x/sys/unix"
)

func TestAccountsMigrateOwnerDryRunPreviewsCompleteConversionWithoutWriting(t *testing.T) {
	w := harness.NewWorkdir(t)
	harness.SeedV7Journal(t, w.JournalPath())
	backup := w.Path("recovery", "journal-before-owner.db")
	if err := os.MkdirAll(filepath.Dir(backup), 0o700); err != nil {
		t.Fatalf("mkdir recovery directory: %v", err)
	}
	report := backup + ".conversion-report.json"
	before := snapshotDirectory(t, w.Dir)

	res := w.RunRaw(t, "", 0, "accounts", "migrate-owner",
		"--user", harness.V7OwnerID, "--backup", backup, "--dry-run")
	if res.ExitCode != 0 {
		t.Fatalf("dry-run exit=%d, want 0\nstdout:\n%s\nstderr:\n%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	for _, want := range []string{
		"Ownership migration preflight: READY",
		"source schema: version 7 (supported proof-of-concept)",
		fmt.Sprintf("target schema: version %d (Account-owned)", harness.JournalSchemaVersion),
		"selected Account ID: " + harness.V7OwnerID,
		"selected Account state: pending, admin",
		"source identity: existing Account retained; identity records are unchanged",
		"backup: " + backup,
		"report: " + report,
		"simulated target bytes:",
		"external report allowance bytes:",
		"backup filesystem required bytes:",
		"source conversion-work bytes:",
		"combined same-filesystem required free bytes:",
		"integrity_check: ok",
		"foreign_key_check: ok",
		"target-schema simulation: passed",
		"plugin_devices: source=0 target=0",
		"runs: source=2 target=2",
		"suggestions: source=2 target=2",
		"decisions: source=2 target=2",
		"created_at_ms=1750000000000",
		"score_generated_at_ms=unknown evidence=none",
		"legacy Offer/observation imported_at: seconds -> milliseconds",
		"Offer/observation/Decision event timestamps: milliseconds retained exactly",
		"dry-run made no files; execution revalidates the source and every destination condition",
	} {
		if !strings.Contains(res.Stdout, want) {
			t.Errorf("stdout missing %q:\n%s", want, res.Stdout)
		}
	}
	if strings.Contains(res.Stdout, "operator@example.com") || strings.Contains(res.Stdout, "argon2id") {
		t.Fatalf("dry-run disclosed personal or credential data:\n%s", res.Stdout)
	}
	if _, err := os.Stat(backup); !os.IsNotExist(err) {
		t.Fatalf("backup artifact exists after dry-run: %v", err)
	}
	if _, err := os.Stat(report); !os.IsNotExist(err) {
		t.Fatalf("report artifact exists after dry-run: %v", err)
	}
	if after := snapshotDirectory(t, w.Dir); after != before {
		t.Fatalf("dry-run changed the source filesystem\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestAccountsMigrateOwnerDryRunRejectsInvalidOwnerWithoutWriting(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"missing", nil, "--user is required"},
		{"malformed", []string{"--user", "not-an-account"}, "not a valid Account UUID"},
		{"nonexistent", []string{"--user", "99999999-9999-4999-8999-999999999999"}, "selected Account does not exist"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := harness.NewWorkdir(t)
			harness.SeedV7Journal(t, w.JournalPath())
			backup := w.Path("backup.db")
			before := snapshotDirectory(t, w.Dir)
			args := append([]string{"accounts", "migrate-owner"}, tc.args...)
			args = append(args, "--backup", backup, "--dry-run")
			res := w.RunRaw(t, "", 0, args...)
			if res.ExitCode == 0 {
				t.Fatalf("expected failure\nstdout:\n%s", res.Stdout)
			}
			if !strings.Contains(res.Stdout+res.Stderr, tc.want) {
				t.Fatalf("output missing %q\nstdout:\n%s\nstderr:\n%s", tc.want, res.Stdout, res.Stderr)
			}
			if tc.name == "nonexistent" && (!strings.Contains(res.Stdout, "source identity: not validated") ||
				strings.Contains(res.Stdout, "source identity: existing Account retained")) {
				t.Fatalf("missing-Account report misstated source identity:\n%s", res.Stdout)
			}
			if after := snapshotDirectory(t, w.Dir); after != before {
				t.Fatalf("invalid owner changed filesystem\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

func TestAccountsMigrateOwnerDryRunRejectsUnsupportedAndMalformedSources(t *testing.T) {
	for _, tc := range []struct {
		name string
		seed func(*testing.T, *harness.Workdir)
		want string
	}{
		{
			name: "older source",
			seed: func(t *testing.T, w *harness.Workdir) { harness.SeedV6Journal(t, w.JournalPath()) },
			want: "accepts version 7 only",
		},
		{
			name: "newer source",
			seed: func(t *testing.T, w *harness.Workdir) {
				harness.SeedV7Journal(t, w.JournalPath())
				db := harness.OpenJournalDBAsIs(t, w.JournalPath())
				if _, err := db.Exec("PRAGMA user_version = 99"); err != nil {
					t.Fatal(err)
				}
			},
			want: "newer than this binary supports",
		},
		{
			name: "already owned source",
			seed: func(t *testing.T, w *harness.Workdir) { w.SeedDefaultOwner(t) },
			want: "already Account-owned",
		},
		{
			name: "version lies about shape",
			seed: func(t *testing.T, w *harness.Workdir) {
				harness.SeedV7Journal(t, w.JournalPath())
				db := harness.OpenJournalDBAsIs(t, w.JournalPath())
				if _, err := db.Exec("CREATE VIEW unexpected_personal_facts AS SELECT run_id FROM runs"); err != nil {
					t.Fatal(err)
				}
			},
			want: "unsupported schema object",
		},
		{
			name: "version lacks required constraint shape",
			seed: func(t *testing.T, w *harness.Workdir) {
				harness.SeedV7Journal(t, w.JournalPath())
				db := harness.OpenJournalDBAsIs(t, w.JournalPath())
				if _, err := db.Exec("DROP INDEX security_events_time"); err != nil {
					t.Fatal(err)
				}
			},
			want: "required version-7 schema object is missing",
		},
		{
			name: "column metadata differs from exact shape",
			seed: func(t *testing.T, w *harness.Workdir) {
				harness.SeedV7Journal(t, w.JournalPath())
				db := harness.OpenJournalDBAsIs(t, w.JournalPath())
				if _, err := db.Exec(`PRAGMA writable_schema = ON`); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(`UPDATE sqlite_master SET sql = replace(sql, ?, ?) WHERE type='table' AND name='runs'`,
					"git_sha     TEXT NOT NULL", "git_sha     TEXT NOT NULL DEFAULT ''"); err != nil {
					t.Fatal(err)
				}
			},
			want: "does not have the exact supported version-7 shape",
		},
		{
			name: "constraint literal differs from exact shape",
			seed: func(t *testing.T, w *harness.Workdir) {
				harness.SeedV7Journal(t, w.JournalPath())
				db := harness.OpenJournalDBAsIs(t, w.JournalPath())
				if _, err := db.Exec(`PRAGMA writable_schema = ON`); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(`UPDATE sqlite_master SET sql = replace(sql, ?, ?) WHERE type='table' AND name='decisions'`,
					"('accept', 'skip')", "('ACCEPT', 'SKIP')"); err != nil {
					t.Fatal(err)
				}
			},
			want: "does not have the exact supported version-7 shape",
		},
		{
			name: "quoted identifiers do not impersonate create guard",
			seed: func(t *testing.T, w *harness.Workdir) {
				harness.SeedV7Journal(t, w.JournalPath())
				db := harness.OpenJournalDBAsIs(t, w.JournalPath())
				if _, err := db.Exec(`PRAGMA writable_schema = ON`); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(`UPDATE sqlite_master SET sql = replace(sql, ?, ?) WHERE type='table' AND name='runs'`,
					"git_sha     TEXT NOT NULL", `git_sha     TEXT "if" "not" "exists" NOT NULL`); err != nil {
					t.Fatal(err)
				}
			},
			want: "does not have the exact supported version-7 shape",
		},
		{
			name: "quoted keyword does not impersonate nullability",
			seed: func(t *testing.T, w *harness.Workdir) {
				harness.SeedV7Journal(t, w.JournalPath())
				db := harness.OpenJournalDBAsIs(t, w.JournalPath())
				if _, err := db.Exec(`PRAGMA writable_schema = ON`); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(`UPDATE sqlite_master SET sql = replace(sql, ?, ?) WHERE type='table' AND name='runs'`,
					"git_sha     TEXT NOT NULL", `git_sha     TEXT "not" NULL`); err != nil {
					t.Fatal(err)
				}
			},
			want: "does not have the exact supported version-7 shape",
		},
		{
			name: "Unicode-distinct column does not impersonate ASCII source column",
			seed: func(t *testing.T, w *harness.Workdir) {
				harness.SeedV7Journal(t, w.JournalPath())
				db := harness.OpenJournalDBAsIs(t, w.JournalPath())
				if _, err := db.Exec(`PRAGMA writable_schema = ON`); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(`UPDATE sqlite_master SET sql = replace(sql, ?, ?) WHERE type='table' AND name='ge_offer_observations'`,
					"kind           TEXT NOT NULL", "Kind           TEXT NOT NULL"); err != nil {
					t.Fatal(err)
				}
			},
			want: "does not have the exact supported version-7 shape",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := harness.NewWorkdir(t)
			tc.seed(t, w)
			before := snapshotDirectory(t, w.Dir)
			res := w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--user", harness.V7OwnerID,
				"--backup", w.Path("backup.db"), "--dry-run")
			if res.ExitCode == 0 || !strings.Contains(res.Stdout+res.Stderr, tc.want) {
				t.Fatalf("want blocked output containing %q\nexit=%d\nstdout:\n%s\nstderr:\n%s", tc.want, res.ExitCode, res.Stdout, res.Stderr)
			}
			if !strings.Contains(res.Stdout, "selected Account ID: "+harness.V7OwnerID) {
				t.Fatalf("unsupported-shape report omitted the requested Account ID:\n%s", res.Stdout)
			}
			if !strings.Contains(res.Stdout, "source identity: not validated") ||
				strings.Contains(res.Stdout, "source identity: existing Account retained") {
				t.Fatalf("unsupported-shape report misstated source identity:\n%s", res.Stdout)
			}
			if strings.Contains(res.Stdout, "supported proof-of-concept") {
				t.Fatalf("malformed source schema claimed support:\n%s", res.Stdout)
			}
			if tc.name != "older source" && tc.name != "newer source" && tc.name != "already owned source" &&
				!strings.Contains(res.Stdout, "source schema: version 7 (unsupported shape)") {
				t.Fatalf("malformed version-7 source did not report unsupported shape:\n%s", res.Stdout)
			}
			if after := snapshotDirectory(t, w.Dir); after != before {
				t.Fatalf("unsupported source changed filesystem\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

func TestAccountsMigrateOwnerDryRunRedactsMalformedAccountState(t *testing.T) {
	w := harness.NewWorkdir(t)
	harness.SeedV7Journal(t, w.JournalPath())
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	if _, err := db.Exec(`PRAGMA ignore_check_constraints = ON`); err != nil {
		t.Fatal(err)
	}
	hostile := "PRIVATE\n\x1b[31moperator@example.com"
	if _, err := db.Exec(`UPDATE users SET status=?, role=? WHERE user_id=?`, hostile, hostile, harness.V7OwnerID); err != nil {
		t.Fatal(err)
	}
	before := snapshotDirectory(t, w.Dir)
	res := w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--user", harness.V7OwnerID,
		"--backup", w.Path("backup.db"), "--dry-run")
	if res.ExitCode == 0 {
		t.Fatalf("malformed Account state should block conversion:\n%s", res.Stdout)
	}
	for _, want := range []string{
		"selected Account ID: " + harness.V7OwnerID,
		"selected Account state: unrecognized stored status or role",
		"does not satisfy actual target schema",
	} {
		if !strings.Contains(res.Stdout, want) {
			t.Errorf("stdout missing %q:\n%s", want, res.Stdout)
		}
	}
	if strings.Contains(res.Stdout, "PRIVATE") || strings.Contains(res.Stdout, "operator@example.com") || strings.ContainsRune(res.Stdout, '\x1b') {
		t.Fatalf("malformed Account state escaped diagnostic safety:\n%s", res.Stdout)
	}
	if after := snapshotDirectory(t, w.Dir); after != before {
		t.Fatal("malformed Account state preflight changed the source or created an artifact")
	}
}

func TestAccountsMigrateOwnerDryRunKeepsSQLiteTemporaryStorageInMemory(t *testing.T) {
	w := harness.NewWorkdir(t)
	harness.SeedV7Journal(t, w.JournalPath())
	tempDir := w.Path("sqlite-temp")
	if err := os.Mkdir(tempDir, 0o700); err != nil {
		t.Fatal(err)
	}
	before := snapshotDirectoryMetadata(t, tempDir)
	beforeInfo, err := os.Stat(tempDir)
	if err != nil {
		t.Fatal(err)
	}
	res := w.RunRawEnv(t, map[string]string{"SQLITE_TMPDIR": tempDir, "TMPDIR": tempDir}, "", 0,
		"accounts", "migrate-owner", "--user", harness.V7OwnerID,
		"--backup", w.Path("backup.db"), "--dry-run")
	if res.ExitCode != 0 {
		t.Fatalf("memory-temp preflight exit=%d\nstdout:\n%s\nstderr:\n%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	afterInfo, err := os.Stat(tempDir)
	if err != nil {
		t.Fatal(err)
	}
	if after := snapshotDirectoryMetadata(t, tempDir); after != before || !afterInfo.ModTime().Equal(beforeInfo.ModTime()) {
		t.Fatalf("SQLite touched the monitored temporary directory\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestAccountsMigrateOwnerDryRunReportsSafeRecordBlockers(t *testing.T) {
	w := harness.NewWorkdir(t)
	harness.SeedV7Journal(t, w.JournalPath())
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	if _, err := db.Exec("PRAGMA foreign_keys = OFF"); err != nil {
		t.Fatal(err)
	}
	statements := []string{
		`INSERT INTO suggestions (run_id,item_id,name,buy_price,sell_price,qty,net_unit,e_profit,p_buy,p_sell,q,horizon_hours)
		 VALUES (999,999,'PRIVATE ITEM NAME',1,2,1,1,1,0.5,0.5,0.5,1)`,
		`INSERT INTO suggestions (run_id,item_id,name,buy_price,sell_price,qty,net_unit,e_profit,p_buy,p_sell,q,horizon_hours)
		 VALUES (1750000000,998,'PRIVATE PROBABILITY ITEM',1,2,1,1,1,1.5,0.5,0.5,1)`,
		`INSERT INTO decisions (decided_at,run_id,item_id,action,buy,sell,qty,net_unit,offer_uuid,decision_id)
		 VALUES (1,999,999,'accept',1,2,1,1,'missing-decision-offer','33333333-3333-4333-8333-333333333333')`,
		`INSERT INTO ge_offers (uuid,item_id,item_name,is_buy,price,qty_filled,qty_total,state,imported_at)
		 VALUES ('negative-price',999,'PRIVATE NEGATIVE ITEM',1,-1,0,1,'BUYING',1)`,
		`INSERT INTO ge_offer_observations (event_id,offer_uuid,offer_seq,observed_at_ms,qty_filled,state,kind,imported_at)
		 VALUES ('orphan-observation','missing-observation-offer',0,1,0,'BUYING','snapshot',1)`,
		`INSERT INTO flip_overrides (uuid,override,updated_at) VALUES ('orphan-override','not_flip',1)`,
		`INSERT INTO notified_fills (uuid,notified_at) VALUES ('orphan-notification',1)`,
		`INSERT INTO decisions (decided_at,run_id,item_id,action,buy,sell,qty,net_unit,decision_id)
		 VALUES (1,1750000000,999,'accept',1,2,1,1,'malformed-unique-id')`,
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed blocking row: %v", err)
		}
	}
	before := snapshotDirectory(t, w.Dir)
	res := w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--user", harness.V7OwnerID,
		"--backup", w.Path("backup.db"), "--dry-run")
	if res.ExitCode == 0 {
		t.Fatalf("expected blockers\nstdout:\n%s", res.Stdout)
	}
	for _, want := range []string{
		"table=suggestions key=(run_id=999,item_id=999) reason=missing run parent",
		"table=decisions key=rowid=3 reason=missing run parent",
		"table=decisions key=rowid=3 reason=Decision-to-Offer link has no Offer parent",
		"table=ge_offer_observations key=orphan-observation reason=missing Offer parent",
		"table=flip_overrides key=orphan-override reason=missing Offer parent",
		"table=notified_fills key=orphan-notification reason=missing Offer parent",
		"table=ge_offers key=negative-price reason=price violates target nonnegative constraint",
		"table=suggestions key=(run_id=1750000000,item_id=998) reason=does not satisfy actual target schema: CHECK constraint failed: p_buy BETWEEN 0 AND 1",
		"unique nonmissing decision_id is not a valid hyphenated UUID",
		"repair workflow: export the identified rows, repair only a copy",
	} {
		if !strings.Contains(res.Stdout, want) {
			t.Errorf("stdout missing %q:\n%s", want, res.Stdout)
		}
	}
	if strings.Contains(res.Stdout, "PRIVATE") {
		t.Fatalf("diagnostic leaked unrestricted personal field values:\n%s", res.Stdout)
	}
	if after := snapshotDirectory(t, w.Dir); after != before {
		t.Fatalf("blocked dry-run changed filesystem\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestAccountsMigrateOwnerDryRunDoesNotRenderUnrestrictedIdentifierText(t *testing.T) {
	w := harness.NewWorkdir(t)
	harness.SeedV7Journal(t, w.JournalPath())
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	hostile := "PRIVATE\n\x1b[31moperator@example.com"
	if _, err := db.Exec(`INSERT INTO flip_overrides (uuid,override,updated_at) VALUES (?,'not_flip',1)`, hostile); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := db.Exec(`INSERT INTO decisions
			(decided_at,run_id,item_id,action,buy,sell,qty,net_unit,decision_id)
			VALUES (?,?,?,?,?,?,?,?,?)`, 1750000060000+int64(i), 1750000000, 700+i,
			"skip", 1, 2, 1, 1.0, hostile); err != nil {
			t.Fatal(err)
		}
	}
	before := snapshotDirectory(t, w.Dir)
	res := w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--user", harness.V7OwnerID,
		"--backup", w.Path("backup.db"), "--dry-run")
	if res.ExitCode == 0 {
		t.Fatalf("orphan key should block migration:\n%s", res.Stdout)
	}
	if strings.Contains(res.Stdout, "PRIVATE") || strings.Contains(res.Stdout, "operator@example.com") || strings.ContainsRune(res.Stdout, '\x1b') {
		t.Fatalf("diagnostic rendered unrestricted identifier text:\n%s", res.Stdout)
	}
	if got := strings.Count(res.Stdout, "sha256:"); got < 3 {
		t.Fatalf("safe digest references=%d, want at least 3:\n%s", got, res.Stdout)
	}
	if got := strings.Count(res.Stdout, "reason=duplicate"); got != 2 {
		t.Fatalf("duplicate remaps=%d, want 2:\n%s", got, res.Stdout)
	}
	if after := snapshotDirectory(t, w.Dir); after != before {
		t.Fatal("safe diagnostic preflight changed the source or created an artifact")
	}
}

func TestAccountsMigrateOwnerDryRunRejectsDestinationAliasAndUnavailableLocation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		backup func(*harness.Workdir) string
		setup  func(*testing.T, string)
		want   string
	}{
		{"source alias", func(w *harness.Workdir) string { return w.JournalPath() }, nil, "destination aliases the source journal"},
		{"source WAL sidecar", func(w *harness.Workdir) string { return w.JournalPath() + "-wal" }, nil, "reserved SQLite source sidecar"},
		{"source SHM sidecar", func(w *harness.Workdir) string { return w.JournalPath() + "-shm" }, nil, "reserved SQLite source sidecar"},
		{"source rollback sidecar", func(w *harness.Workdir) string { return w.JournalPath() + "-journal" }, nil, "reserved SQLite source sidecar"},
		{"source sidecar through symlinked parent", func(w *harness.Workdir) string {
			return w.Path("source-link", "journal.db-wal")
		}, func(t *testing.T, backup string) {
			root := filepath.Dir(filepath.Dir(backup))
			if err := os.Symlink(filepath.Join(root, "data"), filepath.Dir(backup)); err != nil {
				t.Fatal(err)
			}
		}, "reserved SQLite source sidecar"},
		{"unavailable parent", func(w *harness.Workdir) string { return w.Path("missing", "backup.db") }, nil, "parent directory is unavailable"},
		{"existing report", func(w *harness.Workdir) string { return w.Path("backup.db") }, func(t *testing.T, backup string) {
			if err := os.WriteFile(backup+".conversion-report.json", []byte("existing"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "destination already exists"},
		{"existing backup WAL", func(w *harness.Workdir) string { return w.Path("backup.db") }, func(t *testing.T, backup string) {
			if err := os.WriteFile(backup+"-wal", []byte("existing"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "backup SQLite sidecar already exists"},
		{"existing backup SHM", func(w *harness.Workdir) string { return w.Path("backup.db") }, func(t *testing.T, backup string) {
			if err := os.WriteFile(backup+"-shm", []byte("existing"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "backup SQLite sidecar already exists"},
		{"existing backup rollback journal", func(w *harness.Workdir) string { return w.Path("backup.db") }, func(t *testing.T, backup string) {
			if err := os.WriteFile(backup+"-journal", []byte("existing"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "backup SQLite sidecar already exists"},
		{"unsafe shared parent", func(w *harness.Workdir) string { return w.Path("shared", "backup.db") }, func(t *testing.T, backup string) {
			parent := filepath.Dir(backup)
			if err := os.MkdirAll(parent, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(parent, 0o777); err != nil {
				t.Fatal(err)
			}
		}, "parent directory is unsafe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := harness.NewWorkdir(t)
			harness.SeedV7Journal(t, w.JournalPath())
			backup := tc.backup(w)
			if tc.setup != nil {
				tc.setup(t, backup)
			}
			before := snapshotDirectory(t, w.Dir)
			res := w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--user", harness.V7OwnerID,
				"--backup", backup, "--dry-run")
			if res.ExitCode == 0 || !strings.Contains(res.Stdout+res.Stderr, tc.want) {
				t.Fatalf("want %q\nexit=%d\nstdout:\n%s\nstderr:\n%s", tc.want, res.ExitCode, res.Stdout, res.Stderr)
			}
			if after := snapshotDirectory(t, w.Dir); after != before {
				t.Fatalf("destination refusal changed filesystem\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

func TestAccountsMigrateOwnerDryRunDoesNotCreateAMissingSource(t *testing.T) {
	w := harness.NewWorkdir(t)
	before := snapshotDirectory(t, w.Dir)
	res := w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--user", harness.V7OwnerID,
		"--backup", w.Path("backup.db"), "--dry-run")
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "source journal does not exist") {
		t.Fatalf("missing source response\nexit=%d\nstdout:\n%s\nstderr:\n%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if after := snapshotDirectory(t, w.Dir); after != before {
		t.Fatalf("missing-source preflight created a file\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestAccountsMigrateOwnerDryRunPlansEveryDuplicateAndMissingDecisionID(t *testing.T) {
	w := harness.NewWorkdir(t)
	harness.SeedV7Journal(t, w.JournalPath())
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	duplicate := "44444444-4444-4444-8444-444444444444"
	for i := 0; i < 2; i++ {
		if _, err := db.Exec(`INSERT INTO decisions
			(decided_at,run_id,item_id,action,buy,sell,qty,net_unit,decision_id)
			VALUES (?,?,?,?,?,?,?,?,?)`, 1750000060000+int64(i), 1750000000, 600+i,
			"skip", 1, 2, 1, 1.0, duplicate); err != nil {
			t.Fatal(err)
		}
	}
	before := snapshotDirectory(t, w.Dir)
	res := w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--user", harness.V7OwnerID,
		"--backup", w.Path("backup.db"), "--dry-run")
	if res.ExitCode != 0 {
		t.Fatalf("duplicate and missing ids should be remappable\nstdout:\n%s\nstderr:\n%s", res.Stdout, res.Stderr)
	}
	if got := strings.Count(res.Stdout, "reason=duplicate"); got != 2 {
		t.Errorf("duplicate remaps=%d, want 2 (every row in the group)\n%s", got, res.Stdout)
	}
	if got := strings.Count(res.Stdout, "reason=missing"); got != 1 {
		t.Errorf("missing remaps=%d, want 1\n%s", got, res.Stdout)
	}
	if got := strings.Count(res.Stdout, "new_id="); got != 3 {
		t.Errorf("fresh UUID plans=%d, want 3\n%s", got, res.Stdout)
	}
	if after := snapshotDirectory(t, w.Dir); after != before {
		t.Fatal("Decision ID planning changed the source or created an artifact")
	}
}

func TestAccountsMigrateOwnerDryRunStorageAllowanceGrowsWithMappingReport(t *testing.T) {
	w := harness.NewWorkdir(t)
	harness.SeedV7Journal(t, w.JournalPath())
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	const extraMissingIDs = 20
	for i := 0; i < extraMissingIDs; i++ {
		if _, err := db.Exec(`INSERT INTO decisions
			(decided_at,run_id,item_id,action,buy,sell,qty,net_unit)
			VALUES (?,?,?,?,?,?,?,?)`, 1750000060000+int64(i), 1750000000, 800+i,
			"skip", 1, 2, 1, 1.0); err != nil {
			t.Fatal(err)
		}
	}
	before := snapshotDirectory(t, w.Dir)
	res := w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--user", harness.V7OwnerID,
		"--backup", w.Path("backup.db"), "--dry-run")
	if res.ExitCode != 0 {
		t.Fatalf("mapping-heavy preflight should be valid\nstdout:\n%s\nstderr:\n%s", res.Stdout, res.Stderr)
	}
	// The fixture has two run mappings and one pre-existing missing Decision
	// ID. Every additional missing ID must reserve its own bounded report row.
	wantAllowance := uint64(1<<20) + uint64(2+1+extraMissingIDs)*512
	if !strings.Contains(res.Stdout, fmt.Sprintf("external report allowance bytes: %d", wantAllowance)) {
		t.Fatalf("mapping report allowance did not grow per mapping; want %d:\n%s", wantAllowance, res.Stdout)
	}
	if after := snapshotDirectory(t, w.Dir); after != before {
		t.Fatal("mapping-heavy storage preflight changed the source or created an artifact")
	}
}

func TestAccountsMigrateOwnerDryRunRetainsUppercaseHyphenatedDecisionUUID(t *testing.T) {
	w := harness.NewWorkdir(t)
	harness.SeedV7Journal(t, w.JournalPath())
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	const uppercase = "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA"
	if _, err := db.Exec(`INSERT INTO decisions
		(decided_at,run_id,item_id,action,buy,sell,qty,net_unit,decision_id)
		VALUES (1750000060000,1750000000,600,'skip',1,2,1,1,?)`, uppercase); err != nil {
		t.Fatal(err)
	}
	res := w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--user", harness.V7OwnerID,
		"--backup", w.Path("backup.db"), "--dry-run")
	if res.ExitCode != 0 {
		t.Fatalf("uppercase UUID should be retained\nstdout:\n%s\nstderr:\n%s", res.Stdout, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "Decision IDs: total=3 retained=2 fresh=1") {
		t.Fatalf("uppercase UUID was not retained:\n%s", res.Stdout)
	}
	if !strings.Contains(res.Stdout, "Decision UUID allocations are dry-run previews") {
		t.Fatalf("UUID allocation plan was not identified as a preview:\n%s", res.Stdout)
	}
}

func TestAccountsMigrateOwnerDryRunRecoversOnlyIndependentlyProvenScoreTimes(t *testing.T) {
	w := harness.NewWorkdir(t)
	harness.SeedV7Journal(t, w.JournalPath())
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	for _, table := range []string{"suggestions", "decisions", "ge_offer_observations", "flip_overrides", "notified_fills", "ge_offers", "runs"} {
		if _, err := db.Exec(`DELETE FROM "` + table + `"`); err != nil {
			t.Fatalf("clear %s: %v", table, err)
		}
	}
	configs := []struct {
		runID      int64
		horizon    float64
		gitSHA     string
		semantics  int64
		suggestion bool
	}{
		{1800000000, 0.25, "score-fixture", 14, true}, // complete scheduler tick, tier index 0
		{1800000001, 0.5, "score-fixture", 14, true},  // complete scheduler tick, tier index 1
		{1900000001, 0.5, "score-fixture", 14, false}, // looks offset, but its tier-0 sibling is absent
		{2000000000, 0.25, "revision-a", 14, true},    // adjacent/config-matching, but code differs
		{2000000001, 0.5, "revision-b", 14, true},
		{2100000000, 0.25, "score-fixture", 14, true}, // adjacent/config-matching, but semantics differ
		{2100000001, 0.5, "score-fixture", 15, true},
		{2200000000, 0.25, "score-fixture", 14, true}, // complete config group, but one run has no Suggestion evidence
		{2200000001, 0.5, "score-fixture", 14, false},
	}
	for _, row := range configs {
		config := fmt.Sprintf(`{"trade_horizon_minutes":[30,60],"default_trade_horizon_minutes":30,"horizon_hours":%g,"sell_window_hours":%g,"available_gold":5000000}`, row.horizon, row.horizon)
		if _, err := db.Exec(`INSERT INTO runs (run_id,git_sha,semantics,config_json) VALUES (?,?,?,?)`, row.runID, row.gitSHA, row.semantics, config); err != nil {
			t.Fatal(err)
		}
		if row.suggestion {
			if _, err := db.Exec(`INSERT INTO suggestions
				(run_id,item_id,name,buy_price,sell_price,qty,net_unit,e_profit,p_buy,p_sell,q,horizon_hours,sell_window_hours)
				VALUES (?,?,?,1,2,1,1,1,0.5,0.5,0.5,?,?)`, row.runID, row.runID, "score evidence", row.horizon, row.horizon); err != nil {
				t.Fatal(err)
			}
		}
	}
	res := w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--user", harness.V7OwnerID,
		"--backup", w.Path("backup.db"), "--dry-run")
	if res.ExitCode != 0 {
		t.Fatalf("score-time fixture should be valid\nstdout:\n%s\nstderr:\n%s", res.Stdout, res.Stderr)
	}
	for _, want := range []string{
		"old_run_id=1800000000 new_run_id=1 created_at_ms=1800000000000 score_generated_at_ms=1800000000000 evidence=established_tick_tier_group",
		"old_run_id=1800000001 new_run_id=2 created_at_ms=1800000001000 score_generated_at_ms=1800000000000 evidence=established_tick_tier_group",
		"old_run_id=1900000001 new_run_id=3 created_at_ms=1900000001000 score_generated_at_ms=unknown evidence=none",
		"old_run_id=2000000000 new_run_id=4 created_at_ms=2000000000000 score_generated_at_ms=unknown evidence=none",
		"old_run_id=2000000001 new_run_id=5 created_at_ms=2000000001000 score_generated_at_ms=unknown evidence=none",
		"old_run_id=2100000000 new_run_id=6 created_at_ms=2100000000000 score_generated_at_ms=unknown evidence=none",
		"old_run_id=2100000001 new_run_id=7 created_at_ms=2100000001000 score_generated_at_ms=unknown evidence=none",
		"old_run_id=2200000000 new_run_id=8 created_at_ms=2200000000000 score_generated_at_ms=unknown evidence=none",
		"old_run_id=2200000001 new_run_id=9 created_at_ms=2200000001000 score_generated_at_ms=unknown evidence=none",
	} {
		if !strings.Contains(res.Stdout, want) {
			t.Errorf("stdout missing %q:\n%s", want, res.Stdout)
		}
	}
}

func TestAccountsMigrateOwnerDryRunBlocksTimestampOverflow(t *testing.T) {
	w := harness.NewWorkdir(t)
	harness.SeedV7Journal(t, w.JournalPath())
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	const overflowingSeconds = int64(9223372036854776)
	if _, err := db.Exec(`INSERT INTO runs (run_id,git_sha,semantics,config_json) VALUES (?,'overflow',14,'{}')`, overflowingSeconds); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE runs SET config_json='not-json' WHERE run_id=?`, overflowingSeconds); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ge_offers (uuid,item_id,item_name,is_buy,price,qty_filled,qty_total,state,imported_at)
		VALUES ('overflow-offer',1,'PRIVATE',2,1,0,1,'BUYING',?)`, overflowingSeconds); err != nil {
		t.Fatal(err)
	}
	res := w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--user", harness.V7OwnerID,
		"--backup", w.Path("backup.db"), "--dry-run")
	if res.ExitCode == 0 {
		t.Fatal("timestamp overflow was accepted")
	}
	for _, want := range []string{
		"run_id cannot be converted to created_at_ms without overflow",
		"imported_at cannot be converted from seconds to milliseconds",
		"CHECK constraint failed: json_valid(config_json)",
		"CHECK constraint failed: is_buy IN (0, 1)",
	} {
		if !strings.Contains(res.Stdout, want) {
			t.Errorf("stdout missing %q:\n%s", want, res.Stdout)
		}
	}
}

func TestAccountsMigrateOwnerDryRunBlocksInsufficientStorageWithoutWriting(t *testing.T) {
	w := harness.NewWorkdir(t)
	harness.SeedV7Journal(t, w.JournalPath())
	var fs unix.Statfs_t
	if err := unix.Statfs(w.Dir, &fs); err != nil {
		t.Fatal(err)
	}
	available := uint64(fs.Bavail) * uint64(fs.Bsize)
	// The same-filesystem plan must hold both the source-sized backup and a
	// source-sized rollback allowance even when the simulated target itself
	// is tiny, so a source just over half of free space must be blocked.
	sparseSize := available/2 + 2<<20
	if sparseSize > uint64(^uint64(0)>>1) {
		t.Skip("filesystem size exceeds sparse-file test range")
	}
	if err := os.Truncate(w.JournalPath(), int64(sparseSize)); err != nil {
		t.Fatalf("extend sparse source: %v", err)
	}
	before := snapshotDirectoryMetadata(t, w.Dir)
	backup := w.Path("backup.db")
	res := w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--user", harness.V7OwnerID,
		"--backup", backup, "--dry-run")
	if res.ExitCode == 0 || !strings.Contains(res.Stdout, "insufficient free storage") {
		t.Fatalf("insufficient storage was not blocked\nexit=%d\nstdout:\n%s\nstderr:\n%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if after := snapshotDirectoryMetadata(t, w.Dir); after != before {
		t.Fatalf("storage preflight changed the filesystem\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func snapshotDirectoryMetadata(t *testing.T, root string) string {
	t.Helper()
	var lines []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		lines = append(lines, fmt.Sprintf("%s %s %d %d", rel, info.Mode(), info.Size(), info.ModTime().UnixNano()))
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot metadata %s: %v", root, err)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func snapshotDirectory(t *testing.T, root string) string {
	t.Helper()
	var lines []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			lines = append(lines, rel+"/")
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			lines = append(lines, fmt.Sprintf("%s -> %s", rel, target))
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		lines = append(lines, fmt.Sprintf("%s %x", rel, sha256.Sum256(body)))
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}
