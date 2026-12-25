package guerrilla

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/phires/go-guerrilla/backends"
	"github.com/phires/go-guerrilla/mail"
)

type testStream struct {
	io.Writer
	commit func() error
	abort  func()
}

func (s *testStream) Commit() error { return s.commit() }
func (s *testStream) Abort()        { s.abort() }

type streamCapture struct {
	meta backends.MessageMetadata
	body string
	done bool
}

func captureStreams() (backends.BackendConfig, <-chan string, <-chan streamCapture) {
	writes := make(chan string, 16)
	results := make(chan streamCapture, 16)
	d := Daemon{}
	d.AddStreamProcessor("TestStream", func(_ context.Context, meta backends.MessageMetadata, next io.Writer) (backends.StreamProcessor, error) {
		var buf bytes.Buffer
		return &testStream{
			Writer: streamWriteFunc(func(p []byte) (int, error) {
				buf.Write(p)
				writes <- string(p)
				return next.Write(p)
			}),
			commit: func() error {
				results <- streamCapture{meta, buf.String(), true}
				return nil
			},
			abort: func() { results <- streamCapture{meta, buf.String(), false} },
		}, nil
	})
	return backends.BackendConfig{
		"processing_mode": "hybrid", "stream_error_policy": "observe",
		"stream_process": "StreamChecksum | TestStream | StreamMetrics",
		"save_process":   "HeadersParser|TestCapture",
	}, writes, results
}

type streamWriteFunc func([]byte) (int, error)

func (f streamWriteFunc) Write(b []byte) (int, error) { return f(b) }

func TestHybridStreamHeadersAndCompression(t *testing.T) {
	type observed struct {
		headers    backends.StreamHeaders
		ready      bool
		compressed []byte
	}
	done := make(chan observed, 1)
	backends.Svc.AddStreamProcessor("CaptureZlib", func(ctx context.Context, _ backends.MessageMetadata, next io.Writer) (backends.StreamProcessor, error) {
		var buf bytes.Buffer
		return &testStream{
			Writer: io.MultiWriter(&buf, next),
			commit: func() error {
				h, ok := backends.StreamHeadersFromContext(ctx)
				done <- observed{h, ok, buf.Bytes()}
				return nil
			},
			abort: func() { done <- observed{} },
		}, nil
	})
	sc := getMockServerConfig()
	sc.LogFile, sc.EnableBinaryMIME = "off", true
	w, r, wg, mails := captureSessionWith(t, sc, backends.BackendConfig{
		"processing_mode": "hybrid",
		"stream_process":  "StreamHeadersParser|StreamChecksum|StreamCompressor|CaptureZlib|StreamMetrics",
		"save_process":    "HeadersParser|TestCapture",
	})
	expectTransferExtensions(t, w, r, true)
	check := func(want, subject string, validHeader bool) {
		t.Helper()
		got := waitFor(t, done, "compressed stream")
		if !got.ready || (got.headers.Err == nil) != validHeader || got.headers.Subject != subject {
			t.Fatalf("unexpected stream headers: %+v", got.headers)
		}
		reader, err := zlib.NewReader(bytes.NewReader(got.compressed))
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(reader)
		reader.Close()
		if err != nil || string(data) != want {
			t.Fatalf("zlib round trip failed for %d bytes: %v", len(want), err)
		}
	}
	startMail(t, w, r)
	expectReply(t, w, r, "DATA", "354")
	const header = "Subject: =?UTF-8?Q?Gr=C3=BC=C3=9Fe?="
	expectReply(t, w, r, header+"\r\n\r\n..test\r\n.", "250")
	text := header + "\n\n.test\n"
	check(text, "Grüße", true)

	expectReply(t, w, r, "MAIL FROM:<> BODY=BINARYMIME", "250")
	expectReply(t, w, r, "RCPT TO:<a@test.com>", "250")
	binary := binaryMessage()
	i := strings.Index(binary, "\r\n\r\n") + 3
	expectRawReplies(t, w, r, bdatFrame(binary[:i], false)+bdatFrame(binary[i:], false)+"BDAT 0 LAST\r\n", "250", "250", "250")
	check(binary, "binary", true)

	// Missing headers must not interrupt compression or delivery.
	startMail(t, w, r)
	expectRawReplies(t, w, r, "BDAT 0 LAST\r\nQUIT\r\n", "250", "221")
	check("", "", false)
	waitFor(t, sessionEnd(wg), "end of session")
	got := mails()
	if len(got) != 3 || got[0].data != text || got[0].subject != "Grüße" ||
		got[1].data != binary || got[1].subject != "binary" || got[2].data != "" || got[2].subject != "" {
		t.Fatal("stream processors affected the classic delivery")
	}
}

func TestHybridStreamMatchesClassicDataAndBDAT(t *testing.T) {
	cfg, writes, results := captureStreams()
	sc := getMockServerConfig()
	sc.LogFile, sc.EnableBinaryMIME, sc.MaxSize = "off", true, 1<<20
	w, r, wg, mails := captureSessionWith(t, sc, cfg)
	expectTransferExtensions(t, w, r, true)

	// The stream must see data before the terminator, while save_process
	// cannot see the message yet. Include a dot-stuffed line and bare LF.
	startMail(t, w, r)
	expectReply(t, w, r, "DATA", "354")
	prefix := "Subject: text\r\n\r\n..line\r\n" + strings.Repeat("x", 32<<10)
	sent := sendRaw(w, prefix)
	waitFor(t, writes, "stream output before the DATA terminator")
	if err := waitFor(t, sent, "the DATA prefix"); err != nil {
		t.Fatal(err)
	}
	if len(mails()) != 0 {
		t.Fatal("saved before the DATA terminator")
	}
	expectRawReplies(t, w, r, "\n.\nend\r\n.\r\n", "250 2.0.0 OK: queued as")
	text := waitFor(t, results, "completed DATA stream")
	want := "Subject: text\n\n.line\n" + strings.Repeat("x", 32<<10) + "\nend\n"
	if !text.done || text.body != want || text.meta.BinaryMIME || text.meta.MailFrom != "sender@example.net" {
		t.Fatalf("unexpected DATA capture: %d bytes, %+v", len(text.body), text.meta)
	}
	waitFor(t, writes, "last DATA block")

	expectReply(t, w, r, "MAIL FROM:<> BODY=BINARYMIME", "250")
	expectReply(t, w, r, "RCPT TO:<a@test.com>", "250")
	expectReply(t, w, r, "RCPT TO:<b@test.com>", "250")
	data := binaryMessage()
	split := strings.IndexByte(data, '\x80')
	expectRawReplies(t, w, r, "BDAT 0\r\n"+bdatFrame(data[:split], false), "250", "250")
	if got := waitFor(t, writes, "first binary block"); got != data[:split] || len(mails()) != 1 {
		t.Fatal("BDAT payload changed or saved before LAST")
	}
	expectRawReplies(t, w, r, bdatFrame(data[split:], false)+"BDAT 0 LAST\r\n", "250", "250 2.0.0 OK: queued as")
	binary := waitFor(t, results, "completed BINARYMIME stream")
	if !binary.done || binary.body != data || !binary.meta.BinaryMIME || binary.meta.MailFrom != "" ||
		strings.Join(binary.meta.RcptTo, ",") != "a@test.com,b@test.com" {
		t.Fatalf("unexpected binary capture: %d bytes, %+v", len(binary.body), binary.meta)
	}

	startMail(t, w, r)
	expectRawReplies(t, w, r, "BDAT 0 LAST\r\nQUIT\r\n", "250", "221")
	waitFor(t, sessionEnd(wg), "end of session")
	empty := waitFor(t, results, "empty BDAT stream")
	if !empty.done || empty.body != "" || empty.meta.BinaryMIME {
		t.Fatalf("unexpected empty message: %+v", empty)
	}
	got := mails()
	if len(got) != 3 || got[0].data != text.body || got[1].data != binary.body || got[2].data != empty.body ||
		got[0].subject != "text" || got[1].subject != "binary" {
		t.Fatal("expected exactly three matching classic saves with parsed subjects")
	}
}

func TestHybridStreamAbortsIncompleteBDAT(t *testing.T) {
	cfg, writes, results := captureStreams()
	sc := getMockServerConfig()
	sc.LogFile, sc.MaxSize = "off", 8
	w, r, wg, mails := captureSessionWith(t, sc, cfg)
	expectChunking(t, w, r)
	for _, tc := range []struct {
		wire  string
		reply string
	}{
		{"RSET\r\n", "250"},
		{bdatFrame("QUIT\r\n", true), "552"},
		{"DATA\r\n", "503"},
		{"QUIT\r\n", "221"},
	} {
		startMail(t, w, r)
		expectRawReplies(t, w, r, bdatFrame("first", false), "250")
		waitFor(t, writes, "stream to open")
		expectRawReplies(t, w, r, tc.wire, tc.reply)
		got := waitFor(t, results, "stream abort")
		if got.done || got.body != "first" {
			t.Fatalf("incomplete transaction: %+v", got)
		}
		if tc.reply == "552" || tc.reply == "503" {
			expectReply(t, w, r, "MAIL FROM:<>", "503")
			expectReply(t, w, r, "RSET", "250")
		}
	}
	waitFor(t, sessionEnd(wg), "end of session")
	if len(mails()) != 0 {
		t.Fatal("incomplete mail reached the save chain")
	}
}

func TestHybridBlockedObserverDoesNotHoldSMTP(t *testing.T) {
	entered, release, aborted := make(chan struct{}), make(chan struct{}), make(chan struct{})
	backends.Svc.AddStreamProcessor("SlowStream", func(_ context.Context, _ backends.MessageMetadata, _ io.Writer) (backends.StreamProcessor, error) {
		return &testStream{
			Writer: streamWriteFunc(func(b []byte) (int, error) {
				close(entered)
				<-release
				panic("observer failed")
			}),
			abort: func() { close(aborted) },
		}, nil
	})
	sc := getMockServerConfig()
	sc.LogFile = "off"
	w, r, wg, mails := captureSessionWith(t, sc, backends.BackendConfig{
		"processing_mode": "hybrid", "stream_process": "SlowStream", "save_process": "TestCapture",
	})
	defer close(release)
	expectChunking(t, w, r)
	startMail(t, w, r)
	expectRawReplies(t, w, r, bdatFrame("hello", false), "250")
	waitFor(t, entered, "observer to block")
	expectRawReplies(t, w, r, bdatFrame(" world", true)+"QUIT\r\n", "250 2.0.0 OK: queued as", "221")
	waitFor(t, sessionEnd(wg), "SMTP to finish with a blocked observer")
	if got := mails(); len(got) != 1 || got[0].data != "hello world" {
		t.Fatalf("unexpected saves: %+v", got)
	}
	t.Cleanup(func() { waitFor(t, aborted, "cleanup after observer panic") })
}

func TestHybridClassicFailureDecidesReply(t *testing.T) {
	cfg, _, results := captureStreams()
	backends.Svc.AddProcessor("RefuseSave", func() backends.Decorator {
		return func(backends.Processor) backends.Processor {
			return backends.ProcessWith(func(*mail.Envelope, backends.SelectTask) (backends.Result, error) {
				return backends.NewResult("451 failed to save"), errors.New("private detail")
			})
		}
	})
	cfg["save_process"] = "RefuseSave|TestCapture"
	sc := getMockServerConfig()
	sc.LogFile = "off"
	w, r, wg, mails := captureSessionWith(t, sc, cfg)
	expectChunking(t, w, r)
	startMail(t, w, r)
	expectRawReplies(t, w, r, bdatFrame("mail", true)+"MAIL FROM:<>\r\nRSET\r\nQUIT\r\n",
		"451 failed to save", "503", "250", "221")
	waitFor(t, sessionEnd(wg), "end of session")
	if got := waitFor(t, results, "complete input"); !got.done || got.body != "mail" || len(mails()) != 0 {
		t.Fatal("observation and delivery results were not independent")
	}
}

func TestHybridStreamRejectsOversizeDATA(t *testing.T) {
	cfg, writes, results := captureStreams()
	sc := getMockServerConfig()
	sc.LogFile, sc.MaxSize = "off", 32<<10
	w, r, wg, mails := captureSessionWith(t, sc, cfg)
	expectChunking(t, w, r)
	startMail(t, w, r)
	expectReply(t, w, r, "DATA", "354")
	sent := sendRaw(w, strings.Repeat("x", int(sc.MaxSize)))
	waitFor(t, writes, "observer to receive data before exceeding SIZE")
	if err := waitFor(t, sent, "payload at size limit"); err != nil {
		t.Fatal(err)
	}
	expectRawReplies(t, w, r, "\r\n.\r\n", "552 5.3.4")
	waitFor(t, sessionEnd(wg), "server to close after oversized DATA")
	if waitFor(t, results, "stream abort").done || len(mails()) != 0 {
		t.Fatal("oversized DATA committed or saved")
	}
}
