package backends

import (
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/phires/go-guerrilla/mail"
)

func s3TestConfig(server *httptest.Server) BackendConfig {
	return BackendConfig{
		"save_process":         "S3",
		"s3_endpoint":          server.Listener.Addr().String(),
		"s3_bucket_name":       "mail-test",
		"s3_region":            "eu-central-1",
		"s3_use_tls":           false,
		"s3_access_key_id":     "test-key",
		"s3_secret_access_key": "test-secret",
	}
}

func TestS3Message(t *testing.T) {
	uploads := make(chan objectUpload, 1)
	store := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.Header.Get("Content-Type") != "message/rfc822" || r.Header.Get("If-None-Match") != "*" {
			t.Errorf("unexpected upload: %s %s, headers %v", r.Method, r.URL, r.Header)
		}
		auth := r.Header.Get("Authorization")
		if !strings.Contains(auth, "Credential=env-key/") || !strings.Contains(auth, "/eu-central-1/s3/aws4_request") || r.Header.Get("X-Amz-Security-Token") != "env-token" {
			t.Errorf("expected a signed upload using the configured region and environment credentials")
		}
		captureObjectUpload(t, r, uploads)
	}))
	t.Cleanup(store.Close)
	cert := filepath.Join(t.TempDir(), "store.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: store.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", cert)
	t.Setenv("AWS_ACCESS_KEY_ID", "env-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "env-secret")
	t.Setenv("AWS_SESSION_TOKEN", "env-token")

	g := startObjectBackend(t, BackendConfig{
		"save_process":      "Hasher|Header|S3",
		"primary_mail_host": "example.org",
		"s3_endpoint":       store.Listener.Addr().String(),
		"s3_bucket_name":    "mail-test",
		"s3_region":         "eu-central-1",
		"s3_prefix":         "inbox/",
	})
	checkObjectMessage(t, g, uploads, "/mail-test/inbox/")
}

func TestS3WithoutHasher(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("unexpected S3 request: %s %s", r.Method, r.URL)
		}
		if !strings.Contains(r.Header.Get("Authorization"), "Credential=test-key/") || r.Header.Get("X-Amz-Security-Token") != "test-token" {
			t.Error("expected credentials from the config")
		}
		io.Copy(io.Discard, r.Body)
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
	}))
	t.Cleanup(store.Close)
	cfg := s3TestConfig(store)
	cfg["validate_process"] = "S3"
	cfg["s3_session_token"] = "test-token"
	g := startObjectBackend(t, cfg)
	e := mail.NewEnvelope("192.0.2.1", 1)
	for i := 0; i < 2; i++ {
		prev := e.QueuedId
		e.PushRcpt(mail.Address{User: strings.Repeat("x", 256), Host: "example.org"})
		if err := g.ValidateRcpt(e); err != nil {
			t.Fatal("S3 must leave validation to other processors:", err)
		}
		e.Data.WriteString("Subject: test\n\nbody\n")
		g.Process(e, TaskTest)
		if res := g.Process(e, TaskSaveMail); res.Code() != 250 || e.QueuedId == "" || e.QueuedId == prev {
			t.Fatalf("expected a fresh ID for each message, previous ID %q, got %q", prev, res)
		}
		mu.Lock()
		if len(paths) != i+1 || paths[i] != "/mail-test/"+e.QueuedId {
			t.Errorf("expected one PUT per message under its queue ID, got %v for ID %s", paths, e.QueuedId)
		}
		mu.Unlock()
		e.ResetTransaction()
	}
}

func TestS3Failure(t *testing.T) {
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusPreconditionFailed)
		io.WriteString(w, "<Error><Code>PreconditionFailed</Code><Message>private detail</Message></Error>")
	}))
	t.Cleanup(store.Close)
	g := startObjectBackend(t, s3TestConfig(store))
	e := testEnvelope()
	e.Hashes = []string{"already-taken"}
	prev := e.QueuedId
	if res := g.Process(e, TaskSaveMail); res.String() != "451 4.3.0 Error: could not save email" || e.QueuedId != prev {
		t.Fatalf("failed delivery returned %q, queue ID %q", res, e.QueuedId)
	}
}

func TestS3Timeout(t *testing.T) {
	testObjectTimeout(t, s3TestConfig)
}

func TestS3BucketSetup(t *testing.T) {
	for _, tc := range []struct {
		name                string
		headStatus          int
		wantCreate, wantErr bool
	}{
		{"existing", http.StatusOK, false, false},
		{"missing", http.StatusNotFound, true, false},
		{"forbidden", http.StatusForbidden, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var checked, created atomic.Bool
			store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.TrimSuffix(r.URL.Path, "/") != "/mail-test" {
					t.Errorf("unexpected bucket path %s", r.URL)
				}
				switch r.Method {
				case http.MethodHead:
					checked.Store(true)
					w.WriteHeader(tc.headStatus)
				case http.MethodPut:
					created.Store(true)
					body, err := io.ReadAll(r.Body)
					if err != nil || !strings.Contains(string(body), "eu-central-1") {
						t.Errorf("missing location in %q, err %v", body, err)
					}
				default:
					t.Errorf("unexpected S3 request: %s %s", r.Method, r.URL)
				}
			}))
			t.Cleanup(store.Close)
			cfg := s3TestConfig(store)
			cfg["s3_create_bucket"] = true
			var s S3Processor
			defer s.Shutdown()
			err := s.Initialize(cfg)
			if (err != nil) != tc.wantErr || !checked.Load() || created.Load() != tc.wantCreate {
				t.Fatalf("checked=%v, created=%v, err=%v", checked.Load(), created.Load(), err)
			}
		})
	}
}

func TestS3InvalidConfig(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	t.Setenv("AWS_SESSION_TOKEN", "")
	for _, tc := range []struct {
		field string
		value any
	}{
		{"s3_bucket_name", "bad/name"},
		{"s3_endpoint", "example.org/path"},
		{"s3_prefix", strings.Repeat("x", 993)},
		{"s3_prefix", 42},
		{"s3_use_tls", "false"},
		{"s3_create_bucket", "true"},
		{"s3_access_key_id", ""},
		{"s3_secret_access_key", ""},
	} {
		t.Run(tc.field, func(t *testing.T) {
			cfg := BackendConfig{
				"s3_bucket_name":       "mail-test",
				"s3_endpoint":          "example.org",
				"s3_access_key_id":     "test-key",
				"s3_secret_access_key": "test-secret",
			}
			cfg[tc.field] = tc.value
			var s S3Processor
			if err := s.Initialize(cfg); err == nil || !strings.Contains(err.Error(), tc.field) || strings.Contains(err.Error(), "test-secret") {
				t.Fatalf("expected a safe configuration error about %s, got %v", tc.field, err)
			}
		})
	}
}
