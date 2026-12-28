package httpapi

import (
	"crypto/rand"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func TestPlatformFileStorage(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	f := cvBNewHTTPFixture(t)
	admin := f.user
	if _, err := f.s.GrantPlatformAdmin(admin.LoginName); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutUser(domain.User{LoginName: "files-member"}); err != nil {
		t.Fatal(err)
	}
	member, ok := f.s.UserByLoginName("files-member")
	if !ok {
		t.Fatal("member")
	}
	call := func(user domain.User, method, body string, badOrigin bool, code int) map[string]any {
		t.Helper()
		path := "/api/platform/file-storage"
		if method == "POST" {
			path += "/test"
		}
		req := authedRequest(t, httptest.NewRequest(method, path, strings.NewReader(body)), user)
		req.Header.Set("Content-Type", "application/json")
		if badOrigin {
			req.Header.Set("Origin", "https://other.invalid")
		}
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, req)
		if w.Code != code || !badOrigin && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s status %d want %d", method, w.Code, code)
		}
		for _, s := range []string{os.Getenv("MINIO_ROOT_PASSWORD"), os.Getenv("MINIO_ROOT_USER"), "exposure-marker", "secretKey", "accessKey"} {
			if s != "" && strings.Contains(w.Body.String(), s) {
				t.Fatal("credential exposed")
			}
		}
		var out map[string]any
		if json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal("invalid response")
		}
		return out
	}
	want := func(v map[string]any, endpoint, bucket string) {
		t.Helper()
		if len(v) != 4 || v["enabled"] != (endpoint != "") || v["credentialsConfigured"] != (endpoint != "") || v["endpoint"] != endpoint || v["bucket"] != bucket {
			t.Fatal("client contract mismatch")
		}
	}
	for _, m := range []string{"PUT", "GET", "POST", "DELETE"} {
		call(member, m, "{}", false, 403)
		if m != "GET" {
			call(admin, m, "{}", true, 403)
		}
	}
	want(call(admin, "GET", "", false, 200), "", "")
	for _, raw := range []string{`{"accessKey":"exposure-marker"}`, `{"exposure-marker":42}`, `{} {}`} {
		call(admin, "PUT", raw, false, 400)
	}
	want(call(admin, "DELETE", "", false, 200), "", "")
	endpoint := os.Getenv("LOOPFORGE_TEST_MINIO_ENDPOINT")
	if endpoint == "" {
		return
	}
	t.Log("verifying real MinIO")
	key, secret := os.Getenv("MINIO_ROOT_USER"), os.Getenv("MINIO_ROOT_PASSWORD")
	c, e := minio.New(strings.TrimPrefix(endpoint, "http://"), &minio.Options{Creds: credentials.NewStaticV4(key, secret, ""), Secure: false})
	if e != nil {
		t.Fatal("test client")
	}
	bucket := "admin-" + strings.ToLower(rand.Text())
	if e = c.MakeBucket(t.Context(), bucket, minio.MakeBucketOptions{}); e != nil {
		t.Fatal("fixture bucket")
	}
	body := func(b, k, s string) string {
		v, _ := json.Marshal(repo.FileStorageInput{Endpoint: endpoint, Bucket: b, AccessKey: k, SecretKey: s})
		return string(v)
	}
	full := body(bucket, key, secret)
	if v := call(admin, "POST", full, false, 200); len(v) != 1 || v["ok"] != true {
		t.Fatal("test response")
	}
	want(call(admin, "GET", "", false, 200), "", "")
	want(call(admin, "PUT", full, false, 200), endpoint, bucket)
	want(call(admin, "GET", "", false, 200), endpoint, bucket)
	call(admin, "POST", body(bucket, "", ""), false, 200)
	call(admin, "PUT", body(bucket+"-other", "", ""), false, 400)
	call(admin, "PUT", body(bucket, key, "exposure-marker"), false, 503)
	want(call(admin, "GET", "", false, 200), endpoint, bucket)
	want(call(admin, "DELETE", "", false, 200), "", "")
	call(admin, "POST", body(bucket, "", ""), false, 400)
}
