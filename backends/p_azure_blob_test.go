package backends

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func azureTestConfig(t *testing.T, store *httptest.Server) BackendConfig {
	t.Helper()
	t.Setenv("AZURE_STORAGE_CONNECTION_STRING", "BlobEndpoint="+store.URL+"/testaccount;AccountName=testaccount;AccountKey=dGVzdA==")
	return BackendConfig{"save_process": "AzureBlob", "azure_container": "mail-test"}
}

func TestAzureBlobMessage(t *testing.T) {
	const prefix = "inbox/Grüße #1?/"
	uploads := make(chan objectUpload, 1)
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.RawQuery != "" || r.Header.Get("x-ms-blob-type") != "BlockBlob" ||
			r.Header.Get("x-ms-blob-content-type") != "message/rfc822" || r.Header.Get("If-None-Match") != "*" {
			t.Errorf("unexpected Azure upload: %s %s", r.Method, r.URL.Path)
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "SharedKey testaccount:") {
			t.Error("expected a signed upload using the storage account key")
		}
		captureObjectUpload(t, r, uploads)
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(store.Close)
	cfg := azureTestConfig(t, store)
	cfg["azure_prefix"] = prefix
	cfg["save_process"] = "Hasher|Header|AzureBlob"
	cfg["primary_mail_host"] = "example.org"
	g := startObjectBackend(t, cfg)
	checkObjectMessage(t, g, uploads, "/testaccount/mail-test/"+prefix)
}

func TestAzureBlobTimeout(t *testing.T) {
	testObjectTimeout(t, func(store *httptest.Server) BackendConfig {
		return azureTestConfig(t, store)
	})
}

func TestAzureBlobIdentity(t *testing.T) {
	// A configured account must not be redirected by an unrelated connection string.
	t.Setenv("AZURE_STORAGE_CONNECTION_STRING", "invalid")
	t.Setenv("AZURE_TOKEN_CREDENTIALS", "ManagedIdentityCredential")
	var a AzureBlobProcessor
	if err := a.Initialize(BackendConfig{"azure_storage_account": "testaccount", "azure_container": "incoming-mails"}); err != nil {
		t.Fatal(err)
	}
	client, err := a.newClient("message")
	if err != nil {
		t.Fatal(err)
	}
	if got := client.URL(); got != "https://testaccount.blob.core.windows.net/incoming-mails/message" {
		t.Fatalf("unexpected Azure URL: %q", got)
	}
}

func TestAzureBlobFailedCommit(t *testing.T) {
	// A large mail first stages blocks. Only the commit makes it a delivery.
	var staged, commits atomic.Int32
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if r.URL.Query().Get("sig") != "secret-token" {
			t.Error("missing SAS token")
		}
		switch r.URL.Query().Get("comp") {
		case "block":
			staged.Add(1)
			w.WriteHeader(http.StatusCreated)
		case "blocklist":
			commits.Add(1)
			if r.Header.Get("If-None-Match") != "*" || r.Header.Get("x-ms-blob-content-type") != "message/rfc822" {
				t.Error("missing overwrite protection or content type on commit")
			}
			w.Header().Set("x-ms-error-code", "ConditionNotMet")
			w.WriteHeader(http.StatusPreconditionFailed)
			io.WriteString(w, "<Error><Message>private detail</Message></Error>")
		default:
			t.Errorf("unexpected operation: %s", r.URL.Query().Get("comp"))
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(store.Close)
	t.Setenv("AZURE_STORAGE_CONNECTION_STRING", "BlobEndpoint="+store.URL+"/testaccount;SharedAccessSignature=sv=2024-01-01&sig=secret-token")
	var a AzureBlobProcessor
	if err := a.Initialize(BackendConfig{"azure_container": "mail-test"}); err != nil {
		t.Fatal(err)
	}
	e := testEnvelope()
	e.Data.WriteString(strings.Repeat("x", 1<<20))
	prev := e.QueuedId
	err := saveMailObject(&a, e)
	if err == nil || !strings.Contains(err.Error(), "412") || strings.Contains(err.Error(), "secret-token") || strings.Contains(err.Error(), "private detail") {
		t.Fatalf("expected a redacted commit error, got %v", err)
	}
	if staged.Load() < 2 || commits.Load() != 1 || e.QueuedId != prev {
		t.Fatalf("staged=%d commits=%d queue ID=%q", staged.Load(), commits.Load(), e.QueuedId)
	}
}

func TestAzureBlobInvalidConfig(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		value       any
		conn        string
	}{
		{"missing account", "azure_storage_account", "", ""},
		{"invalid account", "azure_storage_account", "https://test.com", ""},
		{"invalid container", "azure_container", "a--b", ""},
		{"invalid prefix", "azure_prefix", 42, ""},
		{"long prefix", "azure_prefix", strings.Repeat("x", 993), ""},
		{"invalid key", "azure_storage_account", "", "AccountName=testaccount;AccountKey=secret!"},
		{"empty key", "azure_storage_account", "", "AccountName=testaccount;AccountKey="},
		{"empty SAS", "azure_storage_account", "", "AccountName=testaccount;SharedAccessSignature="},
		{"remote HTTP", "azure_storage_account", "", "BlobEndpoint=http://example.org;SharedAccessSignature=sig=secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AZURE_STORAGE_CONNECTION_STRING", tc.conn)
			cfg := BackendConfig{"azure_container": "mail-test", "azure_storage_account": "testaccount"}
			cfg[tc.field] = tc.value
			var a AzureBlobProcessor
			if err := a.Initialize(cfg); err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatalf("expected a safe configuration error, got %v", err)
			}
		})
	}
}
