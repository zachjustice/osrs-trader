package artifactstore

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"filippo.io/age"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journalbackup"
)

const (
	testAccessKey = "AKIDTESTSENTINEL01"
	testSecret    = "secret/SENTINEL+value-never-printed"
)

// fakeBucket is an S3-compatible endpoint that only accepts new objects: a PUT
// carrying If-None-Match: * under an unused key. It records every request so
// a test can see exactly what the publisher asked for.
type fakeBucket struct {
	mu       sync.Mutex
	objects  map[string][]byte
	requests []string
	// answer, when set, replaces the response to every request.
	answer func(w http.ResponseWriter)
	// lockExisting answers a collision as R2 does when a bucket lock rule
	// covers the key: 409 ObjectLockedByBucketPolicy instead of 412.
	lockExisting bool
}

func newFakeBucket(t *testing.T) (*fakeBucket, *httptest.Server) {
	f := &fakeBucket{objects: map[string][]byte{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeBucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI()+" If-None-Match="+r.Header.Get("If-None-Match"))
	if f.answer != nil {
		f.answer(w)
		return
	}
	if r.Method != http.MethodPut || r.Header.Get("If-None-Match") != "*" || r.URL.RawQuery != "" {
		http.Error(w, "only conditional creates", http.StatusMethodNotAllowed)
		return
	}
	if !strings.Contains(r.Header.Get("Authorization"), "Credential="+testAccessKey+"/") {
		http.Error(w, "unsigned", http.StatusForbidden)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	sha, md := sha256.Sum256(body), md5.Sum(body)
	if r.Header.Get("X-Amz-Content-Sha256") != hex.EncodeToString(sha[:]) || r.Header.Get("Content-MD5") != base64.StdEncoding.EncodeToString(md[:]) {
		http.Error(w, "<Error><Code>BadDigest</Code></Error>", http.StatusBadRequest)
		return
	}
	if _, ok := f.objects[r.URL.Path]; ok {
		if f.lockExisting {
			http.Error(w, "<Error><Code>ObjectLockedByBucketPolicy</Code></Error>", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	f.objects[r.URL.Path] = body
}

func testEnv(endpoint string) map[string]string {
	return map[string]string{
		EnvEndpoint: endpoint, EnvRegion: "us-east-1", EnvBucket: "flip-backups",
		EnvAccessKeyID: testAccessKey, EnvSecretAccessKey: testSecret,
	}
}

func newTestStore(t *testing.T, endpoint string) *S3 {
	t.Helper()
	env := testEnv(endpoint)
	cfg, err := LoadConfig(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	return NewS3(cfg)
}

func requireNoCredential(t *testing.T, text string) {
	t.Helper()
	if strings.Contains(text, testSecret) || strings.Contains(text, testAccessKey) {
		t.Errorf("%q carries the credential", text)
	}
}

// The host's half has nothing to call but Publish, and Publish asks for
// nothing but a conditional create, so no code path on the host can read,
// list, overwrite or delete a published artifact.
func TestHostSideStoreCanOnlyCreate(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[Publisher](), reflect.TypeFor[*S3]()} {
		var methods []string
		for m := range typ.Methods() {
			methods = append(methods, m.Name)
		}
		if strings.Join(methods, ",") != "Publish" {
			t.Errorf("%v offers %v, want Publish only", typ, methods)
		}
	}
	var _ Publisher = (*S3)(nil)

	bucket, srv := newFakeBucket(t)
	store := newTestStore(t, srv.URL)
	first, second := []byte("first artifact"), []byte("a replacement")
	if err := store.Publish(context.Background(), "hourly/a.age", bytes.NewReader(first), int64(len(first))); err != nil {
		t.Fatal(err)
	}
	err := store.Publish(context.Background(), "hourly/a.age", bytes.NewReader(second), int64(len(second)))
	if !errors.Is(err, ErrExists) || Retryable(err) {
		t.Fatalf("publishing over an existing name = %v, want a final ErrExists", err)
	}
	if got := bucket.objects["/flip-backups/hourly/a.age"]; !bytes.Equal(got, first) {
		t.Errorf("stored object = %q after a collision, want the first artifact kept", got)
	}
	want := []string{
		"PUT /flip-backups/hourly/a.age If-None-Match=*",
		"PUT /flip-backups/hourly/a.age If-None-Match=*",
	}
	if !reflect.DeepEqual(bucket.requests, want) {
		t.Errorf("requests = %v, want only conditional PUTs %v", bucket.requests, want)
	}
}

// Every run after a UTC day's first asks for that day's daily name again, so
// under an R2 bucket lock the collision must still read as "already published"
// rather than a failed backup.
func TestCollisionUnderABucketLockIsErrExists(t *testing.T) {
	bucket, srv := newFakeBucket(t)
	bucket.lockExisting = true
	store := newTestStore(t, srv.URL)
	first, later := []byte("first artifact"), []byte("a later run")
	if err := store.Publish(context.Background(), "daily/d.age", bytes.NewReader(first), int64(len(first))); err != nil {
		t.Fatal(err)
	}
	err := store.Publish(context.Background(), "daily/d.age", bytes.NewReader(later), int64(len(later)))
	if !errors.Is(err, ErrExists) || Retryable(err) {
		t.Fatalf("publishing over a locked name = %v, want a final ErrExists", err)
	}
	if got := bucket.objects["/flip-backups/daily/d.age"]; !bytes.Equal(got, first) {
		t.Errorf("stored object = %q after a collision, want the first artifact kept", got)
	}
}

func TestPublishedArtifactRoundTripsWithAThrowawayIdentity(t *testing.T) {
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	journalBytes := []byte("SQLite format 3\x00 stand-in journal bytes")
	snapshot := filepath.Join(dir, "snapshot.db")
	if err := os.WriteFile(snapshot, journalBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	artifact, err := journalbackup.Write(context.Background(), dir, journalbackup.Manifest{SchemaVersion: 7, SnapshotAtMs: 1_790_000_000_000}, nil, in, []age.Recipient{identity.Recipient()})
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(artifact.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	bucket, srv := newFakeBucket(t)
	key := "hourly/" + filepath.Base(artifact.Path)
	if err := newTestStore(t, srv.URL).Publish(context.Background(), key, f, artifact.Size); err != nil {
		t.Fatal(err)
	}
	stored := bucket.objects["/flip-backups/"+key]
	if int64(len(stored)) != artifact.Size {
		t.Fatalf("stored %d bytes, artifact is %d", len(stored), artifact.Size)
	}
	plain, err := age.Decrypt(bytes.NewReader(stored), identity)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(plain)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	members := map[string][]byte{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		members[h.Name], _ = io.ReadAll(tr)
	}
	var m journalbackup.Manifest
	if err := json.Unmarshal(members[journalbackup.ManifestName], &m); err != nil || m.SchemaVersion != 7 || m.SnapshotAtMs != 1_790_000_000_000 {
		t.Errorf("manifest = %+v, %v", m, err)
	}
	if !bytes.Equal(members[journalbackup.JournalName], journalBytes) {
		t.Errorf("journal = %q, want the snapshot's bytes", members[journalbackup.JournalName])
	}
}

func TestPublishFailuresAreActionableAndCarryNoCredential(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		retryable bool
		want      string
	}{
		{"refused credential", http.StatusForbidden,
			"<Error><Code>InvalidAccessKeyId</Code><AWSAccessKeyId>" + testAccessKey + "</AWSAccessKeyId></Error>",
			false, "HTTP 403 InvalidAccessKeyId; check FLIP_BACKUP_S3_ACCESS_KEY_ID and FLIP_BACKUP_S3_SECRET_ACCESS_KEY"},
		{"missing bucket", http.StatusNotFound, "<Error><Code>NoSuchBucket</Code></Error>", false, "check FLIP_BACKUP_S3_BUCKET"},
		{"wrong region", http.StatusMovedPermanently, "", false, "check FLIP_BACKUP_S3_ENDPOINT and FLIP_BACKUP_S3_REGION"},
		{"outage", http.StatusServiceUnavailable, "<Error><Code>" + testSecret + "</Code></Error>", true, "HTTP 503; the provider is failing"},
		{"throttled", http.StatusTooManyRequests, "<Error><Code>SlowDown</Code></Error>", true, "HTTP 429 SlowDown"},
		{"other conflict", http.StatusConflict, "<Error><Code>OperationAborted</Code></Error>", false, "HTTP 409 OperationAborted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bucket, srv := newFakeBucket(t)
			bucket.answer = func(w http.ResponseWriter) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}
			err := newTestStore(t, srv.URL).Publish(context.Background(), "hourly/a.age", strings.NewReader("x"), 1)
			if err == nil || !strings.Contains(err.Error(), tc.want) || Retryable(err) != tc.retryable {
				t.Fatalf("Publish = %v (retryable %v), want %q (retryable %v)", err, Retryable(err), tc.want, tc.retryable)
			}
			requireNoCredential(t, err.Error())
		})
	}

	_, srv := newFakeBucket(t)
	store := newTestStore(t, srv.URL)
	srv.Close()
	err := store.Publish(context.Background(), "hourly/a.age", strings.NewReader("x"), 1)
	if err == nil || !strings.Contains(err.Error(), "could not reach FLIP_BACKUP_S3_ENDPOINT") || !Retryable(err) {
		t.Fatalf("Publish to a closed endpoint = %v", err)
	}
	if strings.Contains(err.Error(), "flip-backups") {
		t.Errorf("unreachable error quotes the request URL: %v", err)
	}
	requireNoCredential(t, err.Error())

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := store.Publish(ctx, "hourly/a.age", strings.NewReader("x"), 1); !errors.Is(err, context.Canceled) || Retryable(err) {
		t.Errorf("cancelled Publish = %v, want a final cancellation", err)
	}
	if err := store.Publish(context.Background(), "../escape", strings.NewReader("x"), 1); err == nil {
		t.Error("Publish accepted a key outside a prefix")
	}
}

func TestLoadConfigFailsClosedNamingTheSettingNotItsValue(t *testing.T) {
	const sentinel = "value-sentinel-0123456789"
	for _, tc := range []struct {
		field, value string
	}{
		{EnvEndpoint, ""},
		{EnvEndpoint, "http://storage.example.com"},
		{EnvEndpoint, "https://storage.example.com/" + sentinel},
		{EnvEndpoint, "https://" + sentinel + ":x@storage.example.com"},
		{EnvRegion, ""},
		{EnvRegion, "US East " + sentinel},
		{EnvBucket, ""},
		{EnvBucket, "Bucket_" + sentinel},
		{EnvAccessKeyID, ""},
		{EnvAccessKeyID, "key " + sentinel},
		{EnvSecretAccessKey, ""},
		{EnvSecretAccessKey, sentinel + " with a space"},
	} {
		t.Run(tc.field+"="+tc.value, func(t *testing.T) {
			env := testEnv("https://storage.example.com")
			env[tc.field] = tc.value
			_, err := LoadConfig(func(k string) string { return env[k] })
			var cfgErr *ConfigError
			if !errors.As(err, &cfgErr) || cfgErr.Field != tc.field {
				t.Fatalf("LoadConfig = %v, want a ConfigError for %s", err, tc.field)
			}
			if strings.Contains(err.Error(), sentinel) {
				t.Errorf("error %q carries the value", err)
			}
			requireNoCredential(t, err.Error())
		})
	}

	for _, endpoint := range []string{"https://s3.us-east-1.amazonaws.com", "https://acct.r2.cloudflarestorage.com/", "http://127.0.0.1:9000", "http://localhost:9000"} {
		env := testEnv(endpoint)
		cfg, err := LoadConfig(func(k string) string { return env[k] })
		if err != nil {
			t.Errorf("LoadConfig(%s) = %v", endpoint, err)
			continue
		}
		for _, rendered := range []string{cfg.String(), fmt.Sprintf("%v %+v %#v %s", cfg, cfg, cfg, cfg)} {
			requireNoCredential(t, rendered)
		}
	}
}

// The readiness probe dials the endpoint's host, on 443 unless the endpoint
// names a port, and skips a loopback http endpoint that has no TLS.
func TestTLSProbeTarget(t *testing.T) {
	for endpoint, want := range map[string]string{
		"https://acct.r2.cloudflarestorage.com/": "acct.r2.cloudflarestorage.com:443",
		"https://127.0.0.1:9443":                 "127.0.0.1:9443",
		"http://127.0.0.1:9000":                  "",
	} {
		env := testEnv(endpoint)
		cfg, err := LoadConfig(func(k string) string { return env[k] })
		if err != nil {
			t.Fatal(err)
		}
		target, ok := cfg.TLSProbeTarget()
		if ok != (want != "") || target.Addr != want {
			t.Errorf("%s: target %q (ok %v), want %q", endpoint, target.Addr, ok, want)
		}
		if ok && target.ServerName != strings.Split(want, ":")[0] {
			t.Errorf("%s: ServerName = %q", endpoint, target.ServerName)
		}
	}
}
