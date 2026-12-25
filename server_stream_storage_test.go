package guerrilla

import (
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/phires/go-guerrilla/backends"
)

func streamStoreConfig(t *testing.T, dest string, handler http.HandlerFunc) backends.BackendConfig {
	t.Helper()
	store := httptest.NewServer(handler)
	t.Cleanup(store.Close)
	config := backends.BackendConfig{
		"processing_mode": "stream",
		"stream_process":  dest,
	}
	if dest == "StreamS3" {
		config["s3_endpoint"] = store.Listener.Addr().String()
		config["s3_region"] = "eu-central-1"
		config["s3_use_tls"] = false
		config["s3_bucket_name"] = "incoming"
		config["s3_access_key_id"] = "test-key"
		config["s3_secret_access_key"] = "test-secret"
		config["s3_prefix"] = "inbox/"
	} else {
		t.Setenv("AZURE_STORAGE_CONNECTION_STRING", "BlobEndpoint="+store.URL+"/account;AccountName=account;AccountKey=dGVzdA==")
		config["azure_container"] = "incoming"
		config["azure_prefix"] = "inbox/"
	}
	return config
}

func readUpload(t *testing.T, r *http.Request) []byte {
	t.Helper()
	var body io.Reader = r.Body
	if r.Header.Get("Content-Encoding") == "aws-chunked" {
		body = httputil.NewChunkedReader(body)
	}
	data, err := io.ReadAll(body)
	if err != nil {
		t.Error(err)
	}
	return data
}

func TestStreamStorageSinglePut(t *testing.T) {
	for _, dest := range []string{"StreamS3", "StreamAzureBlob"} {
		t.Run(dest, func(t *testing.T) {
			type upload struct{ key, data string }
			saved := make(chan upload, 4)
			cfg := streamStoreConfig(t, dest, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "PUT" || r.URL.RawQuery != "" || r.Header.Get("If-None-Match") != "*" {
					t.Errorf("unexpected single PUT: %s %s", r.Method, r.URL)
				}
				data := readUpload(t, r)
				field := "Content-Type"
				if dest == "StreamAzureBlob" {
					field = "x-ms-blob-content-type"
				}
				if got := r.Header.Get(field); got != "application/zlib" {
					t.Errorf("unexpected type %q", got)
				}
				reader, err := zlib.NewReader(bytes.NewReader(data))
				if err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				raw, err := io.ReadAll(reader)
				reader.Close()
				if err != nil {
					t.Error(err)
				}
				saved <- upload{r.URL.Path, string(raw)}
				if dest == "StreamAzureBlob" {
					w.WriteHeader(201)
				}
			})
			cfg["stream_process"] = "StreamHeadersParser|StreamChecksum|StreamCompressor|" + dest
			sc := getMockServerConfig()
			sc.LogFile, sc.EnableBinaryMIME = "off", true
			w, r, wg, c := mailSessionWith(t, sc, cfg)
			expectTransferExtensions(t, w, r, true)
			seen := map[string]bool{}
			for i, want := range []string{"Subject: test\n\n.dot\n", binaryMessage(), ""} {
				if i == 1 {
					expectReply(t, w, r, "MAIL FROM:<> BODY=BINARYMIME", "250")
					expectReply(t, w, r, "RCPT TO:<a@test.com>", "250")
				} else {
					startMail(t, w, r)
				}
				expectReply(t, w, r, "RCPT TO:<b@test.com>", "250")
				wire := bdatFrame(want, true)
				if i == 0 {
					expectReply(t, w, r, "DATA", "354")
					wire = "Subject: test\r\n\r\n..dot\r\n.\r\n"
				}
				sent := sendRaw(w, wire)
				line := nextLine(t, r, "storage acknowledgement")
				if err := waitFor(t, sent, "SMTP input"); err != nil {
					t.Fatal(err)
				}
				id, ok := strings.CutPrefix(line, "250 2.0.0 OK: queued as ")
				if !ok || id == "" || seen[id] {
					t.Fatalf("expected a fresh queue ID, got %q", line)
				}
				seen[id] = true
				got := waitFor(t, saved, "object")
				if !strings.HasSuffix(got.key, "/incoming/inbox/"+id) || got.data != want {
					t.Errorf("wrong stored object %q (%d bytes)", got.key, len(got.data))
				}
			}
			expectReply(t, w, r, "QUIT", "221")
			waitFor(t, sessionEnd(wg), "end of session")
			if len(saved) != 0 || c.Data.Cap() != 0 {
				t.Fatalf("extra uploads %d, envelope buffer capacity %d", len(saved), c.Data.Cap())
			}
		})
	}
}

func TestStreamStorageStagesBeforeLast(t *testing.T) {
	for _, dest := range []string{"StreamS3", "StreamAzureBlob"} {
		for _, end := range []string{"success", "exact", "conflict", "reset", "oversize"} {
			t.Run(dest+"/"+end, func(t *testing.T) {
				testStagedStream(t, dest, end)
			})
		}
	}
}

func testStagedStream(t *testing.T, dest, end string) {
	s3 := dest == "StreamS3"
	size := 1 << 20
	if s3 {
		size = 5 << 20
	}
	head := strings.Repeat("\x00\xff.\r\n", size/5) + strings.Repeat("x", size%5)
	const tail = "\x00end"
	wantParts := 2
	if end == "exact" {
		wantParts = 1
	}
	staged := make(chan string, 3)
	aborted := make(chan struct{}, 1)
	var commits atomic.Int32
	cfg := streamStoreConfig(t, dest, func(w http.ResponseWriter, r *http.Request) {
		data := readUpload(t, r)
		q := r.URL.Query()
		switch {
		case s3 && q.Has("uploads"):
			if r.Header.Get("Content-Type") != "message/rfc822" {
				t.Error("missing S3 content type")
			}
			io.WriteString(w, "<InitiateMultipartUploadResult><UploadId>upload</UploadId></InitiateMultipartUploadResult>")
		case s3 && r.Method == "DELETE" && q.Get("uploadId") == "upload":
			aborted <- struct{}{}
			w.WriteHeader(204)
		case s3 && q.Has("partNumber"), !s3 && q.Get("comp") == "block":
			if s3 {
				if q.Get("uploadId") != "upload" {
					t.Error("wrong upload ID")
				}
				w.Header().Set("ETag", fmt.Sprintf("\"part%s\"", q.Get("partNumber")))
			} else {
				w.WriteHeader(201)
			}
			staged <- string(data)
		case s3 && q.Get("uploadId") == "upload", !s3 && q.Get("comp") == "blocklist":
			commits.Add(1)
			if r.Header.Get("If-None-Match") != "*" {
				t.Error("commit missing overwrite protection")
			}
			if s3 && (bytes.Count(data, []byte("<Part>")) != wantParts || !bytes.Contains(data, []byte("part1"))) {
				t.Errorf("unexpected part list: %s", data)
			}
			if !s3 && (bytes.Count(data, []byte("<Latest>")) != wantParts || r.Header.Get("x-ms-blob-content-type") != "message/rfc822") {
				t.Errorf("unexpected block list: %s", data)
			}
			if end == "conflict" {
				w.WriteHeader(412)
				io.WriteString(w, "<Error><Code>PreconditionFailed</Code><Message>private detail</Message></Error>")
			} else if s3 {
				io.WriteString(w, "<CompleteMultipartUploadResult><Bucket>incoming</Bucket><ETag>done</ETag></CompleteMultipartUploadResult>")
			} else {
				w.WriteHeader(201)
			}
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(400)
		}
	})
	sc := getMockServerConfig()
	sc.LogFile, sc.EnableBinaryMIME, sc.MaxSize = "off", true, int64(size+len(tail))
	w, r, wg, c := mailSessionWith(t, sc, cfg)
	expectTransferExtensions(t, w, r, true)
	expectReply(t, w, r, "MAIL FROM:<> BODY=BINARYMIME", "250")
	expectReply(t, w, r, "RCPT TO:<a@test.com>", "250")
	expectRawReplies(t, w, r, bdatFrame(head, false), "250")
	if got := waitFor(t, staged, "staging before LAST"); got != head || commits.Load() != 0 {
		t.Fatalf("first part changed or already committed: %d bytes", len(got))
	}
	var wantCommits int32
	switch end {
	case "reset":
		expectReply(t, w, r, "RSET", "250")
	case "oversize":
		expectRawReplies(t, w, r, bdatFrame("QUIT\r\n", true)+"MAIL FROM:<>\r\nRSET\r\n", "552", "503", "250")
	case "exact":
		wantCommits = 1
		expectRawReplies(t, w, r, "BDAT 0 LAST\r\n", "250 2.0.0 OK: queued as ")
	default:
		wantCommits = 1
		if end == "conflict" {
			expectRawReplies(t, w, r, bdatFrame(tail, true)+"MAIL FROM:<>\r\nRSET\r\n", "451 4.3.0", "503", "250")
		} else {
			expectRawReplies(t, w, r, bdatFrame(tail, false)+"BDAT 0 LAST\r\n", "250", "250 2.0.0 OK: queued as ")
		}
		if got := waitFor(t, staged, "final part"); got != tail {
			t.Errorf("unexpected final part: %d bytes", len(got))
		}
	}
	expectReply(t, w, r, "QUIT", "221")
	waitFor(t, sessionEnd(wg), "end of session")
	if s3 && end != "success" && end != "exact" {
		waitFor(t, aborted, "multipart cleanup")
	}
	if commits.Load() != wantCommits || c.Data.Cap() != 0 || len(staged) != 0 {
		t.Fatalf("committed %d times, buffer capacity %d", commits.Load(), c.Data.Cap())
	}
}

func TestStreamStorageTimeout(t *testing.T) {
	cancelled := make(chan struct{})
	cfg := streamStoreConfig(t, "StreamS3", func(w http.ResponseWriter, r *http.Request) {
		readUpload(t, r)
		select {
		case <-r.Context().Done():
			close(cancelled)
		case <-time.After(4 * time.Second):
			t.Error("storage was not cancelled")
		}
	})
	cfg["gw_save_timeout"] = "300ms"
	sc := getMockServerConfig()
	sc.LogFile = "off"
	w, r, wg, _ := mailSessionWith(t, sc, cfg)
	expectChunking(t, w, r)
	startMail(t, w, r)
	expectReply(t, w, r, "DATA", "354")
	expectReply(t, w, r, "body\r\n.", "451")
	waitFor(t, cancelled, "storage cancellation")
	expectReply(t, w, r, "QUIT", "221")
	waitFor(t, sessionEnd(wg), "end of session")
}

func TestStreamStorageErrorDrainsBDAT(t *testing.T) {
	backends.Svc.AddStreamProcessor("FailStream", func(context.Context, backends.MessageMetadata, io.Writer) (backends.StreamProcessor, error) {
		return nil, fmt.Errorf("private processor failure")
	})
	cfg := streamStoreConfig(t, "StreamAzureBlob", func(w http.ResponseWriter, _ *http.Request) {
		t.Error("uploaded despite a stream processor error")
		w.WriteHeader(400)
	})
	cfg["stream_process"] = "FailStream|StreamAzureBlob"
	sc := getMockServerConfig()
	sc.LogFile, sc.MaxSize = "off", 2<<20
	w, r, wg, c := mailSessionWith(t, sc, cfg)
	expectChunking(t, w, r)
	startMail(t, w, r)
	// The message is much larger than the queue. An early processor error
	// must wake the writer while the SMTP reader still consumes the payload.
	expectRawReplies(t, w, r, bdatFrame(strings.Repeat("QUIT\r\n", 200000), false)+"BDAT 6 LAST\r\nQUIT\r\nRSET\r\nQUIT\r\n",
		"451", "503", "250", "221")
	waitFor(t, sessionEnd(wg), "end of session")
	if c.Data.Cap() != 0 {
		t.Fatal("buffered after stream error")
	}
}
