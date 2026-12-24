package guerrilla

import (
	"strconv"
	"strings"
	"testing"

	"github.com/phires/go-guerrilla/backends"
	"github.com/phires/go-guerrilla/mail/rfc5321"
)

// Include every octet, command-like lines and a final NUL without a newline.
func binaryMessage() string {
	var data strings.Builder
	data.WriteString("Subject: binary\r\nMIME-Version: 1.0\r\nContent-Type: application/octet-stream\r\n" +
		"Content-Transfer-Encoding: binary\r\n\r\n")
	for i := 0; i < 256; i++ {
		data.WriteByte(byte(i))
	}
	data.WriteString("\r\n.\r\nRSET\r\nBDAT 0 LAST\r\n\x00")
	return data.String()
}

func TestBinaryMIMETransfer(t *testing.T) {
	sc := getMockServerConfig()
	sc.EnableBinaryMIME = true
	sc.LogFile = "off"
	data := binaryMessage()
	sc.MaxSize = int64(len(data))
	w, r, wg, mails := captureSessionWith(t, sc, backends.BackendConfig{
		"save_process": "HeadersParser|TestCapture",
	})
	expectTransferExtensions(t, w, r, true)
	for _, from := range []string{"<sender@example.net>", "<>"} {
		expectReply(t, w, r, "MAIL FROM:"+from+" SIZE="+strconv.Itoa(len(data))+" bOdY=BinaryMime", "250")
		expectReply(t, w, r, "RCPT TO:<one@test.com>", "250")
		split := strings.IndexByte(data, '\x80')
		expectRawReplies(t, w, r, bdatFrame(data[:split], false)+bdatFrame(data[split:], false)+
			"BDAT 0 LAST\r\n", "250", "250", "250 2.0.0 OK: queued as")
	}
	// Each successful LAST ends the binary transaction. No RSET is needed.
	startMail(t, w, r)
	expectReply(t, w, r, "DATA", "354")
	expectReply(t, w, r, "Subject: text\r\n\r\n..text\r\n.", "250")
	// RFC 3030 section 3 also requires accepting a message with a binary
	// transfer encoding when the client omitted BODY=BINARYMIME.
	startMail(t, w, r)
	expectRawReplies(t, w, r, bdatFrame(data, true), "250")
	expectReply(t, w, r, "QUIT", "221")
	waitFor(t, sessionEnd(wg), "the session to end")
	got := mails()
	if len(got) != 4 {
		t.Fatalf("got %d messages, want 4", len(got))
	}
	for i, from := range []string{"sender@example.net", ""} {
		if got[i].from != from || !got[i].binaryMIME || got[i].subject != "binary" || got[i].data != data {
			t.Errorf("message %d lost its envelope, headers or binary bytes", i+1)
		}
	}
	if got[2].binaryMIME || got[2].data != "Subject: text\n\n.text\n" {
		t.Errorf("unexpected DATA message after BINARYMIME: %+v", got[2])
	}
	if got[3].binaryMIME || got[3].data != data {
		t.Error("binary MIME header changed the negotiated mode or message data")
	}
}

func TestBinaryMIMERequiresBDAT(t *testing.T) {
	sc := getMockServerConfig()
	sc.EnableBinaryMIME = true
	sc.LogFile = "off"
	w, r, wg, mails := captureSession(t, sc)
	expectTransferExtensions(t, w, r, true)
	for _, from := range []string{"<>", "<sender@example.net>"} {
		expectReply(t, w, r, "MAIL FROM:"+from+" BODY=BINARYMIME", "250")
		expectReply(t, w, r, "RCPT TO:<one@test.com>", "250")
		// Even a DATA before the first chunk fails the transaction. Discard
		// any pending BDAT payload before letting RSET start over.
		expectRawReplies(t, w, r, "DATA\r\n"+bdatFrame("RSET\r\n", true)+"MAIL FROM:<>\r\nRSET\r\n",
			"503", "503", "503", "250")
	}
	expectReply(t, w, r, "MAIL FROM:<> BODY=BINARYMIME", "250")
	expectReply(t, w, r, "RCPT TO:<one@test.com>", "250")
	expectRawReplies(t, w, r, bdatFrame("discard me", false)+"RSET\r\n", "250", "250")
	for _, body := range []string{"7BIT", "8BITMIME"} {
		expectReply(t, w, r, "MAIL FROM:<> BODY="+body, "250")
		expectReply(t, w, r, "RCPT TO:<one@test.com>", "250")
		expectReply(t, w, r, "DATA", "354")
		expectReply(t, w, r, "text\r\n.", "250")
	}
	expectReply(t, w, r, "QUIT", "221")
	waitFor(t, sessionEnd(wg), "the session to end")
	if got := mails(); len(got) != 2 || got[0].data != "text\n" || got[1].data != "text\n" {
		t.Fatalf("unexpected messages after RSET: %+v", got)
	}
}

func TestBinaryMIMEMailParameters(t *testing.T) {
	sc := getMockServerConfig()
	sc.EnableBinaryMIME = true
	sc.LogFile = "off"
	w, r, wg, mails := captureSession(t, sc)
	expectReply(t, w, r, "HELO client.example.net", "250")
	expectReply(t, w, r, "MAIL FROM:<> BODY=BINARYMIME", "555")
	expectTransferExtensions(t, w, r, true)
	for _, args := range []string{"BODY", "BODY=", "BODY=BINARYMIME=bad", "BODY=7BIT BODY=BINARYMIME", "BODY=BINARYMIME body=7bit"} {
		expectReply(t, w, r, "MAIL FROM:<> "+args, "501")
	}
	expectReply(t, w, r, "MAIL FROM:<> BODY=unknown", "555")
	expectReply(t, w, r, "MAIL FROM:<sender@example.net>r BODY=BINARYMIME", "501")
	expectReply(t, w, r, "RCPT TO:<one@test.com>", "503")

	// Parameters do not count towards the 256-octet reverse-path limit.
	prefix := "<" + strings.Repeat("a", 64) + "@" + strings.Repeat("b", 60) + "." + strings.Repeat("c", 60) + "."
	path := prefix + strings.Repeat("d", rfc5321.LimitPath-len(prefix)-len(".net>")) + ".net>"
	expectReply(t, w, r, "MAIL FROM:<x"+path[1:]+" BODY=BINARYMIME", "550 5.5.4 Path too long")
	expectReply(t, w, r, "MAIL FROM:"+path+" BODY=BINARYMIME SIZE=10", "250")
	expectReply(t, w, r, "RCPT TO:<one@test.com> body=7bit", "555")
	expectReply(t, w, r, "RCPT TO:<one@test.com>", "250")
	expectRawReplies(t, w, r, bdatFrame("\x00\xff", true)+"QUIT\r\n", "250", "221")
	waitFor(t, sessionEnd(wg), "the session to end")
	if got := mails(); len(got) != 1 || !got[0].binaryMIME || got[0].data != "\x00\xff" {
		t.Errorf("unexpected messages: %+v", got)
	}
}

func TestBinaryMIMEDisabledByDefault(t *testing.T) {
	sc := getMockServerConfig()
	sc.LogFile = "off"
	w, r, wg, mails := captureSession(t, sc)
	expectChunking(t, w, r)
	for _, from := range []string{"<sender@example.net>", "<>"} {
		expectReply(t, w, r, "MAIL FROM:"+from+" SIZE=5 body=BinaryMime", "555")
		expectReply(t, w, r, "RCPT TO:<one@test.com>", "503")
	}
	startMail(t, w, r)
	expectRawReplies(t, w, r, bdatFrame("text\r\n", true)+"QUIT\r\n", "250", "221")
	waitFor(t, sessionEnd(wg), "the session to end")
	if got := mails(); len(got) != 1 || got[0].binaryMIME || got[0].data != "text\r\n" {
		t.Errorf("CHUNKING without BINARYMIME: %+v", got)
	}
}
