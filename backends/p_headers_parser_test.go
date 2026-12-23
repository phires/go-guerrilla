package backends

import (
	"fmt"
	"strings"
	"testing"

	"github.com/phires/go-guerrilla/log"
	"github.com/phires/go-guerrilla/mail"
)

// An email with more header fields than ParseHeaders is willing to parse is
// still an email: it is saved, without its headers having been parsed.
func TestHeadersParserWithTooManyFields(t *testing.T) {
	logger, _ := log.GetLogger(log.OutputOff.String(), log.InfoLevel.String())
	g, err := New(BackendConfig{"save_process": "HeadersParser", "save_workers_size": 1}, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := g.Shutdown(); err != nil {
			t.Error(err)
		}
	}()

	newEnvelope := func(fields int) *mail.Envelope {
		e := mail.NewEnvelope("192.0.2.1", 1)
		e.MailFrom = mail.Address{User: "sender", Host: "example.org"}
		e.PushRcpt(mail.Address{User: "test", Host: "example.com"})
		var sb strings.Builder
		sb.WriteString("Subject: the subject\n")
		for i := 1; i < fields; i++ {
			fmt.Fprintf(&sb, "X-Field-%d: value\n", i)
		}
		e.Data.WriteString(sb.String() + "\nthe body\n")
		return e
	}

	e := newEnvelope(50)
	if res := g.Process(e, TaskSaveMail); res.Code() != 250 {
		t.Errorf("expected the email to be saved, got %q", res)
	}
	if len(e.Header) != 50 || e.Subject != "the subject" {
		t.Errorf("expected 50 parsed fields, got %d, subject %q", len(e.Header), e.Subject)
	}

	e = newEnvelope(5000)
	if res := g.Process(e, TaskSaveMail); res.Code() != 250 {
		t.Errorf("expected the email with 5000 header fields to be saved all the same, got %q", res)
	}
	if e.Header != nil || e.Subject != "" {
		t.Errorf("expected its headers not to be parsed, got %d fields, subject %q", len(e.Header), e.Subject)
	}
}
