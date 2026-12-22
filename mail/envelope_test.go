package mail

import (
	"fmt"
	"io"
	"net/textproto"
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
	header := ""
	for i := 0; i < 17; i++ {
		header += fmt.Sprintf("%sX-Dummy%d: %s\n", header, i, strings.Repeat("n", 68))
	}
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
	if next.Data.Len() != 0 || next.Subject != "" || next.Header != nil || len(next.Hashes) != 0 ||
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
