package guerrilla

import (
	"sync"
	"testing"

	"github.com/phires/go-guerrilla/backends"
	"github.com/phires/go-guerrilla/mail"
)

// A session must not wait for a backend that has timed out.
//
// When the save timeout expires the gateway answers with a timeout and locks the
// envelope until the worker is done with it. The server used to buffer that
// answer and then wait for the lock before it sent it: the client saw nothing,
// and the session, its goroutine and its slot in the pool were held for as long
// as the processor took - forever, if it never returned.
func TestSlowSaveDoesNotHoldTheSession(t *testing.T) {
	t.Run("DATA", func(t *testing.T) { testSlowSave(t, false) })
	t.Run("BDAT", func(t *testing.T) { testSlowSave(t, true) })
}

func testSlowSave(t *testing.T, bdat bool) {
	t.Helper()
	defer cleanTestArtifacts(t)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	// what the processor finds in the envelope once it is let go
	seen := make(chan capturedMail, 1)
	backends.Svc.AddProcessor("TestSlowSave", func() backends.Decorator {
		return func(p backends.Processor) backends.Processor {
			return backends.ProcessWith(func(e *mail.Envelope, task backends.SelectTask) (backends.Result, error) {
				if task == backends.TaskSaveMail {
					entered <- struct{}{}
					<-release
					m := capturedMail{from: e.MailFrom.String(), data: e.Data.String(), binaryMIME: e.BinaryMIME}
					for i := range e.RcptTo {
						m.rcpt = append(m.rcpt, e.RcptTo[i].String())
					}
					seen <- m
				}
				return p.Process(e, task)
			})
		}
	})
	sc := getMockServerConfig()
	sc.EnableBinaryMIME = bdat
	w, r, wg, _ := captureSessionWith(t, sc, backends.BackendConfig{
		"save_process":      "TestSlowSave",
		"save_workers_size": 1,
		"gw_save_timeout":   "300ms",
	})
	// registered last, so it runs first: the worker has to be free before the
	// backend is shut down
	t.Cleanup(letGo)

	if bdat {
		expectTransferExtensions(t, w, r, true)
		expectReply(t, w, r, "MAIL FROM:<first@example.net> BODY=BINARYMIME", "250")
	} else {
		expectReply(t, w, r, "HELO client.example.net", "250")
		expectReply(t, w, r, "MAIL FROM:<first@example.net>", "250")
	}
	expectReply(t, w, r, "RCPT TO:<a@test.com>", "250")
	// The processor never returns while the test holds it. The answer has to
	// arrive anyway, and it has to be a transient one: the sender is to try
	// again, the message may yet be saved.
	const payload = "Subject: slow\r\n\r\nbody\r\n"
	const timeout = "451 4.3.0 Error: transaction timeout"
	want := "Subject: slow\n\nbody\n"
	if bdat {
		want = binaryMessage()
		expectRawReplies(t, w, r, bdatFrame(want, false)+"BDAT 0 LAST\r\n", "250", timeout)
		expectReply(t, w, r, "MAIL FROM:<>", "503")
		expectReply(t, w, r, "RSET", "250")
	} else {
		expectReply(t, w, r, "DATA", "354")
		expectReply(t, w, r, payload+".", timeout)
	}
	waitFor(t, entered, "the worker to reach the processor")

	// the session goes on with an envelope of its own, the worker keeps the old one
	expectReply(t, w, r, "MAIL FROM:<second@example.net>", "250")
	expectReply(t, w, r, "RCPT TO:<b@test.com>", "250")
	expectReply(t, w, r, "RSET", "250")
	expectReply(t, w, r, "QUIT", "221")
	waitFor(t, sessionEnd(wg), "the session to end while the processor is still busy")

	// nothing of what the session did in the meantime reached the message that
	// the worker is saving
	letGo()
	m := waitFor(t, seen, "the processor to finish")
	if m.from != "first@example.net" || len(m.rcpt) != 1 || m.rcpt[0] != "a@test.com" {
		t.Errorf("the envelope was changed under the processor: from %q, to %v", m.from, m.rcpt)
	}
	if m.data != want || m.binaryMIME != bdat {
		t.Errorf("the message was changed under the processor: %q", m.data)
	}
}

// The same for the validation of a recipient: a validator that has timed out
// still reads the envelope. The session must neither wait for it nor take the
// recipient back out from under it - it goes on with a copy of the transaction,
// without the recipient that could not be validated.
func TestSlowRcptValidationDoesNotHoldTheSession(t *testing.T) {
	t.Run("DATA", func(t *testing.T) { testSlowRcpt(t, false) })
	t.Run("BINARYMIME", func(t *testing.T) { testSlowRcpt(t, true) })
}

func testSlowRcpt(t *testing.T, binary bool) {
	t.Helper()
	defer cleanTestArtifacts(t)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	// the recipients the validator finds in the envelope once it is let go
	seen := make(chan []string, 1)
	backends.Svc.AddProcessor("TestSlowValidate", func() backends.Decorator {
		return func(p backends.Processor) backends.Processor {
			return backends.ProcessWith(func(e *mail.Envelope, task backends.SelectTask) (backends.Result, error) {
				if task == backends.TaskValidateRcpt && e.RcptTo[len(e.RcptTo)-1].User == "slow" {
					entered <- struct{}{}
					<-release
					var rcpt []string
					for i := range e.RcptTo {
						rcpt = append(rcpt, e.RcptTo[i].String())
					}
					seen <- rcpt
				}
				return p.Process(e, task)
			})
		}
	})
	sc := getMockServerConfig()
	sc.EnableBinaryMIME = binary
	w, r, wg, mails := captureSessionWith(t, sc, backends.BackendConfig{
		"save_process":     "TestCapture",
		"validate_process": "TestSlowValidate",
		// one worker gets stuck on the slow recipient, the other saves the mail
		"save_workers_size":   2,
		"gw_val_rcpt_timeout": "300ms",
	})
	t.Cleanup(letGo)

	if binary {
		expectTransferExtensions(t, w, r, true)
		expectReply(t, w, r, "MAIL FROM:<sender@example.net> BODY=BINARYMIME", "250")
	} else {
		expectReply(t, w, r, "HELO client.example.net", "250")
		expectReply(t, w, r, "MAIL FROM:<sender@example.net>", "250")
	}
	expectReply(t, w, r, "RCPT TO:<ok@test.com>", "250")
	// the validator never returns while the test holds it
	expectReply(t, w, r, "RCPT TO:<slow@test.com>", "451 4.3.0 Error: could not validate the recipient: storage timeout")
	waitFor(t, entered, "the worker to reach the validator")

	// The transaction is still there, without the recipient that timed out. The
	// second MAIL would be a new transaction if the sender had been lost.
	expectReply(t, w, r, "MAIL FROM:<other@example.net>", "503 5.5.1 Error: nested MAIL command")
	if binary {
		expectRawReplies(t, w, r, bdatFrame(binaryMessage(), true), "250 2.0.0 OK: queued as")
	} else {
		expectReply(t, w, r, "DATA", "354")
		expectReply(t, w, r, "Subject: on time\r\n\r\nbody\r\n.", "250 2.0.0 OK: queued as")
	}
	expectReply(t, w, r, "QUIT", "221")
	waitFor(t, sessionEnd(wg), "the session to end while the validator is still busy")

	got := mails()
	if len(got) != 1 {
		t.Fatalf("expected 1 message, the backend got %+v", got)
	}
	if got[0].binaryMIME != binary || (binary && got[0].data != binaryMessage()) {
		t.Error("the replacement envelope lost the negotiated body mode or data")
	}
	if got[0].from != "sender@example.net" || len(got[0].rcpt) != 1 || got[0].rcpt[0] != "ok@test.com" {
		t.Errorf("expected the message from sender@example.net to ok@test.com only, got from %q to %v", got[0].from, got[0].rcpt)
	}

	// the validator still has the envelope as it was handed to it
	letGo()
	rcpt := waitFor(t, seen, "the validator to finish")
	if len(rcpt) != 2 || rcpt[0] != "ok@test.com" || rcpt[1] != "slow@test.com" {
		t.Errorf("the envelope was changed under the validator: %v", rcpt)
	}
}
