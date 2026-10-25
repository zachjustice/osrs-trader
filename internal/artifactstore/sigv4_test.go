package artifactstore

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// The two examples from Amazon's "Signature Calculations for the
// Authorization Header" S3 documentation, so the signer is checked against
// the provider's arithmetic rather than a second copy of its own.
func TestSignMatchesAmazonsPublishedExamples(t *testing.T) {
	cred := credentials{accessKeyID: "AKIAIOSFODNN7EXAMPLE", secretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}
	at := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, method, url, payload string
		headers                    map[string]string
		wantSigned, wantSignature  string
	}{
		{
			name: "GET object", method: http.MethodGet, url: "https://examplebucket.s3.amazonaws.com/test.txt",
			payload:       "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			headers:       map[string]string{"Range": "bytes=0-9"},
			wantSigned:    "host;range;x-amz-content-sha256;x-amz-date",
			wantSignature: "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41",
		},
		{
			name: "PUT object", method: http.MethodPut, url: "https://examplebucket.s3.amazonaws.com/test$file.text",
			payload:       "44ce7dd67c959e0d3524ffac1771dfbba87d2b6b4b4e99e42034a8b803f8b072",
			headers:       map[string]string{"Date": "Fri, 24 May 2013 00:00:00 GMT", "X-Amz-Storage-Class": "REDUCED_REDUNDANCY"},
			wantSigned:    "date;host;x-amz-content-sha256;x-amz-date;x-amz-storage-class",
			wantSignature: "98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, tc.url, nil)
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			sign(req, tc.payload, cred, "us-east-1", at)
			want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request,SignedHeaders=" +
				tc.wantSigned + ",Signature=" + tc.wantSignature
			if got := req.Header.Get("Authorization"); got != want {
				t.Errorf("Authorization =\n%s\nwant\n%s", got, want)
			}
			if strings.Contains(req.Header.Get("Authorization"), cred.secretAccessKey) {
				t.Error("Authorization carries the secret")
			}
		})
	}
}
