package mail

import (
	"errors"
	"fmt"
	"io"
	"net/textproto"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Test MimeHeader decoding, not using iconv
func TestMimeHeaderDecode(t *testing.T) {

	/*
		Normally this would fail if not using iconv
		str := MimeHeaderDecode("=?ISO-2022-JP?B?GyRCIVo9dztSOWJAOCVBJWMbKEI=?=")
		if i := strings.Index(str, "【女子高生チャ"); i != 0 {
			t.Error("expecting 【女子高生チャ, got:", str)
		}
	*/

	str := MimeHeaderDecode("=?utf-8?B?55So5oi34oCcRXBpZGVtaW9sb2d5IGluIG51cnNpbmcgYW5kIGg=?=  =?utf-8?B?ZWFsdGggY2FyZSBlQm9vayByZWFkL2F1ZGlvIGlkOm8=?=  =?utf-8?B?cTNqZWVr4oCd5Zyo572R56uZ4oCcU1BZ5Lit5paH5a6Y5pa5572R56uZ4oCd?=  =?utf-8?B?55qE5biQ5Y+36K+m5oOF?=")
	if i := strings.Index(str, "用户“Epidemiology in nursing and health care eBook read/audio id:oq3jeek”在网站“SPY中文官方网站”的帐号详情"); i != 0 {
		t.Error("\nexpecting \n用户“Epidemiology in nursing and h ealth care eBook read/audio id:oq3jeek”在网站“SPY中文官方网站”的帐号详情\n got:\n", str)
	}
	str = MimeHeaderDecode("=?ISO-8859-1?Q?Andr=E9?= Pirard <PIRARD@vm1.ulg.ac.be>")
	if strings.Index(str, "André Pirard") != 0 {
		t.Error("expecting André Pirard, got:", str)
	}
}

// TestMimeHeaderDecodeNone tests strings without any encoded words
func TestMimeHeaderDecodeNone(t *testing.T) {
	// in the best case, there will be nothing to decode
	str := MimeHeaderDecode("Andre Pirard <PIRARD@vm1.ulg.ac.be>")
	if strings.Index(str, "Andre Pirard") != 0 {
		t.Error("expecting Andre Pirard, got:", str)
	}

}

func TestAddressPostmaster(t *testing.T) {
	addr := &Address{User: "postmaster"}
	str := addr.String()
	if str != "postmaster" {
		t.Error("it was not postmaster,", str)
	}
}

func TestAddressNull(t *testing.T) {
	addr := &Address{NullPath: true}
	str := addr.String()
	if str != "" {
		t.Error("it was not empty", str)
	}
}

func TestNewAddress(t *testing.T) {

	addr, err := NewAddress("<hoop>")
	if err == nil {
		t.Error("there should be an error:", err)
	}

	addr, err = NewAddress(`Gogh Fir <tesst@test.com>`)
	if err != nil {
		t.Error("there should be no error:", addr.Host, err)
	}
}

// A header value that is not an address must be rejected instead of hanging the
// address parser. These values reach NewAddress through the sql processor, which
// parses the attacker controlled From/To/Cc/Sender headers.
func TestNewAddressTerminates(t *testing.T) {
	inputs := []string{
		"hello",
		"hello world",
		"a ",
		strings.Repeat("a", 1<<20),
	}
	for _, input := range inputs {
		done := make(chan error, 1)
		go func() {
			_, err := NewAddress(input)
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("NewAddress(%.20q): expecting an error, got none", input)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("NewAddress(%.20q) did not terminate within 2s", input)
		}
	}
}

func TestQuotedAddress(t *testing.T) {

	str := `<"  yo-- man wazz'''up? surprise \surprise, this is POSSIBLE@fake.com "@example.com>`
	//str = `<"post\master">`
	addr, err := NewAddress(str)
	if err != nil {
		t.Error("there should be no error:", err)
	}

	str = addr.String()
	// in this case, string should remove the unnecessary escape
	if strings.Contains(str, "\\surprise") {
		t.Error("there should be no \\surprise:", err)
	}

}

func TestAddressWithIP(t *testing.T) {
	str := `<"  yo-- man wazz'''up? surprise \surprise, this is POSSIBLE@fake.com "@[64.233.160.71]>`
	addr, err := NewAddress(str)
	if err != nil {
		t.Error("there should be no error:", err)
	} else if addr.IP == nil {
		t.Error("expecting the address host to be an IP")
	}
}

func TestEnvelope(t *testing.T) {
	e := NewEnvelope("127.0.0.1", 22)

	e.QueuedId = "abc123"
	e.Helo = "helo.example.com"
	e.MailFrom = Address{User: "test", Host: "example.com"}
	e.TLS = true
	e.RemoteIP = "222.111.233.121"
	to := Address{User: "test", Host: "example.com"}
	e.PushRcpt(to)
	if to.String() != "test@example.com" {
		t.Error("to does not equal test@example.com, it was:", to.String())
	}
	e.Data.WriteString("Subject: Test\n\nThis is a test nbnb nbnb hgghgh nnnbnb nbnbnb nbnbn.")

	addHead := "Delivered-To: " + to.String() + "\n"
	addHead += "Received: from " + e.Helo + " (" + e.Helo + "  [" + e.RemoteIP + "])\n"
	e.DeliveryHeader = addHead

	r := e.NewReader()

	data, _ := io.ReadAll(r)
	if len(data) != e.Len() {
		t.Error("e.Len() is incorrect, it shown ", e.Len(), " but we wanted ", len(data))
	}
	if err := e.ParseHeaders(); err != nil && err != io.EOF {
		t.Error("cannot parse headers:", err)
		return
	}
	if e.Subject != "Test" {
		t.Error("Subject expecting: Test, got:", e.Subject)
	}

}

// TestEnvelopeLargeHeader is a test function that tests the behavior of the Envelope struct when handling large headers.
//
// It creates a new Envelope instance with a remote address and client ID, sets various properties of the Envelope,
// adds a recipient email address, and writes a large header (about 11MiB) to the Data buffer. It then creates a delivery header
// and parses the headers of the Envelope. Finally, it checks if the Subject of the Envelope is correct.
//
// Parameters:
// - t: A testing.T object for running the test and reporting any failures.
//
// Returns: None.
func TestEnvelopeLargeHeader(t *testing.T) {
	e := NewEnvelope("127.0.0.1", 22)

	e.QueuedId = "abc123"
	e.Helo = "helo.example.com"
	e.MailFrom = Address{User: "test", Host: "example.com"}
	e.TLS = true
	e.RemoteIP = "222.111.233.121"
	to := Address{User: "test", Host: "example.com"}
	e.PushRcpt(to)
	if to.String() != "test@example.com" {
		t.Error("to does not equal test@example.com, it was:", to.String())
	}
	// Close to 10MiB of headers. They come in a hundred fields that are folded
	// over many lines each: it is the size of a header that has to be parsed up to
	// this limit, the number of its fields has a limit of its own, see
	// TestParseHeadersFieldLimit. (This used to be 131072 fields of a line each.)
	var hb strings.Builder
	line := strings.Repeat("n", 68)
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&hb, "X-Dummy%d: %s\n", i, line)
		for j := 0; j < 1470; j++ {
			hb.WriteString(" " + line + "\n")
		}
	}
	header := hb.String()
	header += "Subject: Large Header Test"
	fmt.Printf("Header length: %dKiB / %dMiB\n", len(header)/1024, len(header)/1024/1024)

	e.Data.WriteString(fmt.Sprintf("%s\n\nHello Test", header))

	addHead := "Delivered-To: " + to.String() + "\n"
	addHead += "Received: from " + e.Helo + " (" + e.Helo + "  [" + e.RemoteIP + "])\n"
	e.DeliveryHeader = addHead

	r := e.NewReader()

	data, _ := io.ReadAll(r)
	if len(data) != e.Len() {
		t.Error("e.Len() is incorrect, it shown ", e.Len(), " but we wanted ", len(data))
	}
	if err := e.ParseHeaders(); err != nil && err != io.EOF {
		t.Error("cannot parse headers:", err)
		return
	}
	if e.Subject != "Large Header Test" {
		t.Error("Subject expecting: Test, got:", e.Subject)
	}

}

func TestEncodedWordAhead(t *testing.T) {
	str := "=?ISO-8859-1?Q?Andr=E9?= Pirard <PIRARD@vm1.ulg.ac.be>"
	if hasEncodedWordAhead(str, 24) != -1 {
		t.Error("expecting no encoded word ahead")
	}

	str = "=?ISO-8859-1?Q?Andr=E9?= ="
	if hasEncodedWordAhead(str, 24) != -1 {
		t.Error("expecting no encoded word ahead")
	}

	str = "=?ISO-8859-1?Q?Andr=E9?= =?ISO-8859-1?Q?Andr=E9?="
	if hasEncodedWordAhead(str, 24) == -1 {
		t.Error("expecting an encoded word ahead")
	}

}

// An envelope that goes back to the pool must not carry anything of its last
// transaction to whoever borrows it next, and it must not go back while the
// backend still works on it.
func TestPoolReturnResetsEnvelope(t *testing.T) {
	pool := NewPool(1)
	e := pool.Borrow("192.0.2.1", 1)
	e.Helo = "a.example.net"
	e.MailFrom = Address{User: "alice", Host: "a.example.net"}
	e.BinaryMIME = true
	e.PushRcpt(Address{User: "bob", Host: "example.com"})
	e.Data.WriteString("Subject: hi\n\nbody\n")
	e.Subject = "hi"
	e.Header = textproto.MIMEHeader{"Subject": []string{"hi"}}
	e.Hashes = append(e.Hashes, "abc")
	e.DeliveryHeader = "Received: x\n"
	e.Values["k"] = "v"
	pool.Return(e)

	next := pool.Borrow("192.0.2.2", 2)
	if next != e {
		t.Fatal("expected the pool of one to hand the same envelope out again")
	}
	if !next.MailFrom.IsEmpty() || next.MailFrom.NullPath {
		t.Errorf("the sender survived the pool: %+v", next.MailFrom)
	}
	if len(next.RcptTo) != 0 {
		t.Errorf("the recipients survived the pool: %v", next.RcptTo)
	}
	if next.BinaryMIME || next.Data.Len() != 0 || next.Subject != "" || next.Header != nil || len(next.Hashes) != 0 ||
		next.DeliveryHeader != "" || len(next.Values) != 0 {
		t.Errorf("the message survived the pool: %+v", next)
	}
	if next.RemoteIP != "192.0.2.2" || next.Helo != "" {
		t.Errorf("the envelope was not reseeded for the new connection: %q, %q", next.RemoteIP, next.Helo)
	}

	// the backend holds the lock while it processes the envelope
	next.Lock()
	returned := make(chan struct{})
	go func() {
		pool.Return(next)
		close(returned)
	}()
	select {
	case <-returned:
		t.Fatal("the envelope went back to the pool while it was still locked")
	case <-time.After(100 * time.Millisecond):
	}
	next.Unlock()
	select {
	case <-returned:
	case <-time.After(3 * time.Second):
		t.Fatal("the envelope did not go back to the pool after it was unlocked")
	}
}

// envelopeWith returns an envelope whose data is header, an empty line and a body
func envelopeWith(header string) *Envelope {
	e := NewEnvelope("127.0.0.1", 1)
	e.Data.WriteString(header)
	e.Data.WriteString("\nthe body\n")
	return e
}

// The headers of an email are parsed if there are no more than maxHeaderFields
// of them. Every field becomes a map entry, which costs a multiple of what a
// short field takes up in the email, so it is their number that has to be
// limited: without a limit, ten megabytes of tiny fields were parsed into more
// than a million entries and over a hundred megabytes, on a worker, for every
// such email.
func TestParseHeadersFieldLimit(t *testing.T) {
	fields := func(n int) string {
		var sb strings.Builder
		sb.WriteString("Subject: the subject\n")
		for i := 1; i < n; i++ {
			fmt.Fprintf(&sb, "X-Field-%d: value\n", i)
		}
		return sb.String()
	}

	// as many as there may be
	e := envelopeWith(fields(maxHeaderFields))
	if err := e.ParseHeaders(); err != nil && err != io.EOF {
		t.Fatalf("%d fields: %v", maxHeaderFields, err)
	}
	if len(e.Header) != maxHeaderFields || e.Subject != "the subject" {
		t.Errorf("expected %d fields to be parsed, got %d, subject %q", maxHeaderFields, len(e.Header), e.Subject)
	}

	// one more
	e = envelopeWith(fields(maxHeaderFields + 1))
	err := e.ParseHeaders()
	if !errors.Is(err, ErrTooManyHeaderFields) {
		t.Errorf("%d fields: expected ErrTooManyHeaderFields, got %v", maxHeaderFields+1, err)
	}
	if e.Header != nil || e.Subject != "" {
		t.Errorf("expected the headers not to be parsed, got %d fields, subject %q", len(e.Header), e.Subject)
	}

	// it is the fields that count, not the lines: a field may be folded over
	// any number of them
	var folded strings.Builder
	folded.WriteString("Subject: the subject\n")
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&folded, "X-Folded-%d: start\n", i)
		for j := 0; j < 500; j++ {
			folded.WriteString("\tcontinued\n")
		}
	}
	e = envelopeWith(folded.String())
	if err := e.ParseHeaders(); err != nil && err != io.EOF {
		t.Fatalf("11 fields on 5011 lines: %v", err)
	}
	if len(e.Header) != 11 {
		t.Errorf("expected 11 fields, got %d", len(e.Header))
	}

	// and the same field repeated counts each time
	e = envelopeWith(strings.Repeat("Received: from somewhere\n", maxHeaderFields+1))
	if err := e.ParseHeaders(); !errors.Is(err, ErrTooManyHeaderFields) {
		t.Errorf("a field repeated %d times: expected ErrTooManyHeaderFields, got %v", maxHeaderFields+1, err)
	}
}

// Close to ten megabytes of nothing but tiny header fields: the email that used
// to cost a worker more than a hundred megabytes and over a second to parse must
// be turned down for next to nothing.
func TestParseHeadersManyTinyFields(t *testing.T) {
	var sb strings.Builder
	n := 0
	for ; sb.Len() < 9<<20; n++ {
		fmt.Fprintf(&sb, "h%x:\n", n)
	}
	e := envelopeWith(sb.String())

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err := e.ParseHeaders()
	runtime.ReadMemStats(&after)

	if !errors.Is(err, ErrTooManyHeaderFields) {
		t.Fatalf("%d fields: expected ErrTooManyHeaderFields, got %v", n, err)
	}
	if e.Header != nil {
		t.Errorf("expected the headers not to be parsed, got %d fields", len(e.Header))
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 1<<20 {
		t.Errorf("turning down %d MiB of headers allocated %d KiB", e.Data.Len()>>20, allocated>>10)
	}
}

func TestParseHeadersCRLF(t *testing.T) {
	const field = "Received: by mx.example.net\r\n\tfrom client.example.net\r\n"
	raw := "Subject: test\r\n" + strings.Repeat(field, maxHeaderFields-1) +
		"\r\nSubject: body\n\n.\r\n"
	e := NewEnvelope("127.0.0.1", 1)
	e.Data.WriteString(raw)
	if err := e.ParseHeaders(); err != nil {
		t.Fatal(err)
	}
	if e.Subject != "test" || len(e.Header["Received"]) != maxHeaderFields-1 ||
		len(e.Header["Subject"]) != 1 || e.Data.String() != raw {
		t.Error("expected intact CRLF headers and unchanged message data")
	}
	e.ResetTransaction()
	e.Data.WriteString(field + raw)
	if err := e.ParseHeaders(); !errors.Is(err, ErrTooManyHeaderFields) {
		t.Errorf("expected ErrTooManyHeaderFields, got %v", err)
	}
}
