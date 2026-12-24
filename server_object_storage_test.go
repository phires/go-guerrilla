package guerrilla

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"sync/atomic"
	"testing"

	"github.com/phires/go-guerrilla/backends"
)

func TestS3Delivery(t *testing.T) {
	testObjectDelivery(t, func(t *testing.T, store *httptest.Server) backends.BackendConfig {
		return backends.BackendConfig{
			"save_process":         "Hasher|S3|TestCapture",
			"s3_endpoint":          store.Listener.Addr().String(),
			"s3_bucket_name":       "incoming",
			"s3_region":            "eu-central-1",
			"s3_use_tls":           false,
			"s3_access_key_id":     "test-key",
			"s3_secret_access_key": "test-secret",
		}
	}, http.StatusOK)
}

func TestAzureBlobDelivery(t *testing.T) {
	testObjectDelivery(t, func(t *testing.T, store *httptest.Server) backends.BackendConfig {
		t.Setenv("AZURE_STORAGE_CONNECTION_STRING", "BlobEndpoint="+store.URL+"/testaccount;AccountName=testaccount;AccountKey=dGVzdA==")
		return backends.BackendConfig{
			"save_process":    "Hasher|AzureBlob|TestCapture",
			"azure_container": "incoming",
		}
	}, http.StatusCreated)
}

// A failed PUT must stop the processor chain and tell the SMTP sender to retry.
// On the same connection a subsequent message can still be delivered.
func testObjectDelivery(t *testing.T, config func(*testing.T, *httptest.Server) backends.BackendConfig, success int) {
	t.Helper()
	for _, mode := range []string{"DATA", "BDAT", "BINARYMIME"} {
		t.Run(mode, func(t *testing.T) { testObjectTransfer(t, config, success, mode) })
	}
}

func testObjectTransfer(t *testing.T, config func(*testing.T, *httptest.Server) backends.BackendConfig, success int, mode string) {
	t.Helper()
	var puts atomic.Int32
	data := "Subject: test\n\n.line\n"
	from := "MAIL FROM:<sender@example.net>"
	switch mode {
	case "BDAT":
		data = "Subject: test\r\n\r\n..line\r\n.\r\n"
	case "BINARYMIME":
		from += " BODY=BINARYMIME"
		data = binaryMessage()
	}
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("unexpected storage request: %s %s", r.Method, r.URL)
			http.Error(w, "unexpected request", http.StatusForbidden)
			return
		}
		// MinIO signs individual chunks when using HTTP without TLS.
		var reader io.Reader = r.Body
		if r.Header.Get("Content-Encoding") == "aws-chunked" {
			reader = httputil.NewChunkedReader(reader)
		}
		body, err := io.ReadAll(reader)
		if err != nil || string(body) != data {
			t.Errorf("store got %q, %v, want %q", body, err, data)
		}
		if puts.Add(1) == 1 {
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>private detail</Message></Error>")
			return
		}
		w.WriteHeader(success)
	}))
	t.Cleanup(store.Close)

	sc := getMockServerConfig()
	sc.LogFile = "off"
	sc.EnableBinaryMIME = mode == "BINARYMIME"
	w, r, wg, mails := captureSessionWith(t, sc, config(t, store))
	if mode != "DATA" {
		expectTransferExtensions(t, w, r, mode == "BINARYMIME")
	} else {
		expectReply(t, w, r, "HELO client.example.net", "250")
	}
	for i, reply := range []string{"451 4.3.0", "250 2.0.0 OK: queued as "} {
		expectReply(t, w, r, from, "250")
		expectReply(t, w, r, "RCPT TO:<one@test.com>", "250")
		expectReply(t, w, r, "RCPT TO:<two@test.com>", "250")
		if mode == "DATA" {
			expectReply(t, w, r, "DATA", "354")
			expectReply(t, w, r, "Subject: test\r\n\r\n..line\r\n.", reply)
			continue
		}
		split := len(data) / 2
		expectRawReplies(t, w, r, bdatFrame(data[:split], false), "250")
		if n := puts.Load(); n != int32(i) {
			t.Fatalf("unexpected PUT before LAST, got %d requests", n)
		}
		expectRawReplies(t, w, r, bdatFrame(data[split:], true), reply)
		if i == 0 {
			expectReply(t, w, r, "MAIL FROM:<>", "503")
			expectReply(t, w, r, "RSET", "250")
		}
	}
	expectReply(t, w, r, "QUIT", "221")
	waitFor(t, sessionEnd(wg), "the session to end")
	if n := puts.Load(); n != 2 {
		t.Errorf("got %d PUTs, want one per message", n)
	}
	if got := mails(); len(got) != 1 || got[0].data != data || got[0].binaryMIME != (mode == "BINARYMIME") {
		t.Errorf("expected only the successfully saved message downstream, got %+v", got)
	}
}
