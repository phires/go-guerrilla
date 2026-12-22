package guerrilla

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/phires/go-guerrilla/backends"
	"github.com/phires/go-guerrilla/log"
	"github.com/phires/go-guerrilla/mail"
)

// panickingBackend is a backend with a bug: saving an email panics
type panickingBackend struct{}

func (panickingBackend) Process(*mail.Envelope, backends.SelectTask) backends.Result {
	panic("a bug in the backend")
}
func (panickingBackend) ValidateRcpt(*mail.Envelope) backends.RcptError { return nil }
func (panickingBackend) Initialize(backends.BackendConfig) error        { return nil }
func (panickingBackend) Reinitialize() error                            { return nil }
func (panickingBackend) Shutdown() error                                { return nil }
func (panickingBackend) Start() error                                   { return nil }

// smtpTransaction sends a message over conn. It returns the reply to the
// message, or the first reply on the way there that refused a command, or the
// error that ended the session before there was either.
func smtpTransaction(conn net.Conn, r *bufio.Reader) (string, error) {
	for _, cmd := range []string{
		"HELO client.example.net", "MAIL FROM:<sender@example.net>", "RCPT TO:<victim@test.com>", "DATA",
		"Subject: test\r\n\r\nbody\r\n.",
	} {
		if _, err := fmt.Fprint(conn, cmd+"\r\n"); err != nil {
			return "", err
		}
		line, err := r.ReadString('\n')
		if err != nil {
			return "", err
		}
		if strings.HasPrefix(cmd, "Subject") || !strings.HasPrefix(line, "2") && !strings.HasPrefix(line, "3") {
			return strings.TrimRight(line, "\r\n"), nil
		}
	}
	return "", errors.New("no reply to the message")
}

// A panic in a session ends that session. Nothing used to recover on the
// goroutine of a connection, so a bug anywhere in it - in the server, or in the
// backend that an application plugged in - ended the process, and with it every
// other session.
func TestPanicInASessionDoesNotEndTheProcess(t *testing.T) {
	defer cleanTestArtifacts(t)
	logFile := filepath.Join(t.TempDir(), "server.log")
	mainlog, err := log.GetLogger(logFile, "info")
	if err != nil {
		t.Fatal(err)
	}
	sc := &ServerConfig{
		IsEnabled:       true,
		Hostname:        "mail.test.com",
		ListenInterface: "127.0.0.1:0",
		LogFile:         logFile,
		// a single slot: the next client only gets in if the slot came back
		MaxClients: 1,
		MaxSize:    1024,
		Timeout:    5,
	}
	s, err := newServer(sc, panickingBackend{}, mainlog)
	if err != nil {
		t.Fatal(err)
	}
	s.setAllowedHosts([]string{"test.com"})
	addr := runServer(t, s)

	for i := 1; i <= 3; i++ {
		conn, r, line, err := greeting(t, addr)
		if err != nil || !strings.HasPrefix(line, "220 ") {
			t.Fatalf("session %d: expected a greeting, got %q, %v", i, line, err)
		}
		// the backend panics on the message: the session is over, nothing else is
		if reply, err := smtpTransaction(conn, r); err == nil {
			t.Fatalf("session %d: expected the connection to be closed, got the reply %q", i, reply)
		}
		if got := waitForActiveClients(s, 0, 3*time.Second); got != 0 {
			t.Fatalf("session %d: the client's slot was not given back, %d still active", i, got)
		}
	}

	logged, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(logged), "recovered from a panic in the session"); n != 3 {
		t.Errorf("expected the 3 panics to be logged, found %d", n)
	}
	// with what it takes to find the bug
	for _, want := range []string{"a bug in the backend", "panickingBackend"} {
		if !strings.Contains(string(logged), want) {
			t.Errorf("expected the log to contain %q", want)
		}
	}
}

// A config reload that fails must leave the daemon running. If the new backend
// config could not be loaded and the old one could not be brought back either,
// the daemon used to exit. It keeps running without a backend now: mail is turned
// away with a 4xx, the senders keep it, until a config that works is loaded.
func TestFailedBackendReloadDoesNotEndTheProcess(t *testing.T) {
	defer cleanTestArtifacts(t)
	// a processor whose backend - a database, say - can be away
	var away atomic.Bool
	backends.Svc.AddProcessor("TestFlakyInit", func() backends.Decorator {
		backends.Svc.AddInitializer(backends.InitializeWith(func(backends.BackendConfig) error {
			if away.Load() {
				return errors.New("the database is away")
			}
			return nil
		}))
		return func(p backends.Processor) backends.Processor { return p }
	})
	const addr = "127.0.0.1:2544"
	config := func(saveProcess string) AppConfig {
		return AppConfig{
			LogFile:      log.OutputOff.String(),
			AllowedHosts: []string{"test.com"},
			Servers: []ServerConfig{{
				ListenInterface: addr, IsEnabled: true, Hostname: "mail.test.com",
				MaxClients: 5, Timeout: 5, MaxSize: 1024,
			}},
			BackendConfig: backends.BackendConfig{
				"save_process":       saveProcess,
				"save_workers_size":  1,
				"log_received_mails": false,
				"primary_mail_host":  "test.com",
			},
		}
	}
	deliver := func() string {
		t.Helper()
		conn, r, line, err := greeting(t, addr)
		if err != nil || !strings.HasPrefix(line, "220 ") {
			t.Fatalf("expected a greeting, got %q, %v", line, err)
		}
		reply, err := smtpTransaction(conn, r)
		if err != nil {
			t.Fatal("no reply to the message:", err)
		}
		_, _ = fmt.Fprint(conn, "QUIT\r\n")
		return reply
	}

	cfg := config("HeadersParser|TestFlakyInit")
	d := Daemon{Config: &cfg}
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	defer d.Shutdown()
	if reply := deliver(); !strings.HasPrefix(reply, "250 ") {
		t.Fatalf("expected mail to be accepted before the reload, got %q", reply)
	}

	// a reload with a backend config that cannot be loaded, at a moment when the
	// old one cannot be brought back either
	away.Store(true)
	if err := d.ReloadConfig(config("NoSuchProcessor")); err != nil {
		t.Fatal(err)
	}
	// We are still here, and so is the server. Without a backend it cannot even
	// validate a recipient, which is as far as a sender gets.
	if reply := deliver(); reply != "451 4.3.0 Error: could not validate the recipient: storage not available" {
		t.Errorf("expected mail to be turned away with a 451 while there is no backend, got %q", reply)
	}

	// a config that works brings it back
	away.Store(false)
	if err := d.ReloadConfig(config("HeadersParser|TestFlakyInit")); err != nil {
		t.Fatal(err)
	}
	if reply := deliver(); !strings.HasPrefix(reply, "250 ") {
		t.Errorf("expected mail to be accepted again after a working config was loaded, got %q", reply)
	}
}
