package guerrilla

import (
	"bufio"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/phires/go-guerrilla/log"
	"github.com/phires/go-guerrilla/mail"
	"github.com/phires/go-guerrilla/mocks"
)

// TryBorrow never waits: a pool that has lent out all its clients says so.
func TestPoolTryBorrow(t *testing.T) {
	mainlog, _ := log.GetLogger(log.OutputOff.String(), "info")
	pool := NewPool(2)
	envelopes := mail.NewPool(2)
	borrow := func(id uint64) (Poolable, error) {
		type result struct {
			p   Poolable
			err error
		}
		done := make(chan result, 1)
		go func() {
			p, err := pool.TryBorrow(mocks.NewConn().Server, id, mainlog, envelopes)
			done <- result{p, err}
		}()
		select {
		case r := <-done:
			return r.p, r.err
		case <-time.After(3 * time.Second):
			t.Fatal("TryBorrow did not return, it must not wait for a client")
			return nil, nil
		}
	}
	giveBack := func(p Poolable) {
		envelopes.Return(p.(*client).Envelope)
		pool.Return(p)
	}

	first, err := borrow(1)
	if err != nil || first == nil {
		t.Fatalf("expected a client, got %v, %v", first, err)
	}
	second, err := borrow(2)
	if err != nil || second == nil {
		t.Fatalf("expected a second client, got %v, %v", second, err)
	}
	if got := pool.GetActiveClientsCount(); got != 2 {
		t.Errorf("expected 2 active clients, got %d", got)
	}
	if p, err := borrow(3); err != ErrPoolFull || p != nil {
		t.Errorf("expected ErrPoolFull from a pool that is lent out, got %v, %v", p, err)
	}
	if got := pool.GetActiveClientsCount(); got != 2 {
		t.Errorf("a refused TryBorrow must not take a slot, there are %d active clients", got)
	}

	// a client that came back can be borrowed again, as good as new
	first.(*client).failures, first.(*client).junk = 7, 7
	giveBack(first)
	third, err := borrow(4)
	if err != nil || third == nil {
		t.Fatalf("expected a client after one was returned, got %v, %v", third, err)
	}
	if c := third.(*client); c.failures != 0 || c.junk != 0 {
		t.Errorf("the client came out of the pool with the record of its last session: %d failures, %d junk", c.failures, c.junk)
	}

	pool.ShutdownState()
	if p, err := borrow(5); err != ErrPoolShuttingDown || p != nil {
		t.Errorf("expected ErrPoolShuttingDown, got %v, %v", p, err)
	}
	giveBack(second)
	giveBack(third)
	pool.ShutdownWait()
}

// nextLine reads the next line that the server sends without being asked, and
// fails the test if none arrives
func nextLine(t *testing.T, r *textproto.Reader, what string) string {
	t.Helper()
	type result struct {
		line string
		err  error
	}
	got := make(chan result, 1)
	go func() {
		line, err := r.ReadLine()
		got <- result{line, err}
	}()
	res := waitFor(t, got, what)
	if res.err != nil {
		t.Fatalf("%s: %v", what, res.err)
	}
	return res.line
}

// runServer starts s on a port of its own and returns the address it listens on.
// The server is shut down with the test.
func runServer(t *testing.T, s *server) string {
	t.Helper()
	addr := make(chan string, 1)
	s.listen = func(network, address string) (net.Listener, error) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err == nil {
			addr <- l.Addr().String()
		}
		return l, err
	}
	var startWG sync.WaitGroup
	startWG.Add(1)
	go func() {
		if err := s.Start(&startWG); err != nil {
			t.Error("server did not start because:", err)
			startWG.Done()
		}
	}()
	startWG.Wait()
	t.Cleanup(s.Shutdown)
	select {
	case a := <-addr:
		return a
	default:
		t.Fatal("the server is not listening")
		return ""
	}
}

// greeting connects to addr and returns the connection with the first line that
// the server sends, or the error of waiting for it
func greeting(t *testing.T, addr string) (net.Conn, *bufio.Reader, string, error) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	r := bufio.NewReader(conn)
	line, err := r.ReadString('\n')
	return conn, r, strings.TrimRight(line, "\r\n"), err
}

// A client that connects while every client slot is taken is told so and let
// go. The accept loop used to wait for a slot instead, and while it waited it
// accepted nobody: connections piled up without a greeting or a refusal, for as
// long as the clients inside cared to stay - a NOOP ahead of each timeout was
// all that took.
func TestFullPoolRefusesClients(t *testing.T) {
	defer cleanTestArtifacts(t)
	const maxClients = 2
	s, backend := newTestServer(t, "127.0.0.1:0", maxClients, 30)
	defer func() { _ = backend.Shutdown() }()
	addr := runServer(t, s)

	// fill the pool
	var inside []net.Conn
	var insideReaders []*bufio.Reader
	for i := 0; i < maxClients; i++ {
		conn, r, line, err := greeting(t, addr)
		if err != nil || !strings.HasPrefix(line, "220 ") {
			t.Fatalf("client %d: expected a greeting, got %q, %v", i+1, line, err)
		}
		inside = append(inside, conn)
		insideReaders = append(insideReaders, r)
	}

	// Everybody else is refused at once. Twenty of them in a row: the loop must
	// not get stuck on any.
	start := time.Now()
	for i := 0; i < 20; i++ {
		_, r, line, err := greeting(t, addr)
		if err != nil || line != "421 4.3.2 Too many connections, please try again later" {
			t.Fatalf("connection %d to a full server: expected a 421, got %q, %v", i+1, line, err)
		}
		if _, err := r.ReadString('\n'); err == nil {
			t.Fatalf("connection %d: expected the server to hang up after the 421", i+1)
		}
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("refusing 20 connections took %v", took)
	}
	if got := s.GetActiveClientsCount(); got != maxClients {
		t.Errorf("expected %d active clients, got %d", maxClients, got)
	}

	// the clients inside are not affected
	if _, err := fmt.Fprint(inside[0], "NOOP\r\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := insideReaders[0].ReadString('\n'); err != nil || !strings.HasPrefix(line, "2") {
		t.Errorf("expected the first client to carry on, got %q, %v", line, err)
	}

	// and when one of them leaves there is room again
	if _, err := fmt.Fprint(inside[0], "QUIT\r\n"); err != nil {
		t.Fatal(err)
	}
	_, _ = insideReaders[0].ReadString('\n')
	if got := waitForActiveClients(s, maxClients-1, 3*time.Second); got != maxClients-1 {
		t.Fatalf("expected a slot to be free after QUIT, there are %d active clients", got)
	}
	if _, _, line, err := greeting(t, addr); err != nil || !strings.HasPrefix(line, "220 ") {
		t.Errorf("expected a greeting once there was room, got %q, %v", line, err)
	}
}

// On a server that does TLS from the first byte there is no way to say 421 in
// plain text. A client that there is no room for is just let go.
func TestFullPoolClosesTLSClients(t *testing.T) {
	defer cleanTestArtifacts(t)
	p := newTestPKI(t)
	sc := p.serverConfig(t)
	sc.TLS.StartTLSOn = false
	sc.TLS.AlwaysOn = true
	sc.MaxClients = 1
	sc.Timeout = 30
	s, _, err := testServer(t, sc)
	if err != nil {
		t.Fatal(err)
	}
	addr := runServer(t, s)

	inside, err := tls.Dial("tcp", addr, &tls.Config{RootCAs: p.caPool, ServerName: "mx.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inside.Close() }()
	_ = inside.SetDeadline(time.Now().Add(5 * time.Second))
	if line, err := bufio.NewReader(inside).ReadString('\n'); err != nil || !strings.HasPrefix(line, "220 ") {
		t.Fatalf("expected a greeting over TLS, got %q, %v", line, err)
	}

	_, _, line, err := greeting(t, addr)
	if err == nil || line != "" {
		t.Errorf("expected the connection to be closed without a word, got %q, %v", line, err)
	}
	// closed, that is - not left waiting until the test gave up on it
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		t.Error("the connection was neither served nor closed:", err)
	}
}

// A session gets MaxErrors refused commands without delivering a message, then
// it is over. Only unknown commands used to be counted: a client could have any
// number of MAIL and RCPT commands refused, each one logged, and stay connected.
func TestTooManyErrorsEndTheSession(t *testing.T) {
	defer cleanTestArtifacts(t)
	sc := getMockServerConfig()
	w, r, wg, mails := captureSession(t, sc)

	const denied = "454 4.1.1 Error: Relay access denied: not-local.example"
	refuse := func(times int) {
		t.Helper()
		for i := 0; i < times; i++ {
			expectReply(t, w, r, "RCPT TO:<someone@not-local.example>", denied)
		}
	}
	expectReply(t, w, r, "HELO client.example.net", "250")
	expectReply(t, w, r, "MAIL FROM:<sender@example.net>", "250")
	// one short of the limit, and the session is still good for a message
	refuse(MaxErrors - 1)
	expectReply(t, w, r, "RCPT TO:<victim@test.com>", "250")
	expectReply(t, w, r, "DATA", "354")
	expectReply(t, w, r, "Subject: delivered\r\n\r\nbody\r\n.", "250 2.0.0 OK: queued as")

	// delivering the message cleared the record: the same again
	expectReply(t, w, r, "MAIL FROM:<sender@example.net>", "250")
	refuse(MaxErrors - 1)
	// the one too many is answered as before, and then the session is ended
	expectReply(t, w, r, "RCPT TO:<someone@not-local.example>", denied)
	if line := nextLine(t, r, "the 421 that ends the session"); line != "421 4.7.0 Error: too many errors" {
		t.Fatalf("expected a 421 after %d errors, got %q", MaxErrors, line)
	}
	waitFor(t, sessionEnd(wg), "the session to end")
	if _, err := r.ReadLine(); err == nil {
		t.Error("expected the server to hang up")
	}
	if got := mails(); len(got) != 1 {
		t.Errorf("expected the one message to be delivered, the backend got %d", len(got))
	}
}

// Commands that do nothing for a mail transaction are free up to a point. Past
// MaxJunkCommands each of them counts as an error: a NOOP ahead of every timeout
// must not keep a connection, and with it a client slot, for good.
func TestJunkCommandsAreLimited(t *testing.T) {
	defer cleanTestArtifacts(t)
	sc := getMockServerConfig()
	w, r, wg, _ := captureSession(t, sc)

	noop := func(times int) {
		t.Helper()
		for i := 0; i < times; i++ {
			expectReply(t, w, r, "NOOP", "200 2.0.0 OK")
		}
	}
	// HELO is one of them
	expectReply(t, w, r, "HELO client.example.net", "250")
	noop(MaxJunkCommands - 1)
	// a message in between, and the count starts over
	expectReply(t, w, r, "MAIL FROM:<sender@example.net>", "250")
	expectReply(t, w, r, "RCPT TO:<victim@test.com>", "250")
	expectReply(t, w, r, "DATA", "354")
	expectReply(t, w, r, "Subject: delivered\r\n\r\nbody\r\n.", "250 2.0.0 OK: queued as")
	noop(MaxJunkCommands)

	// from here on each one is an error, of which a session gets MaxErrors
	noop(MaxErrors - 1)
	expectReply(t, w, r, "NOOP", "200 2.0.0 OK")
	if line := nextLine(t, r, "the 421 that ends the session"); line != "421 4.7.0 Error: too many errors" {
		t.Fatalf("expected a 421 after %d junk commands and %d more, got %q", MaxJunkCommands, MaxErrors, line)
	}
	waitFor(t, sessionEnd(wg), "the session to end")
}
