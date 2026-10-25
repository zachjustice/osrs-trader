package harness

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// FakeS3 is a loopback S3-compatible endpoint that accepts only new objects:
// a path-style PUT carrying If-None-Match: * under a key it does not hold,
// signed with AccessKeyID, whose body matches its signed SHA-256 and its
// Content-MD5. It answers 412 to a name it holds and 405 to every other
// request, so a client that tried to read, list, overwrite or delete would
// fail its test, and Requests shows what it asked for.
type FakeS3 struct {
	URL string

	mu       sync.Mutex
	objects  map[string][]byte
	requests []string
	status   int
}

// The fake's bucket and the host credential flip publishes with.
const (
	FakeS3Bucket          = "flip-backups"
	FakeS3AccessKeyID     = "AKIDE2EFAKES3HOST01"
	FakeS3SecretAccessKey = "e2e-fake-s3-secret/SENTINEL+0123456789"
)

// StartFakeS3 starts a fake bucket that lives as long as t.
func StartFakeS3(t *testing.T) *FakeS3 {
	t.Helper()
	f := &FakeS3{objects: map[string][]byte{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	f.URL = srv.URL
	return f
}

// Env is the FLIP_BACKUP_S3_* deployment environment pointing at the fake.
func (f *FakeS3) Env() map[string]string {
	return map[string]string{
		"FLIP_BACKUP_S3_ENDPOINT":          f.URL,
		"FLIP_BACKUP_S3_REGION":            "auto",
		"FLIP_BACKUP_S3_BUCKET":            FakeS3Bucket,
		"FLIP_BACKUP_S3_ACCESS_KEY_ID":     FakeS3AccessKeyID,
		"FLIP_BACKUP_S3_SECRET_ACCESS_KEY": FakeS3SecretAccessKey,
	}
}

// FailWith makes every later request answer status, as a provider outage
// would; 0 restores normal service.
func (f *FakeS3) FailWith(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = status
}

// Objects returns a copy of the stored objects by key within the bucket.
func (f *FakeS3) Objects() map[string][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.objects)
}

// Requests returns "METHOD /path If-None-Match=value" for every request.
func (f *FakeS3) Requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func (f *FakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI()+" If-None-Match="+r.Header.Get("If-None-Match"))
	if f.status != 0 {
		w.WriteHeader(f.status)
		return
	}
	key, inBucket := strings.CutPrefix(r.URL.Path, "/"+FakeS3Bucket+"/")
	if r.Method != http.MethodPut || r.Header.Get("If-None-Match") != "*" || r.URL.RawQuery != "" || !inBucket || key == "" {
		http.Error(w, "<Error><Code>MethodNotAllowed</Code></Error>", http.StatusMethodNotAllowed)
		return
	}
	if !strings.Contains(r.Header.Get("Authorization"), "Credential="+FakeS3AccessKeyID+"/") {
		http.Error(w, "<Error><Code>AccessDenied</Code></Error>", http.StatusForbidden)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "<Error><Code>IncompleteBody</Code></Error>", http.StatusBadRequest)
		return
	}
	sha, md := sha256.Sum256(body), md5.Sum(body)
	if r.Header.Get("X-Amz-Content-Sha256") != hex.EncodeToString(sha[:]) || r.Header.Get("Content-MD5") != base64.StdEncoding.EncodeToString(md[:]) {
		http.Error(w, "<Error><Code>BadDigest</Code></Error>", http.StatusBadRequest)
		return
	}
	if _, ok := f.objects[key]; ok {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	f.objects[key] = body
}
