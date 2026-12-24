package journal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// populatedAccount gives userID a row in every table an Account can own: a
// paid Subscription, two Characters with Portfolio evidence, Free tier usage,
// Linked devices with live Browser and Plugin credentials, a refresh
// recovery result, an approved Plugin code, a pending Account action,
// and security events.
func populatedAccount(t *testing.T, j *Journal, userID string) {
	t.Helper()
	paidTestAccount(t, j, userID)
	alt := userID + "-alt"
	seedCharacter(t, j, userID, alt)
	stmts := []string{
		`INSERT INTO password_credentials(user_id,password_hash,changed_at_ms) VALUES(?1,'hash-'||?1,1)`,
		`INSERT INTO plugin_devices(device_id,user_id,name,created_at_ms) VALUES(?1||'-dev',?1,'laptop',1)`,
		`UPDATE characters SET display_name='Name '||?1 WHERE character_id=?1||'-main'`,
		`INSERT INTO character_connections(handle_digest,user_id,account_hash,membership,created_at_ms,expires_at_ms) VALUES(?1||'-handle',?1,77,'unknown',1,2)`,
		`INSERT INTO recommendations(user_id,character_id,created_at_ms,source,git_sha,semantics,config_json) VALUES(?1,?1||'-main',10,'cli','sha',1,'{}')`,
		`INSERT INTO suggestions(user_id,character_id,recommendation_id,item_id,name,buy_price,sell_price,qty,net_unit,e_profit,p_buy,p_sell,q,horizon_hours)
			SELECT ?1,?1||'-main',recommendation_id,560,'Death rune',100,110,10,5,50,0.5,0.5,1,8 FROM recommendations WHERE user_id=?1`,
		`INSERT INTO ge_offers(user_id,character_id,uuid,device_id,item_id,item_name,is_buy,price,qty_filled,qty_total,state,imported_at_ms)
			VALUES(?1,?1||'-main','offer',?1||'-dev',560,'Death rune',1,100,10,10,'BOUGHT',20)`,
		`INSERT INTO ge_offer_observations(user_id,character_id,event_id,device_id,offer_uuid,offer_seq,observed_at_ms,qty_filled,state,kind,received_at_ms)
			VALUES(?1,?1||'-main','event',?1||'-dev','offer',0,20,10,'BOUGHT','snapshot',21)`,
		`INSERT INTO decisions(user_id,character_id,device_id,decided_at_ms,recommendation_id,item_id,action,buy,sell,qty,net_unit,offer_uuid,decision_id)
			SELECT ?1,?1||'-main',?1||'-dev',15,recommendation_id,560,'accept',100,110,10,5,'offer','decision' FROM recommendations WHERE user_id=?1`,
		`INSERT INTO flip_overrides(user_id,character_id,uuid,override,updated_at_ms) VALUES(?1,?1||'-main','offer','not_flip',30)`,
		`INSERT INTO notified_fills(user_id,character_id,uuid,notified_at_ms) VALUES(?1,?1||'-main','offer',30)`,
		`INSERT INTO usage_windows(user_id,opened_at_ms,ends_at_ms) VALUES(?1,10,604800010)`,
		`INSERT INTO usage_ideas(user_id,window_opened_at_ms,character_id,item_id,first_served_at_ms,last_served_at_ms) VALUES(?1,10,?1||'-main',560,10,11)`,
		`INSERT INTO usage_uses(user_id,window_opened_at_ms,character_id,item_id,recorded_at_ms) VALUES(?1,10,?1||'-main',560,20)`,
		`INSERT INTO usage_allocated_buys(user_id,character_id,offer_uuid,window_opened_at_ms,item_id,allocated_at_ms) VALUES(?1,?1||'-main','offer',10,560,20)`,
		`INSERT INTO browser_sessions(session_id,user_id,token_hash,data,created_at_ms,last_seen_at_ms,expires_at_ms,authenticated_at_ms,user_agent_label)
			VALUES(?1||'-browser',?1,?1||'-browser-hash',x'00',1,1,9999999999999,1,'Firefox')`,
		`INSERT INTO account_actions(action_id,user_id,token_hash,purpose,created_at_ms,expires_at_ms) VALUES(?1||'-action',?1,?1||'-action-hash','reset_password',1,9999999999999)`,
		`INSERT INTO plugin_sessions(session_id,user_id,device_id,scope,created_at_ms,expires_at_ms) VALUES(?1||'-plugin',?1,?1||'-dev','all',1,9999999999999)`,
		`INSERT INTO plugin_access_tokens(token_hash,user_id,session_id,created_at_ms,expires_at_ms) VALUES(?1||'-access',?1,?1||'-plugin',1,9999999999999)`,
		`INSERT INTO plugin_refresh_tokens(token_hash,user_id,session_id,created_at_ms,consumed_at_ms,consumed_request_hash) VALUES(?1||'-refresh-old',?1,?1||'-plugin',1,2,'req')`,
		`INSERT INTO plugin_refresh_tokens(token_hash,user_id,session_id,created_at_ms) VALUES(?1||'-refresh',?1,?1||'-plugin',2)`,
		`INSERT INTO plugin_refresh_recoveries(consumed_hash,user_id,session_id,successor_hash,access_expires_at_ms,created_at_ms,expires_at_ms,key_version,key_check,ciphertext)
			VALUES(?1||'-refresh-old',?1,?1||'-plugin',?1||'-refresh',9999999999999,2,9999999999999,1,'check',x'00')`,
		`INSERT INTO plugin_authorizations(request_id,client_id,redirect_uri,code_challenge,scope,state,device_name,user_id,device_id,status,created_at_ms,request_expires_at_ms,decided_at_ms,code_hash,code_expires_at_ms)
			VALUES(?1||'-auth','flip-runelite','http://127.0.0.1/cb','challenge','all','state','laptop',?1,?1||'-dev','approved',1,9999999999999,2,?1||'-code',9999999999999)`,
		`INSERT INTO billing_contexts(handle_digest,characters,interval,target_character_id,expires_at_ms) VALUES(?1||'-context',1,'monthly',?1||'-main',9999999999999)`,
		`INSERT INTO security_events(event_id,occurred_at_ms,actor_user_id,subject_user_id,event_type,outcome,request_id,metadata_json)
			VALUES(?1||'-self-event',1,?1,?1,'plugin.token_refresh','success','req-'||?1,'{"session_id":"'||?1||'-plugin"}')`,
	}
	for _, stmt := range stmts {
		if _, err := j.db.Exec(stmt, userID); err != nil {
			t.Fatalf("populate %s: %s: %v", userID, stmt, err)
		}
	}
}

// accountRows renders every row in the journal that names userID, table by
// table, so a comparison catches any change to that Account's record.
func accountRows(t *testing.T, j *Journal, userID string) string {
	t.Helper()
	var b strings.Builder
	for _, table := range userTables(t, j) {
		b.WriteString(table + ":" + dumpRows(t, j, `SELECT * FROM `+table+` WHERE user_id=? ORDER BY 1`, userID) + "\n")
	}
	return b.String()
}

// journalRows renders every row of every table.
func journalRows(t *testing.T, j *Journal) string {
	t.Helper()
	tables, err := j.db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var name string
		if err := tables.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := tables.Err(); err != nil {
		t.Fatal(err)
	}
	tables.Close()
	var b strings.Builder
	for _, name := range names {
		b.WriteString(name + ":" + dumpRows(t, j, `SELECT * FROM `+name+` ORDER BY 1`) + "\n")
	}
	return b.String()
}

func dumpRows(t *testing.T, j *Journal, query string, args ...any) string {
	t.Helper()
	rows, err := j.db.Query(query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var out []string
	for rows.Next() {
		values := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.TrimSuffix(fmt.Sprintln(values...), "\n"))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, "|")
}

// userTables are the tables with a user_id column, read from the schema.
func userTables(t *testing.T, j *Journal) []string {
	t.Helper()
	rows, err := j.db.Query(`SELECT m.name FROM sqlite_master m JOIN pragma_table_info(m.name) c
		WHERE m.type='table' AND c.name='user_id' ORDER BY m.name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		out = append(out, name)
	}
	return out
}

func countWhere(t *testing.T, j *Journal, query string, args ...any) int {
	t.Helper()
	var n int
	if err := j.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestErasureCoversEveryTableThatReferencesAnAccount(t *testing.T) {
	j := newTestJournal(t)
	rows, err := j.db.Query(`SELECT DISTINCT m.name FROM sqlite_master m JOIN pragma_foreign_key_list(m.name) f
		WHERE m.type='table' AND f."table"='users' ORDER BY m.name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	// Billing rows are removed by retainBillingCancellation, which owns that
	// list; the rest are kept with their reference cleared.
	handledElsewhere := []string{"security_events", "bootstrap_state", "users",
		"billing_accounts", "billing_purchases", "billing_increases", "billing_futures",
		"billing_reduction_mutations", "billing_future_mutations", "billing_interval_mutations", "billing_grace_assignments"}
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(erasedTables, table) && !slices.Contains(handledElsewhere, table) {
			t.Errorf("%s references users but erasure does not remove its rows", table)
		}
	}
}

func TestEraseAccountRemovesEveryOwnedRowAndKeepsTheOtherAccount(t *testing.T) {
	j := newTestJournal(t)
	populatedAccount(t, j, "deleted")
	populatedAccount(t, j, "kept")
	if _, err := j.db.Exec(`UPDATE users SET role='admin' WHERE user_id='kept'`); err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec(`INSERT INTO security_events(event_id,occurred_at_ms,actor_user_id,subject_user_id,event_type,outcome,metadata_json)
		VALUES('admin-acted',5,'kept','deleted','operator.disable','success','{"operator":"zach","reason":"asked by deleted@example.com"}')`); err != nil {
		t.Fatal(err)
	}
	keptBefore := accountRows(t, j, "kept")
	keptEventsBefore := dumpRows(t, j, `SELECT * FROM security_events WHERE event_id='kept-self-event'`)

	preview := journalRows(t, j)
	p, err := j.AccountDeletionPreview(t.Context(), "deleted")
	if err != nil || p == nil {
		t.Fatalf("preview: %+v %v", p, err)
	}
	if p.User.Email != "deleted@example.com" || !slices.Equal(p.Characters, []string{"deleted-alt", "Name deleted"}) ||
		p.Counts["ge_offers"] != 1 || p.Counts["plugin_sessions"] != 1 || p.Billing == nil || !p.Billing.HasSubscription || p.Billing.Capacity != 3 || p.LastActiveAdministrator {
		t.Fatalf("preview = %+v billing %+v", p, p.Billing)
	}
	if journalRows(t, j) != preview {
		t.Fatal("preview changed the journal")
	}

	erased, err := j.EraseAccount(t.Context(), "deleted", 500)
	if err != nil || !erased.Erased || !erased.BillingRetained {
		t.Fatalf("erase = %+v %v", erased, err)
	}
	for _, table := range userTables(t, j) {
		if n := countWhere(t, j, `SELECT count(*) FROM `+table+` WHERE user_id='deleted'`); n != 0 {
			t.Errorf("%s keeps %d rows of the erased Account", table, n)
		}
	}
	if n := countWhere(t, j, `SELECT count(*) FROM billing_contexts WHERE target_character_id LIKE 'deleted%'`); n != 0 {
		t.Errorf("billing context for an erased Character survived")
	}
	if n := countWhere(t, j, `SELECT count(*) FROM pragma_foreign_key_check`); n != 0 {
		t.Errorf("%d foreign-key violations after erasure", n)
	}
	if got := accountRows(t, j, "kept"); got != keptBefore {
		t.Errorf("the other Account changed:\nbefore %s\nafter  %s", keptBefore, got)
	}
	if got := dumpRows(t, j, `SELECT * FROM security_events WHERE event_id='kept-self-event'`); got != keptEventsBefore {
		t.Errorf("the other Account's event changed: %s", got)
	}
	if got := dumpRows(t, j, `SELECT actor_user_id,subject_user_id,request_id,metadata_json,event_type FROM security_events WHERE event_id='deleted-self-event'`); got != "<nil> <nil> <nil> {} plugin.token_refresh" {
		t.Errorf("own event = %s", got)
	}
	if got := dumpRows(t, j, `SELECT actor_user_id,subject_user_id,metadata_json FROM security_events WHERE event_id='admin-acted'`); got != "kept <nil> {}" {
		t.Errorf("administrator's event = %s", got)
	}
	if got := dumpRows(t, j, `SELECT customer_id,subscription_id FROM billing_cancellations`); got != "cus_deleted sub_deleted" {
		t.Errorf("cancellation obligation = %s", got)
	}

	again, err := j.EraseAccount(t.Context(), "deleted", 600)
	if err != nil || again.Erased {
		t.Fatalf("repeat erase = %+v %v", again, err)
	}
	if pending, err := j.BillingCancellationsPending(t.Context()); err != nil || pending != 1 {
		t.Fatalf("pending = %d %v", pending, err)
	}
}

func TestEraseAccountRefusesTheLastActiveAdministrator(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "admin", "admin@example.com", "Admin", "active", "admin", 1)
	seedUser(t, j, "retired", "retired@example.com", "Retired", "disabled", "admin", 1)
	before := journalRows(t, j)
	if p, err := j.AccountDeletionPreview(t.Context(), "admin"); err != nil || !p.LastActiveAdministrator {
		t.Fatalf("preview = %+v %v", p, err)
	}
	if _, err := j.EraseAccount(t.Context(), "admin", 5); !errors.Is(err, ErrLastActiveAdministrator) {
		t.Fatalf("erase last admin = %v", err)
	}
	if journalRows(t, j) != before {
		t.Fatal("refused erasure changed the journal")
	}
	if _, err := j.EraseAccount(t.Context(), "retired", 5); err != nil {
		t.Fatalf("a disabled administrator is not the last active one: %v", err)
	}
	seedUser(t, j, "second", "second@example.com", "Second", "active", "admin", 1)
	if erased, err := j.EraseAccount(t.Context(), "admin", 5); err != nil || !erased.Erased {
		t.Fatalf("erase with another admin = %+v %v", erased, err)
	}
}

func TestEraseAccountFailureLeavesTheJournalUnchanged(t *testing.T) {
	j := newTestJournal(t)
	populatedAccount(t, j, "deleted")
	populatedAccount(t, j, "kept")
	// The account row is the last thing erasure deletes, so failing there
	// proves every earlier statement rolls back with it.
	if _, err := j.db.Exec(`CREATE TRIGGER fail_erasure BEFORE DELETE ON users BEGIN SELECT RAISE(ABORT,'disk gone'); END`); err != nil {
		t.Fatal(err)
	}
	before := journalRows(t, j)
	if _, err := j.EraseAccount(t.Context(), "deleted", 500); err == nil || !strings.Contains(err.Error(), "disk gone") {
		t.Fatalf("erase = %v", err)
	}
	if journalRows(t, j) != before {
		t.Fatal("failed erasure changed the journal")
	}
	if _, err := j.db.Exec(`DROP TRIGGER fail_erasure`); err != nil {
		t.Fatal(err)
	}
	if erased, err := j.EraseAccount(t.Context(), "deleted", 500); err != nil || !erased.Erased {
		t.Fatalf("retry = %+v %v", erased, err)
	}
}

func TestReapplyDeletionsToARestoredCopy(t *testing.T) {
	j := newTestJournal(t)
	populatedAccount(t, j, "deleted")
	populatedAccount(t, j, "kept")
	backup := filepath.Join(t.TempDir(), "backup.db")
	if _, err := j.db.Exec(`VACUUM INTO ?`, backup); err != nil {
		t.Fatal(err)
	}
	if _, err := j.EraseAccount(t.Context(), "deleted", 500); err != nil {
		t.Fatal(err)
	}

	restored, err := Open(backup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { restored.Close() })
	keptRecord := dumpRows(t, restored, `SELECT * FROM ge_offer_observations WHERE user_id='kept'`)

	// An action dated after the cleanup's clock cannot be expired by it, so
	// verification refuses the whole cleanup.
	if _, err := restored.db.Exec(`INSERT INTO account_actions(action_id,user_id,token_hash,purpose,created_at_ms,expires_at_ms) VALUES('future','kept','future-hash','reset_password',900,9999999999999)`); err != nil {
		t.Fatal(err)
	}
	before := journalRows(t, restored)
	if _, err := restored.ReapplyDeletions(t.Context(), []auth.UserID{"deleted"}, nil, "", 800); !errors.Is(err, ErrRestoreCleanupIncomplete) {
		t.Fatalf("incomplete cleanup = %v", err)
	}
	if journalRows(t, restored) != before {
		t.Fatal("refused cleanup changed the restored copy")
	}
	if _, err := restored.db.Exec(`DELETE FROM account_actions WHERE action_id='future'`); err != nil {
		t.Fatal(err)
	}

	// An undecided Plugin request belongs to nobody yet.
	if _, err := restored.db.Exec(`INSERT INTO plugin_authorizations(request_id,client_id,redirect_uri,code_challenge,scope,state,device_name,status,created_at_ms,request_expires_at_ms)
		VALUES('pending','flip-runelite','http://127.0.0.1/cb','challenge','all','state','laptop','pending',1,9999999999999)`); err != nil {
		t.Fatal(err)
	}

	got, err := restored.ReapplyDeletions(t.Context(), []auth.UserID{"deleted", "never-existed"}, nil, "", 800)
	retired := RestoredCredentials{BrowserSessions: 1, PluginSessions: 1, RefreshRecoveries: 1, PluginAuthorizationCodes: 1, PluginRequests: 1, AccountActions: 1}
	if err != nil || got != (RestoreCleanup{Erased: 1, AlreadyAbsent: 1, BillingRetained: 1, Accounts: 1, Retired: retired}) {
		t.Fatalf("reapply = %+v %v", got, err)
	}
	if n := countWhere(t, restored, `SELECT count(*) FROM users WHERE user_id='deleted'`); n != 0 {
		t.Fatal("restored copy resurrected the erased Account")
	}
	for query, want := range map[string]int{
		`SELECT count(*) FROM browser_sessions WHERE revoked_at_ms IS NULL`:                         0,
		`SELECT count(*) FROM plugin_sessions WHERE user_id='kept' AND revoked_at_ms IS NULL`:       0,
		`SELECT count(*) FROM plugin_refresh_recoveries`:                                            0,
		`SELECT count(*) FROM plugin_authorizations WHERE status IN ('pending','approved')`:         0,
		`SELECT count(*) FROM account_actions WHERE consumed_at_ms IS NULL AND expires_at_ms > 800`: 0,
		`SELECT count(*) FROM billing_cancellations WHERE customer_id='cus_deleted'`:                1,
		`SELECT count(*) FROM users WHERE user_id='kept'`:                                           1,
	} {
		if n := countWhere(t, restored, query); n != want {
			t.Errorf("%s = %d, want %d", query, n, want)
		}
	}
	if got := dumpRows(t, restored, `SELECT * FROM ge_offer_observations WHERE user_id='kept'`); got != keptRecord {
		t.Errorf("restore cleanup changed the kept Account's evidence")
	}

	if again, err := restored.ReapplyDeletions(t.Context(), []auth.UserID{"deleted"}, nil, "", 900); err != nil || again.Erased != 0 || again.AlreadyAbsent != 1 {
		t.Fatalf("second reapply = %+v %v", again, err)
	}
}

func TestRestoreWithoutCurrentIdentityClosesSignInAndRecovery(t *testing.T) {
	j := newTestJournal(t)
	populatedAccount(t, j, "kept")
	if _, err := j.ReapplyDeletions(t.Context(), nil, nil, "", 800); err != nil {
		t.Fatal(err)
	}
	cred, err := j.Accounts().LookupCredentialByUserID("kept")
	if err != nil || cred == nil {
		t.Fatalf("retained Account missing: %v", err)
	}
	if cred.Hash != "" || cred.User.Status != auth.StatusDisabled || cred.User.EmailVerified {
		t.Fatalf("backup still grants access: password present=%t, status=%s, verified=%t", cred.Hash != "", cred.User.Status, cred.User.EmailVerified)
	}
	resend, err := j.Accounts().RequestVerification(t.Context(), cred.User.Email, VerificationRequester{UserID: "kept"}, 801)
	if err != nil || resend.Verification != nil {
		t.Fatalf("backup mailbox issued a verification: %v", err)
	}
}

func TestRestoreKeepsIncompleteOrContradictoryIdentitiesClosed(t *testing.T) {
	restored, source := newTestJournal(t), newTestJournal(t)
	for _, id := range []string{"moved", "unverified", "missing", "inconsistent", "older", "recreated", "blocked", "other", "test", "deactivated"} {
		seedUser(t, restored, id, id+"@example.com", id, "active", "admin", 10)
		if id != "missing" {
			seedUser(t, source, id, "new-"+id+"@example.com", id, "active", "user", 10)
		}
	}
	for _, stmt := range []string{
		`UPDATE users SET status='pending',email_verified_at_ms=NULL WHERE user_id='unverified'`,
		`UPDATE users SET email_key='mismatch@example.com' WHERE user_id='inconsistent'`,
		`UPDATE users SET created_at_ms=9 WHERE user_id='recreated'`,
		`UPDATE users SET email='other@example.com',email_key='other@example.com' WHERE user_id='blocked'`,
		`UPDATE users SET status='disabled' WHERE user_id='other'`,
		`UPDATE users SET live_mode=0 WHERE user_id='test'`,
		`UPDATE users SET status='deactivated' WHERE user_id='deactivated'`,
	} {
		if _, err := source.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := restored.db.Exec(`UPDATE users SET updated_at_ms=15 WHERE user_id='older'`); err != nil {
		t.Fatal(err)
	}
	got, err := restored.ReapplyDeletions(t.Context(), nil, nil, source.JournalPath, 100)
	if err != nil || got.Recoverable != 1 {
		t.Fatalf("cleanup = %+v, %v", got, err)
	}
	users, err := restored.Accounts().AllUsers()
	if err != nil || len(users) != 10 {
		t.Fatalf("retained %d Accounts: %v", len(users), err)
	}
	for _, u := range users {
		if u.UserID == "moved" {
			if u.Email != "new-moved@example.com" || u.Role != auth.RoleUser || !u.EmailVerified || u.Status != auth.StatusActive {
				t.Errorf("lost current identity or restored former privileges: %+v", u)
			}
		} else if u.Status != auth.StatusDisabled || u.EmailVerified {
			t.Errorf("reopened %s without current evidence", u.UserID)
		}
	}
}

func TestRestoreRejectsHardLinkThatHidesCurrentWAL(t *testing.T) {
	restored, source := newTestJournal(t), newTestJournal(t)
	for _, j := range []*Journal{restored, source} {
		seedUser(t, j, "kept", "former@example.com", "Kept", "active", "user", 10)
	}
	if _, err := source.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	if _, err := source.db.Exec(`UPDATE users SET status='disabled' WHERE user_id='kept'`); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "current.db")
	if err := os.Link(source.JournalPath, alias); err != nil {
		t.Fatal(err)
	}
	if got, err := restored.ReapplyDeletions(t.Context(), nil, nil, alias, 100); err == nil {
		t.Fatalf("accepted a hard link without the disabling WAL: %+v", got)
	}
}

func TestRestoreRefusesItselfAsEvidenceAndRollsBackRecoveryFailure(t *testing.T) {
	restored, source := newTestJournal(t), newTestJournal(t)
	populatedAccount(t, restored, "deleted")
	populatedAccount(t, restored, "kept")
	seedUser(t, source, "kept", "current@example.com", "Kept", "active", "user", 1)
	alias := filepath.Join(t.TempDir(), "alias.db")
	if err := os.Link(restored.JournalPath, alias); err != nil {
		t.Fatal(err)
	}
	before := journalRows(t, restored)
	for _, path := range []string{restored.JournalPath, alias, filepath.Join(t.TempDir(), "missing")} {
		if _, err := restored.ReapplyDeletions(t.Context(), []auth.UserID{"deleted"}, nil, path, 100); err == nil {
			t.Error("restore accepted invalid identity evidence")
		}
		if journalRows(t, restored) != before {
			t.Fatal("failed recovery changed journal or replayed a deletion")
		}
	}
	if _, err := restored.db.Exec(`CREATE TRIGGER refuse_recovery BEFORE UPDATE ON users WHEN NEW.status='active' BEGIN SELECT RAISE(ABORT,'failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := restored.ReapplyDeletions(t.Context(), []auth.UserID{"deleted"}, nil, source.JournalPath, 100); err == nil {
		t.Fatal("restore succeeded after recovery failed")
	}
	if journalRows(t, restored) != before {
		t.Fatal("failed identity update did not roll back the entire restore")
	}
}

func TestCheckRestoredCopyRequiresIntegrityForeignKeysAndCurrentSchema(t *testing.T) {
	j := newTestJournal(t)
	populatedAccount(t, j, "kept")
	if err := j.CheckRestoredCopy(t.Context()); err != nil {
		t.Fatalf("a sound copy failed its check: %v", err)
	}

	orphan := newTestJournal(t)
	conn, err := orphan.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{`PRAGMA foreign_keys=OFF`, `INSERT INTO account_actions(action_id,user_id,token_hash,purpose,created_at_ms,expires_at_ms) VALUES('orphan','nobody','orphan-hash','reset_password',1,2)`, `PRAGMA foreign_keys=ON`} {
		if _, err := conn.ExecContext(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	conn.Close()
	if err := orphan.CheckRestoredCopy(t.Context()); err == nil || !strings.Contains(err.Error(), "foreign key") {
		t.Fatalf("orphaned row = %v, want a foreign key failure", err)
	}

	older := newTestJournal(t)
	if _, err := older.db.Exec(fmt.Sprintf(`PRAGMA user_version=%d`, SchemaVersion-1)); err != nil {
		t.Fatal(err)
	}
	if err := older.CheckRestoredCopy(t.Context()); err == nil || !strings.Contains(err.Error(), "schema version") {
		t.Fatalf("stale version = %v, want a schema version failure", err)
	}
}
