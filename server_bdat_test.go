package guerrilla

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"math"
	"net"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

func TestParseBDAT(t *testing.T) {
	for _, tc := range []struct {
		args  string
		size  int64
		last  bool
		valid bool
	}{
		{" 0", 0, false, true},
		{" 0 LAST", 0, true, true},
		{" 0042 lAsT", 42, true, true},
		{" 9223372036854775807", math.MaxInt64, false, true},
		{" 9223372036854775808", -1, false, false},
		{" " + strings.Repeat("9", 200), -1, false, false},
		{"", -1, false, false},
		{" ", -1, false, false},
		{"  1", -1, false, false},
		{"\t1", -1, false, false},
		{" +1", -1, false, false},
		{" -1", -1, false, false},
		{" 1.0", -1, false, false},
		{" 0x10", -1, false, false},
		{" 1x", -1, false, false},
		{" 1 ", 1, false, false},
		{" 1 LIST", 1, false, false},
		{" 1 LAST LAST", 1, false, false},
	} {
		size, last, valid := parseBDAT([]byte(tc.args))
		if size != tc.size || last != tc.last || valid != tc.valid {
			t.Errorf("BDAT%s: got (%d, %t, %t), want (%d, %t, %t)", tc.args, size, last, valid, tc.size, tc.last, tc.valid)
		}
	}
}

func expectChunking(t *testing.T, w *textproto.Writer, r *textproto.Reader) {
	t.Helper()
	expectTransferExtensions(t, w, r, false)
}

func expectTransferExtensions(t *testing.T, w *textproto.Writer, r *textproto.Reader, binary bool) {
	t.Helper()
	if err := w.PrintfLine("EHLO client.example.net"); err != nil {
		t.Fatal(err)
	}
	_, reply, err := r.ReadResponse(250)
	if err != nil || !strings.Contains(reply, "\nCHUNKING\n") || strings.Contains(reply, "\nBINARYMIME\n") != binary {
		t.Fatalf("unexpected EHLO reply %q, %v", reply, err)
	}
}

func startMail(t *testing.T, w *textproto.Writer, r *textproto.Reader) {
	t.Helper()
	expectReply(t, w, r, "MAIL FROM:<sender@example.net>", "250")
	expectReply(t, w, r, "RCPT TO:<one@test.com>", "250")
}

// Unlike expectReply, this sends exactly the bytes supplied. A chunk can end
// at any byte and the next command can start immediately after it.
func expectRawReplies(t *testing.T, w *textproto.Writer, r *textproto.Reader, wire string, replies ...string) {
	t.Helper()
	written := sendRaw(w, wire)
	for i, prefix := range replies {
		if got := nextLine(t, r, "the SMTP reply"); !strings.HasPrefix(got, prefix) {
			t.Fatalf("reply %d: got %q, want prefix %q", i+1, got, prefix)
		}
	}
	if err := waitFor(t, written, "the server to read the chunks"); err != nil {
		t.Fatal(err)
	}
}

func bdatFrame(data string, last bool) string {
	marker := ""
	if last {
		marker = " LAST"
	}
	return fmt.Sprintf("BDAT %d%s\r\n%s", len(data), marker, data)
}

func TestBDATPreservesBytesAndFinishesOnce(t *testing.T) {
	sc := getMockServerConfig()
	sc.LogFile = "off"
	const head = "Subject: test\r\n\r"
	// Includes a DATA terminator, dot-stuffing and what looks like a command.
	body := "\n.\r\n..literal\r\nQUIT\r\n" + strings.Repeat("ü", 4096) + "\r\n"
	sc.MaxSize = int64(len(head) + len(body))
	w, r, wg, mails := captureSession(t, sc)
	expectChunking(t, w, r)
	startMail(t, w, r)
	expectRawReplies(t, w, r, bdatFrame(head, false), "250 2.0.0 OK: chunk")
	if got := mails(); len(got) != 0 {
		t.Fatalf("message submitted before LAST: %+v", got)
	}
	// Split a UTF-8 character, then exceed both the command and reader
	// buffer sizes. Only the sum of the payload sizes counts against SIZE.
	split := strings.Index(body, "ü") + 1
	expectRawReplies(t, w, r, bdatFrame(body[:split], false)+bdatFrame(body[split:], false)+
		"bDaT 0 lAsT\r\nMAIL FROM:<sender@example.net>\r\n", "250", "250", "250 2.0.0 OK: queued as", "250")

	// DATA works on the same connection, with its usual dot and CRLF rules.
	expectReply(t, w, r, "RCPT TO:<one@test.com>", "250")
	expectReply(t, w, r, "DATA", "354")
	expectReply(t, w, r, "Subject: test\r\n\r\n..literal\r\n.", "250")
	expectReply(t, w, r, "MAIL FROM:<> BODY=8BITMIME", "250")
	expectReply(t, w, r, "RCPT TO:<two@test.com>", "250")
	expectRawReplies(t, w, r, bdatFrame("end", true)+"QUIT\r\n", "250 2.0.0 OK: queued as", "221")
	waitFor(t, sessionEnd(wg), "the session to end")
	got := mails()
	if len(got) != 3 || got[0].data != head+body || got[1].data != "Subject: test\n\n.literal\n" ||
		got[2].data != "end" || got[2].from != "" || len(got[2].rcpt) != 1 || got[2].rcpt[0] != "two@test.com" {
		t.Errorf("expected three separate messages with their original payloads, received %d", len(got))
	}
}

func TestBDATRequiresEHLOAndEnvelope(t *testing.T) {
	sc := getMockServerConfig()
	sc.LogFile = "off"
	w, r, wg, mails := captureSession(t, sc)
	expectChunking(t, w, r)
	expectReply(t, w, r, "HELO client.example.net", "250")
	startMail(t, w, r)
	expectRawReplies(t, w, r, bdatFrame("QUIT\r\n", true)+"RSET\r\n", "503", "250")
	expectChunking(t, w, r)
	expectReply(t, w, r, "BDAT 0 LAST", "503")
	expectReply(t, w, r, "RSET", "250")
	expectReply(t, w, r, "MAIL FROM:<sender@example.net>", "250")
	expectRawReplies(t, w, r, bdatFrame("RSET\r\n", false)+"RSET\r\n", "503", "250")
	expectReply(t, w, r, "QUIT", "221")
	waitFor(t, sessionEnd(wg), "the session to end")
	if got := mails(); len(got) != 0 {
		t.Errorf("unexpected messages: %+v", got)
	}
}

func TestBDATResetAndSequence(t *testing.T) {
	sc := getMockServerConfig()
	sc.LogFile = "off"
	w, r, wg, mails := captureSession(t, sc)
	expectChunking(t, w, r)
	startMail(t, w, r)
	expectRawReplies(t, w, r, bdatFrame("partial", false)+"RSET\r\n", "250", "250")
	for _, cmd := range []string{"DATA", "RCPT TO:<late@test.com>", "MAIL FROM:<>", "STARTTLS"} {
		startMail(t, w, r)
		expectReply(t, w, r, "BDAT 0", "250")
		expectReply(t, w, r, cmd, "503")
		expectReply(t, w, r, "BDAT 0 LAST", "503")
		expectReply(t, w, r, "RSET", "250")
	}
	startMail(t, w, r)
	expectRawReplies(t, w, r, bdatFrame("complete", true)+bdatFrame("extra", true), "250", "503")
	expectReply(t, w, r, "MAIL FROM:<>", "503")
	expectReply(t, w, r, "RSET", "250")
	startMail(t, w, r)
	expectReply(t, w, r, "BDAT 0 LAST", "250 2.0.0 OK: queued as")
	expectReply(t, w, r, "QUIT", "221")
	waitFor(t, sessionEnd(wg), "the session to end")
	if got := mails(); len(got) != 2 || got[0].data != "complete" || got[1].data != "" {
		t.Errorf("unexpected messages: %+v", got)
	}
}

func TestBDATDrainsRejectedChunks(t *testing.T) {
	sc := getMockServerConfig()
	sc.LogFile = "off"
	sc.MaxSize = 10
	w, r, wg, mails := captureSession(t, sc)
	expectChunking(t, w, r)
	startMail(t, w, r)
	// Both chunks fit separately. The rejected chunk and the one already
	// in flight must be consumed without interpreting their contents.
	expectRawReplies(t, w, r, bdatFrame("first", false)+bdatFrame("RSET\r\n", false)+
		bdatFrame(strings.Repeat("QUIT\r\n", 2000), true)+"MAIL FROM:<>\r\nRSET\r\n",
		"250", "552 5.3.4", "503", "503", "250")
	startMail(t, w, r)
	expectRawReplies(t, w, r, "BDAT 6 NOTLAST\r\nQUIT\r\nBDAT 0 LAST\r\nRSET\r\n", "501", "503", "250")
	startMail(t, w, r)
	expectRawReplies(t, w, r, bdatFrame("0123456789", true)+"QUIT\r\n", "250", "221")
	waitFor(t, sessionEnd(wg), "the session to end")
	if got := mails(); len(got) != 1 || got[0].data != "0123456789" {
		t.Errorf("unexpected messages: %+v", got)
	}
}

func TestBDATUnframedInputClosesSession(t *testing.T) {
	for _, wire := range []string{"BDAT -1\r\n", "BDAT 9223372036854775808 LAST\r\n", "BDAT 0 LAST\n"} {
		sc := getMockServerConfig()
		sc.LogFile = "off"
		w, r, wg, mails := captureSession(t, sc)
		expectChunking(t, w, r)
		startMail(t, w, r)
		expectRawReplies(t, w, r, wire+"BDAT 0 LAST\r\n", "501")
		waitFor(t, sessionEnd(wg), "the session to end after invalid framing")
		if len(mails()) != 0 {
			t.Fatalf("accepted a message after %q", wire)
		}
	}
}

func TestBDATCommandLimitWithReadAhead(t *testing.T) {
	sc := getMockServerConfig()
	sc.LogFile = "off"
	w, r, wg, mails := captureSession(t, sc)
	expectChunking(t, w, r)
	startMail(t, w, r)
	// Most of the second command is already in the buffer when we start
	// reading it. Its length limit still applies to the whole command.
	wire := "BDAT 0\r\nBDAT " + strings.Repeat("0", CommandLineMaxLength) + " LAST\r\n"
	expectRawReplies(t, w, r, wire, "250", "554 5.5.1 Line too long")
	waitFor(t, sessionEnd(wg), "the session to end after an oversized command")
	if len(mails()) != 0 {
		t.Fatal("submitted a message on an oversized BDAT command")
	}
}

func TestBDATIncompleteChunk(t *testing.T) {
	s, backend := newTestServer(t, "127.0.0.1:0", 1, 1)
	if err := backend.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Shutdown() })
	addr := runServer(t, s)
	for _, closeWrite := range []bool{true, false} {
		conn, reader, _, err := greeting(t, addr)
		if err != nil {
			t.Fatal(err)
		}
		w, r := textproto.NewWriter(bufio.NewWriter(conn)), textproto.NewReader(reader)
		expectChunking(t, w, r)
		startMail(t, w, r)
		if _, err := io.WriteString(conn, "BDAT 10 LAST\r\nshort"); err != nil {
			t.Fatal(err)
		}
		if closeWrite {
			if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
				t.Fatal(err)
			}
		}
		if line, err := r.ReadLine(); err != io.EOF {
			t.Fatalf("expected hangup on incomplete chunk (closeWrite=%t), got %q, %v", closeWrite, line, err)
		}
		if n := waitForActiveClients(s, 0, time.Second); n != 0 {
			t.Fatalf("%d clients still active after incomplete BDAT", n)
		}
	}
}

func TestBDATNeedsFreshEHLOAfterSTARTTLS(t *testing.T) {
	p := newTestPKI(t)
	sc := p.serverConfig(t)
	sc.EnableBinaryMIME = true
	s, _, err := testServer(t, sc)
	if err != nil {
		t.Fatal(err)
	}
	s.setAllowedHosts([]string{"test.com"})
	if err := s.backend().Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.backend().Shutdown() })
	conn, reader, _, err := greeting(t, runServer(t, s))
	if err != nil {
		t.Fatal(err)
	}
	w, r := textproto.NewWriter(bufio.NewWriter(conn)), textproto.NewReader(reader)
	expectTransferExtensions(t, w, r, true)
	expectReply(t, w, r, "STARTTLS", "220")
	secure := tls.Client(conn, &tls.Config{RootCAs: p.caPool, ServerName: "mx.example.com"})
	if err := secure.Handshake(); err != nil {
		t.Fatal(err)
	}
	w = textproto.NewWriter(bufio.NewWriter(secure))
	r = textproto.NewReader(bufio.NewReader(secure))
	expectReply(t, w, r, "MAIL FROM:<> BODY=BINARYMIME", "555")
	startMail(t, w, r)
	expectRawReplies(t, w, r, bdatFrame("before EHLO", true)+"RSET\r\n", "503", "250")
	expectTransferExtensions(t, w, r, true)
	expectReply(t, w, r, "MAIL FROM:<> BODY=BINARYMIME", "250")
	expectReply(t, w, r, "RCPT TO:<one@test.com>", "250")
	expectRawReplies(t, w, r, bdatFrame(binaryMessage(), true)+"QUIT\r\n", "250", "221")
}
