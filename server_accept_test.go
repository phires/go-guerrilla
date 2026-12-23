package guerrilla

import (
	"bufio"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/phires/go-guerrilla/backends"
	"github.com/phires/go-guerrilla/log"
)

func TestAcceptBackoff(t *testing.T) {
	var b acceptBackoff
	want := []time.Duration{5, 10, 20, 40, 80, 160, 320, 640, 1000, 1000, 1000}
	for i, ms := range want {
		if got := b.next(); got != ms*time.Millisecond {
			t.Errorf("attempt %d: expected a pause of %v, got %v", i+1, ms*time.Millisecond, got)
		}
	}
	b.reset()
	if got := b.next(); got != 5*time.Millisecond {
		t.Errorf("after a reset: expected a pause of 5ms, got %v", got)
	}
}

// flakyListener is a listener whose Accept can be made to fail the way it does
// when the process has run out of file descriptors: at once, and every time.
type flakyListener struct {
	net.Listener
	failing atomic.Bool
	closed  atomic.Bool
	// waiting is true while a call is waiting for a connection on the real listener
	waiting atomic.Bool

	mu    sync.Mutex
	calls []time.Time // when Accept was called
}

func (l *flakyListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	l.calls = append(l.calls, time.Now())
	l.mu.Unlock()
	if l.failing.Load() && !l.closed.Load() {
		return nil, &net.OpError{Op: "accept", Net: "tcp", Err: errors.New("accept4: too many open files")}
	}
	l.waiting.Store(true)
	defer l.waiting.Store(false)
	return l.Listener.Accept()
}

func (l *flakyListener) Close() error {
	l.closed.Store(true)
	return l.Listener.Close()
}

// callsSince returns how many times Accept was called at or after t
func (l *flakyListener) callsSince(t time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, c := range l.calls {
		if !c.Before(t) {
			n++
		}
	}
	return n
}

// An Accept that fails must not be retried in a busy loop. It used to be: with
// the process out of file descriptors and a single connection waiting, the
// server went round as fast as it could, burning a CPU and writing some 1500
// log lines a second, each with an fsync, for as long as the condition lasted.
func TestAcceptErrorsAreRetriedWithBackoff(t *testing.T) {
	defer cleanTestArtifacts(t)
	sc := getMockServerConfig()
	sc.TLS.StartTLSOn = false
	sc.LogFile = filepath.Join(t.TempDir(), "server.log")
	mainlog, err := log.GetLogger(sc.LogFile, "info")
	if err != nil {
		t.Fatal(err)
	}
	backend, err := backends.New(backends.BackendConfig{"log_received_mails": false, "save_workers_size": 1}, mainlog)
	if err != nil {
		t.Fatal(err)
	}
	server, err := newServer(sc, backend, mainlog)
	if err != nil {
		t.Fatal(err)
	}
	listener := &flakyListener{}
	listener.failing.Store(true)
	server.listen = func(network, address string) (net.Listener, error) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		listener.Listener = l
		return listener, err
	}

	var startWG sync.WaitGroup
	startWG.Add(1)
	started := time.Now()
	stopped := make(chan error, 1)
	go func() { stopped <- server.Start(&startWG) }()
	startWG.Wait()

	// Accept keeps failing. In 400ms the pauses of 5, 10, 20, 40, 80 and 160ms
	// fit, which makes 7 attempts - not the thousands of a busy loop.
	time.Sleep(400 * time.Millisecond)
	if n := listener.callsSince(started); n < 3 || n > 12 {
		t.Errorf("expected Accept to be retried a handful of times in 400ms, it was called %d times", n)
	}

	// the cause goes away: the server has to notice by itself and serve the next client
	listener.failing.Store(false)
	for deadline := time.Now().Add(3 * time.Second); !listener.waiting.Load(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the server did not go back to accepting clients")
		}
	}
	// ... and when Accept fails again after that, the pauses start from the
	// beginning. The switch is thrown before the client connects, so that it is
	// the very next Accept that fails.
	listener.failing.Store(true)
	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if greeting, err := bufio.NewReader(conn).ReadString('\n'); err != nil || !strings.HasPrefix(greeting, "220") {
		t.Fatalf("expected the client to be served after the error passed, got %q, %v", greeting, err)
	}
	served := time.Now()
	time.Sleep(150 * time.Millisecond)
	// 5 + 10 + 20 + 40ms fit into 150ms. Had the pause not been reset, the next
	// attempt would be most of a second away.
	if n := listener.callsSince(served); n < 3 {
		t.Errorf("expected the pauses to start over after a successful Accept, but Accept was called %d times in 150ms", n)
	}

	// a shutdown must not have to wait for the error to pass
	done := make(chan struct{})
	go func() {
		server.Shutdown()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown did not return while Accept was failing")
	}
	select {
	case err := <-stopped:
		if err != nil {
			t.Error("Start returned an error:", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return after the shutdown")
	}

	// one log line per failed attempt, and each says when the next one is due
	logged, err := os.ReadFile(sc.LogFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Count(string(logged), "Error accepting client, retrying in")
	if lines < 3 || lines > 40 {
		t.Errorf("expected a log line per failed attempt, got %d lines", lines)
	}
	for _, want := range []string{"retrying in 5ms", "retrying in 10ms", "too many open files"} {
		if !strings.Contains(string(logged), want) {
			t.Errorf("expected the log to contain %q, the log was:\n%s", want, logged)
		}
	}
}
