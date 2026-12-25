package journal

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
)

// The research export is a journal-format copy of every Account's trading
// record that is safe to hand to agents, whose input reaches a model
// provider. It is built from the checked snapshot `flip journal backup`
// takes, so the live journal is only ever read, and Accounts erased before
// the snapshot are already absent.
//
// What leaves is an allowlist: researchTables names every exported column and
// the SQL that fills it. A table or column not on it is never read, so a
// column added later stays out until someone lists it on purpose;
// researchExcludedTables and researchExcludedColumns record the deliberate
// omissions, and a test fails on any schema column found in neither place.
//
// Every identifier a person, a client or production could recognise is
// replaced by a random value drawn fresh for each export: Account,
// Character, Linked device, Offer, Observation, Recommendation and Decision
// ids, Decision row ids, and the RuneLite account hash. Two exports therefore
// share no identifier with each other or with production.

// researchIDKind names one family of pseudonymized identifiers. Every column
// of a kind maps one source value to the same replacement, so references
// between tables survive.
type researchIDKind string

const (
	researchAccount        researchIDKind = "account"
	researchCharacter      researchIDKind = "character"
	researchDevice         researchIDKind = "device"
	researchOffer          researchIDKind = "offer"
	researchObservation    researchIDKind = "observation"
	researchDecision       researchIDKind = "decision"
	researchRecommendation researchIDKind = "recommendation"
	researchDecisionRow    researchIDKind = "decision_row"
	// researchAccountHash replaces the RuneLite account hash, which
	// identifies the game account; its replacement is a random positive
	// integer so the column's type and checks still hold.
	researchAccountHash researchIDKind = "account_hash"
)

// researchColumn is one exported column and the SQL expression, over the
// source row s, that fills it.
type researchColumn struct {
	name  string
	value string
	// kind is set for a pseudonymized column, whose source values are
	// collected and mapped before any row is copied.
	kind researchIDKind
}

type researchTable struct {
	name    string
	columns []researchColumn
}

// kept copies columns unchanged.
func kept(names ...string) []researchColumn {
	out := make([]researchColumn, len(names))
	for i, name := range names {
		out[i] = researchColumn{name: name, value: "s." + name}
	}
	return out
}

// pseudonymous replaces a column's values with kind's random replacements;
// NULL stays NULL.
func pseudonymous(kind researchIDKind, name string) researchColumn {
	return researchColumn{name: name, value: pseudonymOf(kind, "s."+name), kind: kind}
}

// replaced fills a column with value, for a NOT NULL column whose source
// value must not leave.
func replaced(name, value string) researchColumn {
	return researchColumn{name: name, value: value}
}

func pseudonymOf(kind researchIDKind, expr string) string {
	// The map stores the source value's type. Remove the source column's
	// affinity so SQLite can seek on both columns of the map's index.
	return fmt.Sprintf("(SELECT new FROM temp.research_ids WHERE kind = '%s' AND old = +%s)", kind, expr)
}

// researchGEState retains only the closed set of GE states understood by the
// trading model. Importers can store arbitrary text here, including names.
// An unknown value is neutral: it cannot count as a completed fill.
func researchGEState(name string) researchColumn {
	return replaced(name, `CASE WHEN s.`+name+` IS NULL THEN NULL
		WHEN s.`+name+` IN ('BUYING', 'SELLING', 'BOUGHT', 'SOLD', 'CANCELLED_BUY', 'CANCELLED_SELL') THEN s.`+name+`
		ELSE 'UNKNOWN' END`)
}

// researchConfigKeys are the recommendations.config_json keys the export
// keeps: the strategy settings a Recommendation was priced under and the
// personal context it applied. Everything else in the object is dropped,
// notably the operator's user agent (which carries contact details) and
// filesystem paths.
var researchConfigKeys = []string{
	"available_gold", "n_slots", "members", "horizon_hours", "sell_window_hours",
	"trade_horizon_minutes", "default_trade_horizon_minutes", "min_profit_per_slot",
	"min_net_margin", "shortlist_size", "blacklist_ids", "holdings", "concurrency",
	"personal_context", "access_decision",
}

// researchExcludedConfigKeys are config_json keys left out on purpose.
var researchExcludedConfigKeys = []string{"user_agent", "db_path", "journal_path", "cache_dir"}

func researchConfigJSON() string {
	quoted := make([]string, len(researchConfigKeys))
	for i, key := range researchConfigKeys {
		quoted[i] = "'" + key + "'"
	}
	return `(SELECT json_group_object(key, CASE WHEN type IN ('object', 'array') THEN json(value) ELSE value END)
		FROM json_each(s.config_json) WHERE key IN (` + strings.Join(quoted, ", ") + `))`
}

// researchTables is the allowlist, parents before children.
var researchTables = []researchTable{
	{name: "users", columns: append([]researchColumn{
		pseudonymous(researchAccount, "user_id"),
		replaced("email", pseudonymOf(researchAccount, "s.user_id")+" || '@research.invalid'"),
		replaced("email_key", pseudonymOf(researchAccount, "s.user_id")+" || '@research.invalid'"),
		replaced("display_name", "'Research Account'"),
		// The role would single out the operator.
		replaced("role", "'user'"),
		// An active Account must carry a verification time; the creation
		// time, already exported, stands in so the real one stays out.
		replaced("email_verified_at_ms", "CASE WHEN s.email_verified_at_ms IS NOT NULL THEN s.created_at_ms END"),
	}, kept("status", "created_at_ms", "updated_at_ms", "live_mode")...)},
	{name: "characters", columns: append([]researchColumn{
		pseudonymous(researchCharacter, "character_id"),
		pseudonymous(researchAccount, "user_id"),
		pseudonymous(researchAccountHash, "account_hash"),
	}, kept("membership", "membership_observed_at_ms", "linked_at_ms")...)},
	{name: "primary_characters", columns: []researchColumn{
		pseudonymous(researchAccount, "user_id"),
		pseudonymous(researchCharacter, "character_id"),
	}},
	// A Linked device survives only as an opaque id, because Offers,
	// Observations and Decisions name the device that reported them and
	// Observation sequences are numbered per device. Its name and times stay
	// behind.
	{name: "plugin_devices", columns: []researchColumn{
		pseudonymous(researchDevice, "device_id"),
		pseudonymous(researchAccount, "user_id"),
		replaced("name", "'Linked device'"),
		replaced("created_at_ms", "0"),
	}},
	{name: "recommendations", columns: append([]researchColumn{
		pseudonymous(researchRecommendation, "recommendation_id"),
		pseudonymous(researchAccount, "user_id"),
		pseudonymous(researchCharacter, "character_id"),
		replaced("config_json", researchConfigJSON()),
	}, kept("created_at_ms", "score_generated_at_ms", "source", "git_sha", "semantics")...)},
	{name: "suggestions", columns: append([]researchColumn{
		pseudonymous(researchRecommendation, "recommendation_id"),
		pseudonymous(researchAccount, "user_id"),
		pseudonymous(researchCharacter, "character_id"),
	}, kept("item_id", "name", "buy_price", "sell_price", "qty", "net_unit", "e_profit",
		"p_buy", "p_sell", "p_buy_lcb", "p_sell_lcb", "ess_buy", "ess_sell", "q", "horizon_hours",
		"sell_window_hours", "expected_hold_h", "expected_buy_wait_h")...)},
	{name: "ge_offers", columns: append([]researchColumn{
		pseudonymous(researchAccount, "user_id"),
		pseudonymous(researchCharacter, "character_id"),
		pseudonymous(researchOffer, "uuid"),
		pseudonymous(researchDevice, "device_id"),
		pseudonymous(researchOffer, "duplicate_of"),
		// state needs no filter: the schema holds it to the six Offer states.
		researchGEState("first_state"),
		// The Plugin reports the item name as free text; the server's own
		// name for the item comes from a Suggestion when one exists.
		replaced("item_name", `COALESCE((SELECT name FROM temp.research_item_names WHERE item_id = s.item_id),
			'item ' || s.item_id)`),
	}, kept("state", "item_id", "is_buy", "price", "qty_filled", "qty_total", "slot", "completed_at_ms",
		"posted_at_ms", "imported_at_ms", "spent", "origin", "departed", "pairing", "first_qty_filled")...)},
	{name: "ge_offer_observations", columns: append([]researchColumn{
		researchGEState("state"),
		pseudonymous(researchAccount, "user_id"),
		pseudonymous(researchCharacter, "character_id"),
		pseudonymous(researchObservation, "event_id"),
		pseudonymous(researchDevice, "device_id"),
		pseudonymous(researchOffer, "offer_uuid"),
	}, kept("offer_seq", "observed_at_ms", "qty_filled", "spent", "kind", "unresolved_reason", "received_at_ms")...)},
	{name: "decisions", columns: append([]researchColumn{
		pseudonymous(researchDecisionRow, "row_id"),
		pseudonymous(researchRecommendation, "recommendation_id"),
		pseudonymous(researchAccount, "user_id"),
		pseudonymous(researchCharacter, "character_id"),
		pseudonymous(researchDevice, "device_id"),
		pseudonymous(researchOffer, "offer_uuid"),
		pseudonymous(researchDecision, "decision_id"),
	}, kept("decided_at_ms", "item_id", "action", "buy", "sell", "qty", "net_unit")...)},
	{name: "flip_overrides", columns: append([]researchColumn{
		pseudonymous(researchAccount, "user_id"),
		pseudonymous(researchCharacter, "character_id"),
		pseudonymous(researchOffer, "uuid"),
	}, kept("override", "updated_at_ms")...)},
}

// researchExcludedTables are left out whole: credentials, sessions, tokens,
// security history, billing and Stripe state, slot and usage bookkeeping.
var researchExcludedTables = []string{
	"password_credentials", "security_events", "bootstrap_state",
	"browser_sessions", "account_actions",
	"plugin_sessions", "plugin_access_tokens", "plugin_refresh_tokens", "plugin_refresh_recoveries", "plugin_authorizations",
	"character_slots", "character_assignments", "character_connections",
	"notified_fills",
	"usage_windows", "usage_ideas", "usage_uses", "usage_allocated_buys",
	"billing_accounts", "billing_purchases", "billing_events", "billing_contexts", "billing_increases",
	"billing_futures", "billing_reduction_mutations", "billing_future_mutations", "billing_interval_mutations",
	"billing_grace_assignments", "billing_cancellations",
}

// researchExcludedColumns are columns of exported tables left out: names,
// free text a client supplied, request idempotency state whose stored
// response repeats production ids, sign-up state, and offer_revision, a
// cache key the export's own Offer inserts advance.
var researchExcludedColumns = map[string][]string{
	"users":                 {"activation_needs_password"},
	"characters":            {"display_name", "offer_revision"},
	"plugin_devices":        {"last_seen_at_ms", "revoked_at_ms"},
	"recommendations":       {"request_key", "request_hash", "response_json", "served_assignment_id"},
	"ge_offer_observations": {"submitted_parent"},
}

// ResearchManifest describes one research export.
type ResearchManifest struct {
	ExportedAtMs  int64            `json:"exported_at_ms"`
	SchemaVersion int              `json:"schema_version"`
	RowCounts     map[string]int64 `json:"row_counts"`
	// Accounts are the pseudonymous Account ids, each usable as --user
	// against the export.
	Accounts []string `json:"accounts"`
	// DatabaseSHA256 is the hex digest of the exported database, so the
	// manifest verifies the file it was published with.
	DatabaseSHA256 string `json:"database_sha256"`
}

// ResearchManifestPath is where the manifest of an export at outPath goes.
func ResearchManifestPath(outPath string) string { return outPath + ".manifest.json" }

// researchExportStage names a boundary of ExportResearch, for
// researchExportStageHook.
type researchExportStage string

const (
	researchStageDatabaseRemoval researchExportStage = "database-removal"
	// researchStageBeforeCheck follows the copy-out, before the staged
	// database is checked.
	researchStageBeforeCheck researchExportStage = "before-check"
	// researchStageManifestWrite falls inside the staged manifest's write,
	// after part of it is on disk.
	researchStageManifestWrite researchExportStage = "manifest-write"
	// researchStageManifestPublished falls between linking the manifest and
	// linking the database.
	researchStageManifestPublished researchExportStage = "manifest-published"
	// researchStagePublicationWrite interrupts the private marker write.
	researchStagePublicationWrite researchExportStage = "publication-write"
)

// researchExportStageHook is a test seam at each boundary of an export. It
// is nil in production; returning an error interrupts the export there.
// A test that sets it must not call t.Parallel and must restore it with
// t.Cleanup.
var researchExportStageHook func(researchExportStage) error

func reachResearchExportStage(s researchExportStage) error {
	if researchExportStageHook == nil {
		return nil
	}
	return researchExportStageHook(s)
}

// ExportResearch writes the research export of the journal at journalPath to
// outPath and its manifest beside it. Neither may exist yet. The journal must
// already be at SchemaVersion: it is snapshotted, never opened, so it is
// never upgraded or written.
//
// Both files are built, checked and synced in a private staging directory
// beside outPath, then linked into place, which refuses to replace anything.
// The manifest goes first and the database last, so the database's presence
// marks a complete pair; VerifyResearchExport checks one. After both links are synced,
// marker cleanup is best effort. A crash between the two links leaves only
// a manifest whose database is missing, which a retry removes only when the
// lock sidecar identifies it as this export's interrupted publication.
func ExportResearch(ctx context.Context, journalPath, outPath string, nowMs int64) (ResearchManifest, error) {
	// The tagged lock stays in place so every attempt contends on one inode.
	// Closing it releases the advisory lock even if the process exits.
	lock, err := openResearchExportLock(outPath + ".lock")
	if err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: lock: %w", err)
	}
	defer lock.Close()
	if err := lockResearchExport(ctx, lock); err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: lock: %w", err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	if err := recoverResearchExportLockLinks(lock); err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: lock: %w", err)
	}
	if err := recoverResearchPublicationLinks(lock); err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: publication: %w", err)
	}
	manifestPath := ResearchManifestPath(outPath)
	if _, err := os.Lstat(outPath); !errors.Is(err, fs.ErrNotExist) {
		if err == nil {
			if err := clearCompletedResearchPublication(lock, outPath); err != nil {
				return ResearchManifest{}, fmt.Errorf("journal: research export: completed publication: %w", err)
			}
		}
		return ResearchManifest{}, fmt.Errorf("journal: research export: %s already exists", outPath)
	}
	if err := removeOrphanedResearchManifest(lock, manifestPath); err != nil {
		return ResearchManifest{}, err
	}
	snapshot, err := TakeSnapshot(ctx, journalPath)
	if err != nil {
		return ResearchManifest{}, err
	}
	defer snapshot.Remove()
	// The export is assembled in a fresh journal and copied out with VACUUM
	// INTO, so the file handed over is one compact database with no WAL
	// beside it.
	staging, err := os.MkdirTemp(filepath.Dir(outPath), ".research-export-")
	if err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: %w", err)
	}
	defer os.RemoveAll(staging)
	stagedOut := filepath.Join(staging, "export.db")
	m, err := stageResearchExport(ctx, snapshot.Path, staging, stagedOut, nowMs)
	if err != nil {
		return ResearchManifest{}, err
	}
	if err := publishResearchExport(lock, stagedOut, outPath); err != nil {
		return ResearchManifest{}, err
	}
	return m, nil
}

// stageResearchExport builds the checked database at stagedOut and its
// manifest beside it, both synced, and verifies the pair.
func stageResearchExport(ctx context.Context, snapshotPath, staging, stagedOut string, nowMs int64) (ResearchManifest, error) {
	buildPath := filepath.Join(staging, "build.db")
	m, err := buildResearchJournal(ctx, snapshotPath, buildPath)
	if err != nil {
		return ResearchManifest{}, err
	}
	m.ExportedAtMs, m.SchemaVersion = nowMs, SchemaVersion
	if err := vacuumInto(ctx, buildPath, stagedOut); err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: copy out: %w", err)
	}
	if err := reachResearchExportStage(researchStageBeforeCheck); err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: %w", err)
	}
	if err := checkBackupContext(ctx, stagedOut, SchemaVersion); err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export failed its check: %w", err)
	}
	if m.DatabaseSHA256, err = syncAndDigest(stagedOut); err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: %w", err)
	}
	if err := writeResearchManifest(ResearchManifestPath(stagedOut), m); err != nil {
		return ResearchManifest{}, err
	}
	if _, err := VerifyResearchExport(stagedOut); err != nil {
		return ResearchManifest{}, err
	}
	return m, nil
}

// lockResearchExport polls so a waiting export can respond to cancellation.
func lockResearchExport(ctx context.Context, lock *os.File) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			if err := ctx.Err(); err != nil {
				syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
				return err
			}
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			return err
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// researchPublication records the exact manifest inode and contents that this
// process is about to link. It is synced in a separate marker first.
type researchPublication struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
	SHA256 string `json:"sha256"`
}

func researchManifestIdentity(path string) (researchPublication, error) {
	info, err := os.Stat(path)
	if err != nil {
		return researchPublication{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() {
		return researchPublication{}, fmt.Errorf("manifest is not a regular file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return researchPublication{}, err
	}
	sum := sha256.Sum256(raw)
	return researchPublication{Device: uint64(stat.Dev), Inode: uint64(stat.Ino), SHA256: hex.EncodeToString(sum[:])}, nil
}

const researchExportLockTag = "flip-research-export-lock-v1"

type researchExportLockState struct {
	Tag string `json:"tag"`
}

// Link a fully written temporary inode into place. A crash cannot leave an
// empty sidecar, and an existing pathname is never opened through a symlink.
func openResearchExportLock(path string) (*os.File, error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".research-lock-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if err := writeResearchExportLock(tmp, researchExportLockState{Tag: researchExportLockTag}); err != nil {
		return nil, err
	}
	if err := os.Link(tmp.Name(), path); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

// The caller holds flock. The tag is immutable; a second link is allowed
// only while recovering temporary names created before a process died.
func validateResearchExportLock(lock *os.File, singleLink bool) error {
	opened, err := lock.Stat()
	if err != nil {
		return err
	}
	path, err := os.Lstat(lock.Name())
	if err != nil {
		return err
	}
	stat, ok := opened.Sys().(*syscall.Stat_t)
	if !ok || !opened.Mode().IsRegular() || !path.Mode().IsRegular() || !os.SameFile(opened, path) || (singleLink && stat.Nlink != 1) {
		return fmt.Errorf("invalid lock sidecar")
	}
	if opened.Size() > 4096 {
		return fmt.Errorf("invalid lock sidecar")
	}
	raw := make([]byte, opened.Size())
	if _, err := lock.ReadAt(raw, 0); err != nil {
		return err
	}
	var state researchExportLockState
	if err := json.Unmarshal(raw, &state); err != nil || state.Tag != researchExportLockTag || string(raw) != `{"tag":"`+researchExportLockTag+`"}` {
		return fmt.Errorf("invalid lock sidecar")
	}
	return nil
}

func recoverResearchExportLockLinks(lock *os.File) error {
	if err := validateResearchExportLock(lock, false); err != nil {
		return err
	}
	opened, err := lock.Stat()
	if err != nil {
		return err
	}
	if err := removeResearchTemporaryLinks(lock.Name(), opened, ".research-lock-"); err != nil {
		return err
	}
	return validateResearchExportLock(lock, true)
}

func writeResearchExportLock(lock *os.File, state researchExportLockState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if _, err := lock.Write(raw); err != nil {
		return err
	}
	return lock.Sync()
}

func researchPublicationPath(lock *os.File) string { return lock.Name() + ".publication" }

// A private, synced inode is linked into place without replacing a marker.
// An interrupted private write can leave a temporary file but cannot corrupt
// the published marker or the stable lock.
func recordResearchPublication(lock *os.File, path string) error {
	if err := validateResearchExportLock(lock, true); err != nil {
		return err
	}
	identity, err := researchManifestIdentity(path)
	if err != nil {
		return err
	}
	marker := researchPublicationPath(lock)
	tmp, err := os.CreateTemp(filepath.Dir(marker), ".research-publication-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	raw, err := json.Marshal(identity)
	if err != nil {
		return err
	}
	if err := writeAndSyncResearchFile(tmp, raw, researchStagePublicationWrite); err != nil {
		return err
	}
	if err := os.Link(tmp.Name(), marker); err != nil {
		return err
	}
	return syncDir(filepath.Dir(marker))
}

// The caller holds the export lock. A crash after linking the marker but
// before removing its private name can leave the marker with two links.
// Remove only temporary names for that same inode; other links still fail
// the single-link check in readResearchPublication.
func recoverResearchPublicationLinks(lock *os.File) error {
	marker := researchPublicationPath(lock)
	published, err := os.Lstat(marker)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !published.Mode().IsRegular() {
		return nil
	}
	return removeResearchTemporaryLinks(marker, published, ".research-publication-")
}

// CreateTemp appends a random suffix. Durable names always contain another
// dot (.lock or .lock.publication), even when outPath starts with prefix.
func removeResearchTemporaryLinks(path string, published os.FileInfo, prefix string) error {
	dir := filepath.Dir(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	removed := false
	for _, entry := range entries {
		suffix, ok := strings.CutPrefix(entry.Name(), prefix)
		if !ok || suffix == "" || strings.Contains(suffix, ".") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() && os.SameFile(published, info) {
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			removed = true
		}
	}
	if removed {
		return syncDir(dir)
	}
	return nil
}

func readResearchPublication(lock *os.File) (*researchPublication, error) {
	marker := researchPublicationPath(lock)
	fd, err := syscall.Open(marker, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), marker)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || stat.Nlink != 1 || info.Size() > 4096 {
		return nil, fmt.Errorf("invalid publication marker")
	}
	raw := make([]byte, info.Size())
	if _, err := f.ReadAt(raw, 0); err != nil {
		return nil, err
	}
	var identity researchPublication
	if err := json.Unmarshal(raw, &identity); err != nil || identity.SHA256 == "" || identity.Inode == 0 {
		return nil, fmt.Errorf("invalid publication marker")
	}
	return &identity, nil
}

func clearResearchPublication(lock *os.File) error {
	if err := validateResearchExportLock(lock, true); err != nil {
		return err
	}
	if err := os.Remove(researchPublicationPath(lock)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return syncDir(filepath.Dir(lock.Name()))
}

// researchExportSyncDir is a test seam for publication ordering.
var researchExportSyncDir = syncDir

// publishResearchExport links the staged pair into place, manifest first.
// The destination lock serializes attempts; links still refuse to replace paths.
// The manifest directory entry is synced before the database becomes visible.
func publishResearchExport(lock *os.File, stagedOut, outPath string) error {
	manifestPath := ResearchManifestPath(outPath)
	if err := recordResearchPublication(lock, ResearchManifestPath(stagedOut)); err != nil {
		return fmt.Errorf("journal: research export: record publication: %w", err)
	}
	if err := os.Link(ResearchManifestPath(stagedOut), manifestPath); err != nil {
		return fmt.Errorf("journal: research export: publish manifest: %w", err)
	}
	dir := filepath.Dir(outPath)
	err := researchExportSyncDir(dir)
	if err == nil {
		err = reachResearchExportStage(researchStageManifestPublished)
	}
	if err == nil {
		err = os.Link(stagedOut, outPath)
	}
	if err != nil {
		return errors.Join(fmt.Errorf("journal: research export: publish: %w", err), os.Remove(manifestPath))
	}
	if err := researchExportSyncDir(dir); err != nil {
		publishErr := fmt.Errorf("journal: research export: publish: %w", err)
		removeErr := reachResearchExportStage(researchStageDatabaseRemoval)
		if removeErr == nil {
			removeErr = os.Remove(outPath)
		}
		if removeErr != nil {
			return errors.Join(publishErr, removeErr)
		}
		return errors.Join(publishErr, removeResearchManifestAfterDatabase(manifestPath))
	}
	// The pair is durable. A later attempt can retire a stale marker.
	_ = clearResearchPublication(lock)
	return nil
}

// A crash must never restore a database without its manifest. A retry may
// also observe an unlink that the previous attempt could not sync.
func removeResearchManifestAfterDatabase(path string) error {
	if err := researchExportSyncDir(filepath.Dir(path)); err != nil {
		return fmt.Errorf("sync database removal: %w", err)
	}
	return os.Remove(path)
}

// removeOrphanedResearchManifest removes only the manifest inode and bytes
// recorded before an interrupted link. Other manifests retain no-overwrite.
func removeOrphanedResearchManifest(lock *os.File, path string) error {
	identity, err := readResearchPublication(lock)
	if err != nil {
		return fmt.Errorf("journal: research export: read publication: %w", err)
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		if identity != nil {
			return clearResearchPublication(lock)
		}
		return nil
	} else if err != nil {
		return fmt.Errorf("journal: research export: manifest: %w", err)
	}
	if identity == nil {
		return fmt.Errorf("journal: research export: manifest %s already exists", path)
	}
	current, err := researchManifestIdentity(path)
	if err != nil || current != *identity {
		return fmt.Errorf("journal: research export: manifest %s already exists", path)
	}
	if err := removeResearchManifestAfterDatabase(path); err != nil {
		return fmt.Errorf("journal: research export: remove interrupted manifest: %w", err)
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		return err
	}
	return clearResearchPublication(lock)
}

// A process may die after linking the database but before removing the marker.
// A verified pair is still no-overwrite; this only retires its stale marker.
func clearCompletedResearchPublication(lock *os.File, outPath string) error {
	identity, err := readResearchPublication(lock)
	if err != nil || identity == nil {
		return err
	}
	current, err := researchManifestIdentity(ResearchManifestPath(outPath))
	if err != nil || current != *identity {
		return nil
	}
	if _, err := VerifyResearchExport(outPath); err != nil {
		return nil
	}
	return clearResearchPublication(lock)
}

// VerifyResearchExport reads the manifest of the export at outPath and checks
// that the database there is the one it was published with.
func VerifyResearchExport(outPath string) (ResearchManifest, error) {
	raw, err := os.ReadFile(ResearchManifestPath(outPath))
	if err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: manifest: %w", err)
	}
	var m ResearchManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: manifest: %w", err)
	}
	f, err := os.Open(outPath)
	if err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: %w", err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); m.DatabaseSHA256 == "" || got != m.DatabaseSHA256 {
		return ResearchManifest{}, fmt.Errorf("journal: research export: %s does not match its manifest", outPath)
	}
	return m, nil
}

// syncAndDigest flushes path to disk and returns its hex SHA-256.
func syncAndDigest(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(h, f)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// buildResearchJournal creates a journal at stagePath and fills it from the
// snapshot through the allowlist, in one transaction whose foreign keys are
// checked at commit.
func buildResearchJournal(ctx context.Context, snapshotPath, stagePath string) (ResearchManifest, error) {
	j, err := Open(stagePath)
	if err != nil {
		return ResearchManifest{}, err
	}
	defer j.Close()
	conn, err := j.db.Conn(ctx)
	if err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS src`, snapshotPath); err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: attach snapshot: %w", err)
	}
	defer conn.ExecContext(context.Background(), `DETACH DATABASE src`)
	if _, err := conn.ExecContext(ctx, `CREATE TEMP TABLE research_ids (kind TEXT NOT NULL, old NOT NULL, new NOT NULL,
		PRIMARY KEY (kind, old))`); err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: %w", err)
	}
	defer conn.ExecContext(context.Background(), `DROP TABLE temp.research_ids`)

	// Resolve the latest Suggestion name once per item. Each Offer can then
	// look it up without scanning the Suggestion history.
	if _, err := conn.ExecContext(ctx, `CREATE TEMP TABLE research_item_names (
		item_id INTEGER PRIMARY KEY, name TEXT NOT NULL) WITHOUT ROWID`); err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: create item names: %w", err)
	}
	defer conn.ExecContext(context.Background(), `DROP TABLE temp.research_item_names`)
	if _, err := conn.ExecContext(ctx, `INSERT INTO temp.research_item_names (item_id, name)
		SELECT item_id, name FROM (
			SELECT item_id, name, ROW_NUMBER() OVER (
				PARTITION BY item_id ORDER BY recommendation_id DESC
			) AS rank
			FROM src.suggestions
		) WHERE rank = 1`); err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: collect item names: %w", err)
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: %w", err)
	}
	defer tx.Rollback()
	// A paired Offer names its original in the same table, so the rows are
	// checked together at commit rather than one at a time.
	if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON`); err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: %w", err)
	}
	if err := mapResearchIDs(ctx, tx); err != nil {
		return ResearchManifest{}, err
	}
	m := ResearchManifest{RowCounts: map[string]int64{}, Accounts: []string{}}
	for _, t := range researchTables {
		names := make([]string, len(t.columns))
		values := make([]string, len(t.columns))
		for i, c := range t.columns {
			names[i], values[i] = c.name, c.value
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO main.`+t.name+` (`+strings.Join(names, ", ")+`)
			SELECT `+strings.Join(values, ", ")+` FROM src.`+t.name+` AS s`)
		if err != nil {
			return ResearchManifest{}, fmt.Errorf("journal: research export: copy %s: %w", t.name, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return ResearchManifest{}, fmt.Errorf("journal: research export: copy %s: %w", t.name, err)
		}
		m.RowCounts[t.name] = n
	}
	rows, err := tx.QueryContext(ctx, `SELECT user_id FROM main.users ORDER BY user_id`)
	if err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: %w", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return ResearchManifest{}, fmt.Errorf("journal: research export: %w", err)
		}
		m.Accounts = append(m.Accounts, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ResearchManifest{}, fmt.Errorf("journal: research export: commit: %w", err)
	}
	return m, nil
}

// mapResearchIDs draws a fresh replacement for every distinct source value
// of every pseudonymized column.
func mapResearchIDs(ctx context.Context, tx *sql.Tx) error {
	// Source Recommendation and Decision row ids are reserved alongside the
	// replacements, so no exported integer id repeats a production one and
	// the two families never share a value.
	used := map[int64]bool{}
	for _, source := range [][2]string{{"recommendations", "recommendation_id"}, {"decisions", "row_id"}} {
		values, err := distinctResearchValues(ctx, tx, source[0], source[1])
		if err != nil {
			return err
		}
		for _, value := range values {
			used[value.(int64)] = true
		}
	}
	seen := map[researchIDKind]map[any]bool{}
	for _, t := range researchTables {
		for _, c := range t.columns {
			if c.kind == "" {
				continue
			}
			values, err := distinctResearchValues(ctx, tx, t.name, c.name)
			if err != nil {
				return err
			}
			if seen[c.kind] == nil {
				seen[c.kind] = map[any]bool{}
			}
			var unmapped []any
			for _, old := range values {
				if !seen[c.kind][old] {
					seen[c.kind][old] = true
					unmapped = append(unmapped, old)
				}
			}
			replacements, err := newResearchIDs(c.kind, len(unmapped), used)
			if err != nil {
				return err
			}
			for i, old := range unmapped {
				if _, err := tx.ExecContext(ctx, `INSERT INTO temp.research_ids (kind, old, new) VALUES (?, ?, ?)`,
					string(c.kind), old, replacements[i]); err != nil {
					return fmt.Errorf("journal: research export: map %s.%s: %w", t.name, c.name, err)
				}
			}
		}
	}
	return nil
}

// distinctResearchValues returns a column's distinct non-NULL values in
// ascending order.
func distinctResearchValues(ctx context.Context, tx *sql.Tx, table, column string) ([]any, error) {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT `+column+` FROM src.`+table+` WHERE `+column+` IS NOT NULL ORDER BY `+column)
	if err != nil {
		return nil, fmt.Errorf("journal: research export: read %s.%s: %w", table, column, err)
	}
	defer rows.Close()
	var values []any
	for rows.Next() {
		var v any
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("journal: research export: read %s.%s: %w", table, column, err)
		}
		values = append(values, v)
	}
	return values, rows.Err()
}

// newResearchIDs draws n replacements of kind. Integer replacements avoid
// used, are added to it, and come back ascending: assigned to ascending
// source ids they keep the order the journal breaks same-millisecond ties by.
func newResearchIDs(kind researchIDKind, n int, used map[int64]bool) ([]any, error) {
	out := make([]any, 0, n)
	switch kind {
	case researchAccountHash, researchRecommendation, researchDecisionRow:
		ids := make([]int64, 0, n)
		for len(ids) < n {
			var b [8]byte
			if _, err := rand.Read(b[:]); err != nil {
				return nil, fmt.Errorf("journal: research export: %w", err)
			}
			// An account hash is positive and never -1, the value the column
			// refuses; Recommendation and Decision row ids stay within the
			// schema's JSON-safe range.
			id := int64(binary.BigEndian.Uint64(b[:])>>2) + 1
			if kind != researchAccountHash {
				id = int64(binary.BigEndian.Uint64(b[:])%uint64(MaxSafeInteger)) + 1
			}
			if !used[id] {
				used[id] = true
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		for _, id := range ids {
			out = append(out, id)
		}
	default:
		for range n {
			id, err := uuid.NewRandom()
			if err != nil {
				return nil, fmt.Errorf("journal: research export: %w", err)
			}
			out = append(out, id.String())
		}
	}
	return out, nil
}

func writeResearchManifest(path string, m ResearchManifest) error {
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("journal: research export: manifest: %w", err)
	}
	body = append(body, '\n')
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, journalFileMode)
	if err != nil {
		return fmt.Errorf("journal: research export: manifest: %w", err)
	}
	err = writeAndSyncResearchFile(f, body, researchStageManifestWrite)
	if err = errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("journal: research export: manifest: %w", err)
	}
	return nil
}

func writeAndSyncResearchFile(f *os.File, body []byte, stage researchExportStage) error {
	half := len(body) / 2
	if _, err := f.Write(body[:half]); err != nil {
		return err
	}
	if err := reachResearchExportStage(stage); err != nil {
		return err
	}
	if _, err := f.Write(body[half:]); err != nil {
		return err
	}
	return f.Sync()
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
