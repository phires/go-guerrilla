package guerrilla

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/phires/go-guerrilla/backends"
	"github.com/phires/go-guerrilla/mail"
)

// The reply to a recipient that the backend did not accept has to say what is
// known. "550 User unknown" is for a recipient that the backend refused. When
// the backend could not look the recipient up - not available, busy, timed out,
// failed - nothing is known, and the server used to answer "550 User unknown"
// all the same: the sender bounced the mail, and maybe struck a perfectly good
// address off its list.
func TestRcptValidationErrorReplies(t *testing.T) {
	defer cleanTestArtifacts(t)
	// what the validator says about a recipient, by its local part
	verdicts := map[string]error{
		"nosuchuser":   backends.NoSuchUser,
		"suspended":    backends.UserSuspended,
		"policy":       errors.New("blocked by policy"),
		"notavailable": backends.StorageNotAvailable,
		"toobusy":      backends.StorageTooBusy,
		"timeout":      backends.StorageTimeout,
		"failed":       backends.StorageError,
		"wrapped":      fmt.Errorf("lookup failed: %w", backends.StorageError),
		"quota":        backends.QuotaExceeded,
	}
	backends.Svc.AddProcessor("TestRcptVerdicts", func() backends.Decorator {
		return func(p backends.Processor) backends.Processor {
			return backends.ProcessWith(func(e *mail.Envelope, task backends.SelectTask) (backends.Result, error) {
				if task == backends.TaskValidateRcpt {
					if err, ok := verdicts[e.RcptTo[len(e.RcptTo)-1].User]; ok {
						return nil, err
					}
				}
				return p.Process(e, task)
			})
		}
	})
	sc := getMockServerConfig()
	w, r, wg, mails := captureSessionWith(t, sc, backends.BackendConfig{
		"save_process":      "TestCapture",
		"validate_process":  "TestRcptVerdicts",
		"save_workers_size": 1,
	})

	const (
		unknown   = "550 5.1.1 User unknown in local recipient table "
		tryAgain  = "451 4.3.0 Error: could not validate the recipient: "
		fullAgain = "452 4.2.2 Error: mailbox full: "
	)
	expectReply(t, w, r, "HELO client.example.net", "250")
	expectReply(t, w, r, "MAIL FROM:<sender@example.net>", "250")
	// the backend refused the recipient: for good
	expectReply(t, w, r, "RCPT TO:<nosuchuser@test.com>", unknown+"no such user")
	expectReply(t, w, r, "RCPT TO:<suspended@test.com>", unknown+"user suspended")
	expectReply(t, w, r, "RCPT TO:<policy@test.com>", unknown+"blocked by policy")
	// the backend could not tell: try again
	expectReply(t, w, r, "RCPT TO:<notavailable@test.com>", tryAgain+"storage not available")
	expectReply(t, w, r, "RCPT TO:<toobusy@test.com>", tryAgain+"storage too busy")
	expectReply(t, w, r, "RCPT TO:<timeout@test.com>", tryAgain+"storage timeout")
	expectReply(t, w, r, "RCPT TO:<failed@test.com>", tryAgain+"storage error")
	expectReply(t, w, r, "RCPT TO:<wrapped@test.com>", tryAgain+"lookup failed: storage error")
	// a full mailbox may have room again later
	expectReply(t, w, r, "RCPT TO:<quota@test.com>", fullAgain+"quota exceeded")

	// none of them became a recipient
	expectReply(t, w, r, "DATA", "503 5.5.1 Error: No recipients")
	expectReply(t, w, r, "RCPT TO:<fine@test.com>", "250")
	expectReply(t, w, r, "DATA", "354")
	expectReply(t, w, r, "Subject: ok\r\n\r\nbody\r\n.", "250 2.0.0 OK: queued as")
	expectReply(t, w, r, "QUIT", "221")
	waitFor(t, sessionEnd(wg), "the session to end")
	if got := mails(); len(got) != 1 || len(got[0].rcpt) != 1 || got[0].rcpt[0] != "fine@test.com" {
		t.Errorf("expected one message to fine@test.com only, the backend got %+v", got)
	}
}

// A message that is too big will be just as big on the next attempt: a permanent
// failure, 552. The server used to answer 451, and the sender uploaded the whole
// message again on every retry.
func TestMessageTooBigIsPermanent(t *testing.T) {
	defer cleanTestArtifacts(t)
	sc := getMockServerConfig()
	sc.MaxSize = 100
	w, r, wg, mails := captureSession(t, sc)

	expectReply(t, w, r, "HELO client.example.net", "250")
	expectReply(t, w, r, "MAIL FROM:<sender@example.net>", "250")
	expectReply(t, w, r, "RCPT TO:<victim@test.com>", "250")
	expectReply(t, w, r, "DATA", "354")
	expectReply(t, w, r, "Subject: big\r\n\r\n"+strings.Repeat("x", 300)+"\r\n.",
		"552 5.3.4 Error: maximum message size exceeded (100)")
	waitFor(t, sessionEnd(wg), "the session to end")
	if got := mails(); len(got) != 0 {
		t.Errorf("expected no message, the backend got %d", len(got))
	}

	// a message within the limit is not affected
	w, r, wg, mails = captureSession(t, sc)
	expectReply(t, w, r, "HELO client.example.net", "250")
	expectReply(t, w, r, "MAIL FROM:<sender@example.net>", "250")
	expectReply(t, w, r, "RCPT TO:<victim@test.com>", "250")
	expectReply(t, w, r, "DATA", "354")
	expectReply(t, w, r, "Subject: small\r\n\r\nbody\r\n.", "250 2.0.0 OK: queued as")
	expectReply(t, w, r, "QUIT", "221")
	waitFor(t, sessionEnd(wg), "the session to end")
	if got := mails(); len(got) != 1 {
		t.Errorf("expected 1 message, the backend got %d", len(got))
	}
}
