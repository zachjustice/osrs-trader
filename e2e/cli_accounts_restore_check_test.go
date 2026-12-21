package e2e

// `flip accounts restore-check` against the compiled binary: a backup taken
// before an Account was deleted is restored with the receipts carried by a
// backup taken after, and a `flip web` serving the checked copy refuses the
// deleted Account and every credential the backup held. Every refusal leaves
// the destination absent and the artifacts unchanged.

import (
	"bytes"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

const (
	restoreUserA  = "38400000-0000-4000-8000-00000000000a"
	restoreUserB  = "38400000-0000-4000-8000-00000000000b"
	restoreEmailA = "restore-deleted-a@example.com"
	restoreEmailB = "restore-kept-b@example.com"
)

func TestCompiledRestoreCheckKeepsDeletedAccountsAndRetiredCredentialsGone(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedDeletionAccount(t, w, restoreUserA, restoreEmailA, "user")
	seedDeletionAccount(t, w, restoreUserB, restoreEmailB, "admin")
	w.SeedMarket(t, []harness.FiveMinuteRow{{TS: 1_700_000_000, ItemID: 560, HighPriceVolume: 5, LowPriceVolume: 5}})
	now := time.Now().UnixMilli()
	resetA := seedResetAction(t, w, restoreUserA, now, now+3_600_000)
	resetB := seedResetAction(t, w, restoreUserB, now, now+3_600_000)

	addr := harness.FreeLoopbackAddr(t)
	certFile, _ := harness.WriteSelfSignedCert(t, t.TempDir(), "127.0.0.1")
	stripe := startFakeStripe(t, "https://"+addr+"/api/billing/stripe-webhook", certFile)
	env := map[string]string{
		"FLIP_WEB_ORIGIN": "https://" + addr, "FLIP_STRIPE_SECRET_KEY": "sk_test_flip",
		"FLIP_STRIPE_WEBHOOK_SECRET": "whsec_test_flip", "FLIP_STRIPE_PRODUCT_ID": "prod_test_flip",
		"FLIP_STRIPE_PRICE_MONTHLY": "price_test_monthly", "FLIP_STRIPE_PRICE_ANNUAL": "price_test_annual",
		"FLIP_STRIPE_API_BASE": stripe.url,
	}
	proc := w.StartWebAt(t, addr, nil)
	browserA, browserB := signedInBrowser(t, proc, restoreEmailA), signedInBrowser(t, proc, restoreEmailB)
	pluginA := connectPluginFrom(t, proc, browserA, pluginBearerRequest{email: restoreEmailA})
	pluginB := connectPluginFrom(t, proc, browserB, pluginBearerRequest{email: restoreEmailB})
	proc.Stop()
	secrets := []string{restoreUserA, restoreUserB, restoreEmailA, restoreEmailB, loginFixtureHash, resetA, resetB,
		pluginA.AccessToken, pluginA.RefreshToken, pluginB.AccessToken, pluginB.RefreshToken}

	// Each command runs at the real time it starts, so the backups, the
	// deletion and the check are ordered as an operator would run them.
	run := func(args ...string) harness.Result {
		t.Helper()
		return w.RunRawEnv(t, env, "", float64(time.Now().UnixMilli())/1000, args...)
	}
	keys := t.TempDir()
	identity, recipient := ageKeygen(t, keys, "identity.txt")
	wrongIdentity, _ := ageKeygen(t, keys, "wrong.txt")
	if raw, err := os.ReadFile(identity); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "AGE-SECRET-KEY-") {
				secrets = append(secrets, line)
			}
		}
	}
	recipients := filepath.Join(keys, "recipients.txt")
	if err := os.WriteFile(recipients, []byte(recipient+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ledger := filepath.Join(t.TempDir(), "deletion-ledger.json")
	if got := run("accounts", "deletion-ledger", "init", "--ledger", ledger); got.ExitCode != 0 {
		t.Fatalf("init ledger: %s%s", got.Stdout, got.Stderr)
	}
	backups := t.TempDir()
	backup := func(receipts string) string {
		t.Helper()
		res := run("journal", "backup", "--ledger", ledger, "--recipients", recipients, "--out", backups)
		m := backupLine.FindStringSubmatch(res.Stdout)
		if res.ExitCode != 0 || m == nil || m[4] != receipts {
			t.Fatalf("backup: exit=%d %s%s; want %s deletion receipt(s)", res.ExitCode, res.Stdout, res.Stderr, receipts)
		}
		return m[1]
	}

	// The hourly backup before the deletion, then the deletion checklist's
	// backup after it.
	before := backup("0")
	form := url.Values{"metadata[flip_account]": {restoreUserA}}
	req, err := http.NewRequest(http.MethodPost, stripe.url+"/v1/customers", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer sk_test_flip")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create post-snapshot Customer: %d", resp.StatusCode)
	}
	if got := run("accounts", "delete", "--user", restoreUserA, "--confirm", restoreUserA, "--ledger", ledger); got.ExitCode != 0 || !strings.Contains(got.Stdout, "Erased Account") {
		t.Fatalf("delete: exit=%d %s%s", got.ExitCode, got.Stdout, got.Stderr)
	}
	after := backup("1")
	beforeBytes, afterBytes := artifactBytes(t, before), artifactBytes(t, after)
	live := journalDump(t, w.JournalPath(), "")

	restored := harness.NewWorkdir(t)
	destination := restored.JournalPath()
	if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	truncated := filepath.Join(scratch, "truncated.age")
	if err := os.WriteFile(truncated, beforeBytes[:len(beforeBytes)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	unreadable := filepath.Join(scratch, "unreadable.age")
	if err := os.WriteFile(unreadable, append(bytes.Clone(afterBytes[:200]), make([]byte, 64)...), 0o600); err != nil {
		t.Fatal(err)
	}
	truncatedReceipts := filepath.Join(scratch, "truncated-receipts.age")
	if err := os.WriteFile(truncatedReceipts, afterBytes[:len(afterBytes)-100], 0o600); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(scratch, "existing.db")
	if err := os.WriteFile(existing, []byte("an existing journal"), 0o600); err != nil {
		t.Fatal(err)
	}
	restoreCheck := func(backup, receipts, identity, destination string) []string {
		args := []string{"accounts", "restore-check", "--backup", backup, "--receipts-from", receipts, "--destination", destination}
		if identity != "" {
			args = append(args, "--identity", identity)
		}
		return args
	}
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"existing destination":       {restoreCheck(before, after, identity, existing), "--destination already exists"},
		"no identity":                {restoreCheck(before, after, "", destination), "--identity is required"},
		"wrong identity":             {restoreCheck(before, after, wrongIdentity, destination), "--identity does not decrypt it"},
		"corrupt backup":             {restoreCheck(truncated, after, identity, destination), "--backup: not a complete, readable backup artifact"},
		"unreadable receipts source": {restoreCheck(before, unreadable, identity, destination), "--receipts-from: not a complete, readable backup artifact"},
		"truncated after receipts":   {restoreCheck(before, truncatedReceipts, identity, destination), "--receipts-from: not a complete, readable backup artifact"},
		"older receipts source":      {restoreCheck(after, before, identity, destination), "--receipts-from was taken at"},
	} {
		got := run(tc.args...)
		if got.ExitCode == 0 || !strings.Contains(got.Stderr, tc.want) {
			t.Errorf("%s: exit=%d, want %q\n%s%s", name, got.ExitCode, tc.want, got.Stdout, got.Stderr)
		}
		if strings.Contains(got.Stdout, "Restored copy written") || strings.Contains(got.Stderr, "publication uncertain") {
			t.Errorf("%s: refusal misreported publication: %s%s", name, got.Stdout, got.Stderr)
		}
		for _, s := range secrets {
			if strings.Contains(got.Stdout+got.Stderr, s) {
				t.Errorf("%s: output names a personal or secret value", name)
			}
		}
		if _, err := os.Lstat(destination); !os.IsNotExist(err) {
			t.Fatalf("%s: destination exists after a refusal: %v", name, err)
		}
		if left, _ := filepath.Glob(filepath.Join(filepath.Dir(destination), ".restore-check-*")); len(left) != 0 {
			t.Errorf("%s: private directory left behind: %v", name, left)
		}
		if !bytes.Equal(artifactBytes(t, before), beforeBytes) || !bytes.Equal(artifactBytes(t, after), afterBytes) {
			t.Fatalf("%s: a refusal changed a backup artifact", name)
		}
		if string(artifactBytes(t, existing)) != "an existing journal" {
			t.Fatalf("%s: a refusal changed an existing file", name)
		}
	}
	if journalDump(t, w.JournalPath(), "") != live {
		t.Fatal("restore-check touched the serving journal")
	}
	stripe.post("/_fake/fail", `{"operation":"GET /v1/customers","count":1}`)
	if got := run(restoreCheck(before, after, identity, destination)...); got.ExitCode == 0 || !strings.Contains(got.Stderr, "cannot verify Stripe Customers") {
		t.Fatalf("failed Stripe lookup: exit=%d %s%s", got.ExitCode, got.Stdout, got.Stderr)
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("failed Stripe lookup wrote destination: %v", err)
	}

	checked := run(restoreCheck(before, after, identity, destination)...)
	if checked.ExitCode != 0 {
		t.Fatalf("restore-check: exit=%d\n%s%s", checked.ExitCode, checked.Stdout, checked.Stderr)
	}
	for _, want := range []string{
		"Receipts: 1 Deletion receipt(s) from the receipts source",
		"Reapplied 1 receipt(s): 1 Account(s) erased, 0 already absent",
		"Retired credentials: 1 Browser session(s), 1 Plugin session(s)",
		"1 Account action(s).",
		"0 Account(s) eligible for a fresh password reset, 1 closed.",
		"Checks passed: integrity, foreign keys, schema version",
		"Restored copy written to " + destination,
	} {
		if !strings.Contains(checked.Stdout, want) {
			t.Errorf("report lacks %q:\n%s", want, checked.Stdout)
		}
	}
	for _, s := range secrets {
		if strings.Contains(checked.Stdout+checked.Stderr, s) {
			t.Errorf("report names a personal or secret value %q", s)
		}
	}
	if !bytes.Equal(artifactBytes(t, before), beforeBytes) || !bytes.Equal(artifactBytes(t, after), afterBytes) {
		t.Fatal("restore-check changed a backup artifact")
	}
	if n := journalInt(t, destination, `SELECT count(*) FROM billing_cancellations`); n != 1 {
		t.Fatalf("post-snapshot Customer has %d Cancellation obligations, want 1", n)
	}

	// A rebuilt host restores the ledger from the newest encrypted artifact,
	// then its next backup must still protect an older retained snapshot.
	recovered := harness.NewWorkdir(t)
	recovered.WriteConfig(t, harness.Config{})
	if err := os.MkdirAll(filepath.Dir(recovered.JournalPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	checkedJournal, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recovered.JournalPath(), checkedJournal, 0o600); err != nil {
		t.Fatal(err)
	}
	_, members := ageDecryptMembers(t, after, identity)
	recoveredLedger := filepath.Join(t.TempDir(), "ledger.json")
	if err := os.WriteFile(recoveredLedger, members["deletion-ledger.json"], 0o600); err != nil {
		t.Fatal(err)
	}
	newBackup := recovered.RunRawEnv(t, env, "", float64(time.Now().UnixMilli())/1000,
		"journal", "backup", "--ledger", recoveredLedger, "--recipients", recipients, "--out", backups)
	newBackupLine := backupLine.FindStringSubmatch(newBackup.Stdout)
	if newBackup.ExitCode != 0 || newBackupLine == nil || newBackupLine[4] != "1" {
		t.Fatalf("backup after recovery: exit=%d %s%s", newBackup.ExitCode, newBackup.Stdout, newBackup.Stderr)
	}
	postRecoveryCheck := filepath.Join(t.TempDir(), "post-recovery.db")
	if got := run("accounts", "restore-check", "--backup", newBackupLine[1], "--identity", identity,
		"--destination", postRecoveryCheck); got.ExitCode != 0 ||
		!strings.Contains(got.Stdout, "Receipts: 1 Deletion receipt(s) from the backup itself") ||
		!strings.Contains(got.Stdout, "Checks passed: integrity, foreign keys, schema version") {
		t.Fatalf("post-recovery backup check: exit=%d %s%s", got.ExitCode, got.Stdout, got.Stderr)
	}
	if n := journalInt(t, postRecoveryCheck, `SELECT count(*) FROM users WHERE user_id=?`, restoreUserA); n != 0 {
		t.Fatalf("post-recovery backup retained deleted Account: %d", n)
	}
	rehearsal := filepath.Join(t.TempDir(), "older-restored.db")
	if got := run(restoreCheck(before, newBackupLine[1], identity, rehearsal)...); got.ExitCode != 0 ||
		!strings.Contains(got.Stdout, "Reapplied 1 receipt(s): 1 Account(s) erased") {
		t.Fatalf("older restore with post-recovery receipts: exit=%d %s%s", got.ExitCode, got.Stdout, got.Stderr)
	}
	if n := journalInt(t, rehearsal, `SELECT count(*) FROM users WHERE user_id=?`, restoreUserA); n != 0 {
		t.Fatalf("older restore with post-recovery receipts retained deleted Account: %d", n)
	}

	// The checked copy, served: the deleted Account and every credential the
	// backup held are refused. Receipts alone cannot authorize recovery.
	smtp := harness.StartMailServer(t, restored.Dir)
	proc = restored.StartWebAt(t, addr, smtp.MailEnv(mailOrigin))
	if got := meStatus(t, browserA, proc.BaseURL); got != http.StatusUnauthorized {
		t.Errorf("deleted Account's Browser session = %d", got)
	}
	if got := meStatus(t, browserB, proc.BaseURL); got != http.StatusUnauthorized {
		t.Errorf("kept Account's restored Browser session = %d", got)
	}
	for name, plugin := range map[string]tokenSuccessBody{"deleted": pluginA, "kept": pluginB} {
		if got, body := pluginCall(t, proc.BaseURL, plugin.AccessToken, http.MethodGet, "/api/me", ""); got != http.StatusUnauthorized {
			t.Errorf("%s Account's restored Plugin access token = %d %s", name, got, body)
		}
		if got, body := refreshPlugin(t, proc, plugin.RefreshToken); got != http.StatusBadRequest || !strings.Contains(body, "invalid_grant") {
			t.Errorf("%s Account's restored refresh token = %d %s", name, got, body)
		}
	}
	for name, token := range map[string]string{"deleted": resetA, "kept": resetB} {
		resp := e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/password/reset", resetBody(token, "a brand new password for "+name))
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("%s Account's restored action link = %d %s", name, resp.StatusCode, body)
		}
	}
	if resp := e2eLoginClient(t, independentWebClient(t), proc.BaseURL, restoreEmailA, loginFixturePassword); resp.StatusCode == http.StatusOK {
		t.Error("the deleted Account signed in to the restored copy")
	} else {
		readAndClose(t, resp)
	}
	assertRecoveryClosed(t, proc, restoreEmailB)
	proc.Stop()
	smtp.AssertNoMoreMessages(0)
}

func assertRecoveryClosed(t *testing.T, proc *harness.WebProcess, email string) {
	t.Helper()
	client := independentWebClient(t)
	resp := e2eLoginClient(t, client, proc.BaseURL, email, loginFixturePassword)
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("backup password was usable: %d %s", resp.StatusCode, body)
	}
	resp = e2ePostJSON(t, client, proc.BaseURL, "/api/auth/password/reset-request", resetRequestBody(email))
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("closed Account reset response = %d %s", resp.StatusCode, body)
	}
}

func TestCompiledRestoreRequiresCurrentIdentity(t *testing.T) {
	w := seedEmailChangeWorkdir(t)
	seedLoginFixture(t, w, restoreUserB, restoreEmailB, "active", true)
	keys := t.TempDir()
	identity, recipient := ageKeygen(t, keys, "identity.txt")
	recipients := filepath.Join(keys, "recipients.txt")
	if err := os.WriteFile(recipients, []byte(recipient+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) harness.Result {
		return w.RunRaw(t, "", float64(time.Now().UnixMilli())/1000, args...)
	}
	ledger := backupLedger(t)
	backup := run("journal", "backup", "--ledger", ledger, "--recipients", recipients, "--out", t.TempDir())
	meta := backupLine.FindStringSubmatch(backup.Stdout)
	if backup.ExitCode != 0 || meta == nil {
		t.Fatalf("backup: %s%s", backup.Stdout, backup.Stderr)
	}
	snapshot := filepath.Join(t.TempDir(), "before.db")
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	if _, err := db.Exec("VACUUM INTO ?", snapshot); err != nil {
		t.Fatal(err)
	}
	db.Close()

	t.Run("reject source alias before writable open", func(t *testing.T) {
		alias := filepath.Join(t.TempDir(), "current.db")
		if err := os.Symlink(snapshot, alias); err != nil {
			t.Fatal(err)
		}
		before := artifactBytes(t, snapshot)
		result := run("accounts", "deletion-ledger", "apply", "--ledger", ledger, "--journal", snapshot, "--current-journal", alias)
		if result.ExitCode == 0 || !strings.Contains(result.Stderr, "--current-journal") || !bytes.Equal(before, artifactBytes(t, snapshot)) {
			t.Fatal("ledger replay accepted or changed the evidence journal")
		}
	})

	// The default test clock is the Unix epoch. Use the backup's clock
	// for changes that must postdate the Account and both snapshots.
	smtp := harness.StartMailServer(t, w.Dir)
	env := smtp.MailEnv(mailOrigin)
	env["FLIP_NOW"] = ""
	proc := w.StartWeb(t, env)
	changed := signedInBrowser(t, proc, emailChangeMailA)
	const current = "now-current@example.com"
	resp := e2ePostJSON(t, changed, proc.BaseURL, "/api/me/email", emailChangeRequestBody(current, loginFixturePassword))
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("email change: %d %s", resp.StatusCode, body)
	}
	token := tokenFromLink(t, smtp.WaitForMessages(1)[0].Links()[0])
	resp = e2ePostJSON(t, changed, proc.BaseURL, "/api/auth/email/change-confirm", emailChangeConfirmBody(token))
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("email confirmation: %d %s", resp.StatusCode, body)
	}
	replaced := signedInBrowser(t, proc, restoreEmailB)
	resp = e2ePutJSON(t, replaced, proc.BaseURL, "/api/me/password", passwordChangeBody(loginFixturePassword, "replacement after the backup"))
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("password change: %d %s", resp.StatusCode, body)
	}
	proc.Stop()
	journalExec(t, w.JournalPath(), `UPDATE users SET status='disabled' WHERE user_id='`+emailChangeUserB+`'`)
	before := journalDump(t, w.JournalPath(), "")
	for _, mode := range []string{"restore-check", "ledger"} {
		t.Run(mode, func(t *testing.T) {
			restored := harness.NewWorkdir(t)
			dest := restored.JournalPath()
			if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
				t.Fatal(err)
			}
			var result harness.Result
			if mode == "restore-check" {
				result = run("accounts", "restore-check", "--backup", meta[1], "--identity", identity, "--destination", dest, "--current-journal", w.JournalPath())
			} else {
				if err := os.WriteFile(dest, artifactBytes(t, snapshot), 0o600); err != nil {
					t.Fatal(err)
				}
				result = run("accounts", "deletion-ledger", "apply", "--ledger", ledger, "--journal", dest, "--current-journal", w.JournalPath())
			}
			if result.ExitCode != 0 || !strings.Contains(result.Stdout, "2 Account(s) eligible for a fresh password reset, 1 closed.") {
				t.Fatalf("restore: %s%s", result.Stdout, result.Stderr)
			}
			if journalDump(t, w.JournalPath(), "") != before {
				t.Fatal("restore altered the current journal")
			}
			smtp := harness.StartMailServer(t, restored.Dir)
			env := smtp.MailEnv(mailOrigin)
			env["FLIP_NOW"] = ""
			proc := restored.StartWeb(t, env)
			assertRecoveryClosed(t, proc, emailChangeMailA)
			assertRecoveryClosed(t, proc, emailChangeMailB)
			resp := e2eLoginClient(t, independentWebClient(t), proc.BaseURL, restoreEmailB, loginFixturePassword)
			if body := readAndClose(t, resp); resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("superseded password = %d %s", resp.StatusCode, body)
			}
			client := recoverRestoredAccount(t, proc, smtp, current, loginFixturePassword)
			if status, body := getStatus(t, client, proc.BaseURL, "/api/me"); status != http.StatusOK || !strings.Contains(body, emailChangeUserA) {
				t.Fatal("recovery did not restore the original Account")
			}
			proc.Stop()
			smtp.AssertNoMoreMessages(1)
		})
	}
}

func TestCompiledRecoveryWithoutOlderDeletionBackup(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, restoreUserB, restoreEmailB, "active", true)

	keys := t.TempDir()
	identity, recipient := ageKeygen(t, keys, "identity.txt")
	recipients := filepath.Join(keys, "recipients.txt")
	if err := os.WriteFile(recipients, []byte(recipient+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	backupDir := t.TempDir()
	original := w.RunRaw(t, "", float64(time.Now().UnixMilli())/1000,
		"journal", "backup", "--ledger", backupLedger(t), "--recipients", recipients, "--out", backupDir)
	originalLine := backupLine.FindStringSubmatch(original.Stdout)
	if original.ExitCode != 0 || originalLine == nil || originalLine[4] != "0" {
		t.Fatalf("original backup: exit=%d %s%s", original.ExitCode, original.Stdout, original.Stderr)
	}

	recovered := harness.NewWorkdir(t)
	recovered.WriteConfig(t, harness.Config{})
	if err := os.MkdirAll(filepath.Dir(recovered.JournalPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	firstCheck := w.RunRaw(t, "", float64(time.Now().UnixMilli())/1000,
		"accounts", "restore-check", "--backup", originalLine[1], "--identity", identity,
		"--destination", recovered.JournalPath())
	if firstCheck.ExitCode != 0 || !strings.Contains(firstCheck.Stdout, "Receipts: 0 Deletion receipt(s) from the backup itself") {
		t.Fatalf("initial recovery: exit=%d %s%s", firstCheck.ExitCode, firstCheck.Stdout, firstCheck.Stderr)
	}
	_, members := ageDecryptMembers(t, originalLine[1], identity)
	recoveredLedger := filepath.Join(t.TempDir(), "ledger.json")
	if err := os.WriteFile(recoveredLedger, members["deletion-ledger.json"], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(originalLine[1]); err != nil {
		t.Fatal(err)
	}

	newBackup := recovered.RunRaw(t, "", float64(time.Now().UnixMilli())/1000,
		"journal", "backup", "--ledger", recoveredLedger, "--recipients", recipients, "--out", backupDir)
	newBackupLine := backupLine.FindStringSubmatch(newBackup.Stdout)
	if newBackup.ExitCode != 0 || newBackupLine == nil || newBackupLine[4] != "0" {
		t.Fatalf("backup after recovery: exit=%d %s%s", newBackup.ExitCode, newBackup.Stdout, newBackup.Stderr)
	}
	destination := filepath.Join(t.TempDir(), "after-recovery.db")
	checked := w.RunRaw(t, "", float64(time.Now().UnixMilli())/1000,
		"accounts", "restore-check", "--backup", newBackupLine[1], "--identity", identity,
		"--destination", destination)
	if checked.ExitCode != 0 ||
		!strings.Contains(checked.Stdout, "Receipts: 0 Deletion receipt(s) from the backup itself") ||
		!strings.Contains(checked.Stdout, "Checks passed: integrity, foreign keys, schema version") {
		t.Fatalf("post-recovery backup check without older deletion backup: exit=%d %s%s",
			checked.ExitCode, checked.Stdout, checked.Stderr)
	}
	if n := journalInt(t, destination, `SELECT count(*) FROM users WHERE user_id=?`, restoreUserB); n != 1 {
		t.Fatalf("post-recovery backup has %d Account(s), want the retained Account", n)
	}
}

// Even a corroborated identity must prove control of its current address
// again. The pre-restore password and the reset itself cannot sign it in.
func recoverRestoredAccount(t *testing.T, proc *harness.WebProcess, smtp *harness.MailServer, email, oldPassword string) *http.Client {
	t.Helper()
	client := followingWebClient(t)
	resp := e2eLoginClient(t, client, proc.BaseURL, email, oldPassword)
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("pre-restore password = %d: %s", resp.StatusCode, body)
	}
	resp = e2ePostJSON(t, client, proc.BaseURL, "/api/auth/password/reset-request", resetRequestBody(email))
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("recovery request = %d: %s", resp.StatusCode, body)
	}
	msg := smtp.WaitForMessages(1)[0]
	if len(msg.To) != 1 || msg.To[0] != email || len(msg.Links()) != 1 {
		t.Fatal("recovery link did not reach the current address")
	}
	const password = "fresh password after journal restore"
	reset := resetBody(tokenFromLink(t, msg.Links()[0]), password)
	for _, want := range []int{http.StatusNoContent, http.StatusUnprocessableEntity} {
		resp = e2ePostJSON(t, client, proc.BaseURL, "/api/auth/password/reset", reset)
		if body := readAndClose(t, resp); resp.StatusCode != want {
			t.Fatalf("reset = %d, want %d: %s", resp.StatusCode, want, body)
		}
	}
	if got := meStatus(t, client, proc.BaseURL); got != http.StatusUnauthorized {
		t.Fatalf("before fresh sign-in, me = %d", got)
	}
	resp = e2eLoginClient(t, client, proc.BaseURL, email, password)
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
		t.Fatalf("recovered sign-in = %d: %s", resp.StatusCode, body)
	}
	return client
}

func artifactBytes(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
