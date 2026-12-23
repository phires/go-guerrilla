package backends

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/phires/go-guerrilla/log"
	"github.com/phires/go-guerrilla/mail"
)

func TestStates(t *testing.T) {
	gw := BackendGateway{}
	str := gw.State.String()
	if strings.Index(str, "NewState") != 0 {
		t.Error("Backend should begin in NewState")
	}
}

func TestInitialize(t *testing.T) {
	c := BackendConfig{
		"save_process":       "HeadersParser|Debugger",
		"log_received_mails": true,
		"save_workers_size":  "1",
	}

	gateway := &BackendGateway{}
	err := gateway.Initialize(c)
	if err != nil {
		t.Error("Gateway did not init because:", err)
		t.Fail()
	}
	if gateway.processors == nil {
		t.Error("gateway.chains should not be nil")
	} else if len(gateway.processors) != 1 {
		t.Error("len(gateway.chains) should be 1, but got", len(gateway.processors))
	}

	if gateway.conveyor == nil {
		t.Error("gateway.conveyor should not be nil")
	} else if cap(gateway.conveyor) != gateway.workersSize() {
		t.Error("gateway.conveyor channel buffer cap does not match worker size, cap was", cap(gateway.conveyor))
	}

	if gateway.GetState() != BackendStateInitialized {
		t.Error("gateway state is not in initialized state, got ", gateway.GetState())
	}

}

func TestStartProcessStop(t *testing.T) {
	c := BackendConfig{
		"save_process":       "HeadersParser|Debugger",
		"log_received_mails": true,
		"save_workers_size":  2,
	}

	gateway := &BackendGateway{}
	err := gateway.Initialize(c)

	mainlog, _ := log.GetLogger(log.OutputOff.String(), "debug")
	Svc.SetMainlog(mainlog)

	if err != nil {
		t.Error("Gateway did not init because:", err)
		t.Fail()
	}
	err = gateway.Start()
	if err != nil {
		t.Error("Gateway did not start because:", err)
		t.Fail()
	}
	if gateway.GetState() != BackendStateRunning {
		t.Error("gateway state is not in running state, got ", gateway.GetState())
	}
	// can we place an envelope on the conveyor channel?

	e := &mail.Envelope{
		RemoteIP: "127.0.0.1",
		QueuedId: "abc12345",
		Helo:     "helo.example.com",
		MailFrom: mail.Address{User: "test", Host: "example.com"},
		TLS:      true,
	}
	e.PushRcpt(mail.Address{User: "test", Host: "example.com"})
	e.Data.WriteString("Subject:Test\n\nThis is a test.")
	notify := make(chan *notifyMsg)

	gateway.conveyor <- &workerMsg{e, notify, TaskSaveMail}

	// it should not produce any errors
	// headers (subject) should be parsed.

	select {
	case status := <-notify:

		if status.err != nil {
			t.Error("envelope processing failed with:", status.err)
		}
		if e.Header["Subject"][0] != "Test" {
			t.Error("envelope processing did not parse header")
		}

	case <-time.After(time.Second):
		t.Error("gateway did not respond after 1 second")
		t.Fail()
	}

	err = gateway.Shutdown()
	if err != nil {
		t.Error("Gateway did not shutdown")
	}
}

// testEnvelope builds a minimal envelope that the gateway will accept
func testEnvelope() *mail.Envelope {
	e := &mail.Envelope{
		RemoteIP: "127.0.0.1",
		QueuedId: "abc12345",
		Helo:     "helo.example.com",
		MailFrom: mail.Address{User: "test", Host: "example.com"},
	}
	e.PushRcpt(mail.Address{User: "test", Host: "example.com"})
	e.Data.WriteString("Subject:Test\n\nThis is a test.")
	return e
}

// TestGatewayEnqueueTimeout covers H5: the save timeout only ever guarded the
// select that waits for the *answer*, never the send onto the conveyor. The
// conveyor is buffered with workersSize (1 by default), so as soon as a worker
// gets stuck any number of connection goroutines pile up on that send with no
// timeout at all - each of them holding a client and a pool slot.
func TestGatewayEnqueueTimeout(t *testing.T) {
	// a processor that blocks until the test lets it go
	release := make(chan struct{})
	entered := make(chan struct{}, 8)
	Svc.AddProcessor("TestBlocker", func() Decorator {
		return func(p Processor) Processor {
			return ProcessWith(func(e *mail.Envelope, task SelectTask) (Result, error) {
				entered <- struct{}{}
				<-release
				return p.Process(e, task)
			})
		}
	})

	c := BackendConfig{
		"save_process":      "TestBlocker",
		"save_workers_size": 1,
		"gw_save_timeout":   "500ms",
	}
	mainlog, _ := log.GetLogger(log.OutputOff.String(), "info")
	Svc.SetMainlog(mainlog)

	gateway := &BackendGateway{}
	if err := gateway.Initialize(c); err != nil {
		t.Fatal("gateway did not init because:", err)
	}
	if err := gateway.Start(); err != nil {
		t.Fatal("gateway did not start because:", err)
	}
	defer func() {
		close(release) // let the stuck worker finish, so that Shutdown can return
		if err := gateway.Shutdown(); err != nil {
			t.Error("gateway did not shutdown because:", err)
		}
	}()

	// the only worker picks this one up and gets stuck in the processor
	if res := gateway.Process(testEnvelope(), TaskSaveMail); res.Code() < 400 {
		t.Error("expected the first message to time out, got:", res)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("the worker never reached the processor")
	}
	// this one fits in the conveyor's buffer, nobody will pick it up
	if res := gateway.Process(testEnvelope(), TaskSaveMail); res.Code() < 400 {
		t.Error("expected the second message to time out, got:", res)
	}

	// The buffer is full and the worker is stuck, so this send has nowhere to go.
	// It has to give up on the save timeout instead of blocking forever.
	done := make(chan Result, 1)
	go func() {
		done <- gateway.Process(testEnvelope(), TaskSaveMail)
	}()
	select {
	case res := <-done:
		if res.Code() < 400 {
			t.Error("expected a failure result for the third message, got:", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Process blocked on the conveyor: the send onto the channel has no timeout")
	}
}

// TestGatewayEnqueueAfterShutdown covers H5: a Process call that races with
// Shutdown must not park on a conveyor that no worker reads any more. It used to
// leak the message, a drain goroutine and a locked envelope with it.
func TestGatewayEnqueueAfterShutdown(t *testing.T) {
	c := BackendConfig{
		"save_process":       "HeadersParser|Debugger",
		"log_received_mails": true,
		"save_workers_size":  1,
		"gw_save_timeout":    "30s", // long, so a hang would not be masked by a timeout
	}
	mainlog, _ := log.GetLogger(log.OutputOff.String(), "info")
	Svc.SetMainlog(mainlog)

	gateway := &BackendGateway{}
	if err := gateway.Initialize(c); err != nil {
		t.Fatal("gateway did not init because:", err)
	}
	if err := gateway.Start(); err != nil {
		t.Fatal("gateway did not start because:", err)
	}
	if err := gateway.Shutdown(); err != nil {
		t.Fatal("gateway did not shutdown because:", err)
	}
	// no workers left, but pretend the state check was passed just before the
	// shutdown landed - that is exactly the race the review describes
	gateway.setState(BackendStateRunning)

	done := make(chan Result, 1)
	go func() {
		done <- gateway.Process(testEnvelope(), TaskSaveMail)
	}()
	select {
	case res := <-done:
		if res.Code() < 400 {
			t.Error("expected a failure result after shutdown, got:", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Process parked on a conveyor that no worker reads any more")
	}
}

// TestGatewayShutdownDrainsConveyor covers H5: a message that made it into the
// conveyor's buffer just as the workers stopped has nobody left to pick it up.
// Its caller used to sit there for the full save timeout and leak a drain
// goroutine and a locked envelope on the way out. Shutdown has to answer it.
//
// The gateway is deliberately not started: with no worker reading the conveyor,
// a queued message is in exactly the situation the race produces.
func TestGatewayShutdownDrainsConveyor(t *testing.T) {
	c := BackendConfig{
		"save_process":       "HeadersParser|Debugger",
		"log_received_mails": true,
		"save_workers_size":  1,
	}
	mainlog, _ := log.GetLogger(log.OutputOff.String(), "info")
	Svc.SetMainlog(mainlog)

	gateway := &BackendGateway{}
	if err := gateway.Initialize(c); err != nil {
		t.Fatal("gateway did not init because:", err)
	}

	msg := &workerMsg{e: testEnvelope(), notifyMe: make(chan *notifyMsg), task: TaskSaveMail}
	gateway.conveyor <- msg
	answered := make(chan *notifyMsg, 1)
	go func() {
		answered <- <-msg.notifyMe
	}()

	if err := gateway.Shutdown(); err != nil {
		t.Fatal("gateway did not shutdown because:", err)
	}
	select {
	case n := <-answered:
		if n.err == nil {
			t.Error("expected the queued message to be answered with an error, got", n)
		}
	case <-time.After(3 * time.Second):
		t.Error("the queued message was never answered, its caller is left waiting " +
			"out the whole save timeout")
	}
}

// TestGatewayStateRace covers H1: the gateway's state is written under gw.Mutex
// by Initialize/Start/Shutdown, but Process and ValidateRcpt used to read it
// without holding the lock. Only meaningful when run with -race.
func TestGatewayStateRace(t *testing.T) {
	c := BackendConfig{
		"save_process":       "HeadersParser|Debugger",
		"log_received_mails": true,
		"save_workers_size":  1,
	}
	mainlog, _ := log.GetLogger(log.OutputOff.String(), "info")
	Svc.SetMainlog(mainlog)

	gateway := &BackendGateway{}
	if err := gateway.Initialize(c); err != nil {
		t.Fatal("gateway did not init because:", err)
	}
	if err := gateway.Start(); err != nil {
		t.Fatal("gateway did not start because:", err)
	}

	begin := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e := &mail.Envelope{RemoteIP: "127.0.0.1", QueuedId: "abc12345"}
			e.PushRcpt(mail.Address{User: "test", Host: "example.com"})
			<-begin
			for k := 0; k < 100; k++ {
				// reads the state
				_ = gateway.ValidateRcpt(e)
			}
		}()
	}
	close(begin)
	// writes the state
	if err := gateway.Shutdown(); err != nil {
		t.Error("gateway did not shutdown because:", err)
	}
	wg.Wait()

	if gateway.GetState() != BackendStateShuttered {
		t.Error("gateway should be in shuttered state, got", gateway.GetState())
	}
	// the deprecated State field has to stay in sync with the atomic one
	if gateway.State != gateway.GetState() {
		t.Error("the deprecated State field should mirror GetState(), got",
			gateway.State, "want", gateway.GetState())
	}
}

// TestGatewayShutdownWithBusyWorker covers the second half of the shutdown
// deadlock: stopWorkers used to send on unbuffered channels while Shutdown held
// the gateway's mutex. A worker that is inside a processor does not read its
// stop channel, so Shutdown - and every Initialize / Start / Shutdown queued up
// behind the mutex - waited for as long as that processor ran. Shutdown now gives
// the workers a grace period, reports ErrShutdownTimeout, and can be retried.
func TestGatewayShutdownWithBusyWorker(t *testing.T) {
	// a processor that blocks until the test lets it go
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	Svc.AddProcessor("TestShutdownBlocker", func() Decorator {
		return func(p Processor) Processor {
			return ProcessWith(func(e *mail.Envelope, task SelectTask) (Result, error) {
				entered <- struct{}{}
				<-release
				return p.Process(e, task)
			})
		}
	})
	c := BackendConfig{
		"save_process":      "TestShutdownBlocker",
		"save_workers_size": 1,
		"gw_save_timeout":   "300ms",
		// shorter than the save timeout, the grace period is the longer of the two
		"gw_val_rcpt_timeout": "100ms",
	}
	mainlog, _ := log.GetLogger(log.OutputOff.String(), "info")
	Svc.SetMainlog(mainlog)

	gateway := &BackendGateway{}
	if err := gateway.Initialize(c); err != nil {
		t.Fatal("gateway did not init because:", err)
	}
	gateway.config = c // what New() does, Reinitialize below needs it
	if err := gateway.Start(); err != nil {
		t.Fatal("gateway did not start because:", err)
	}
	released := false
	defer func() {
		if !released {
			close(release) // never leave the worker stuck behind a failed test
		}
	}()

	// the only worker picks this one up and stays inside the processor
	e := testEnvelope()
	if res := gateway.Process(e, TaskSaveMail); res.Code() < 400 {
		t.Error("expected the message to time out, got:", res)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("the worker never reached the processor")
	}

	shutdown := func() (error, bool) {
		done := make(chan error, 1)
		go func() { done <- gateway.Shutdown() }()
		select {
		case err := <-done:
			return err, true
		case <-time.After(5 * time.Second):
			return nil, false
		}
	}

	start := time.Now()
	err, returned := shutdown()
	if !returned {
		close(release)
		released = true
		t.Fatal("Shutdown blocked on a worker that is inside a processor")
	}
	if err != ErrShutdownTimeout {
		t.Error("expected ErrShutdownTimeout while the worker is busy, got:", err)
	}
	if waited := time.Since(start); waited < 250*time.Millisecond {
		t.Error("Shutdown gave up after", waited, "- it has to give the worker the grace period")
	}
	if state := gateway.GetState(); state != BackendStateError {
		t.Error("expected BackendStateError after a timed out shutdown, got:", state)
	}
	// it must have let go of the mutex, and it must not take new work
	if res := gateway.Process(testEnvelope(), TaskSaveMail); res.Code() < 400 {
		t.Error("expected the gateway to refuse work after a timed out shutdown, got:", res)
	}
	if err := gateway.Start(); err == nil {
		t.Error("Start must not launch new workers while an old one is still busy")
	}

	// a second attempt while the worker is still busy times out again, it must
	// not panic on the signals that were given already
	if err, returned := shutdown(); !returned || err != ErrShutdownTimeout {
		t.Error("expected the second Shutdown to time out as well, got:", err, returned)
	}

	// once the worker is back, Shutdown completes
	close(release)
	released = true
	if err, returned := shutdown(); !returned || err != nil {
		t.Fatal("expected Shutdown to complete after the worker returned, got:", err, returned)
	}
	if state := gateway.GetState(); state != BackendStateShuttered {
		t.Error("expected BackendStateShuttered, got:", state)
	}
	// the envelope was locked for as long as the worker held on to it
	unlocked := make(chan struct{})
	go func() {
		e.Lock()
		e.Unlock()
		close(unlocked)
	}()
	select {
	case <-unlocked:
	case <-time.After(3 * time.Second):
		t.Error("the envelope is still locked after the worker returned")
	}

	// and the gateway can be brought back, with a fresh generation of workers
	if err := gateway.Reinitialize(); err != nil {
		t.Fatal("gateway did not reinitialize because:", err)
	}
	if err := gateway.Start(); err != nil {
		t.Fatal("gateway did not restart because:", err)
	}
	if res := gateway.Process(testEnvelope(), TaskSaveMail); res.Code() != 250 {
		t.Error("expected the restarted gateway to accept mail, got:", res)
	}
	if err := gateway.Shutdown(); err != nil {
		t.Error("gateway did not shutdown because:", err)
	}
}

// What the gateway answers when the backend could not do its job. Unless a
// processor chose a reply of its own, that is a transient failure: the cause is
// on our side, and the sender's queue is the one place where the mail is safe
// until we can take it. These used to be 554s, which told the sender to bounce.
func TestGatewayFailuresAreTransient(t *testing.T) {
	Svc.AddProcessor("TestFailsWithoutResult", func() Decorator {
		return func(p Processor) Processor {
			return ProcessWith(func(e *mail.Envelope, task SelectTask) (Result, error) {
				return nil, errors.New("the disk is on fire")
			})
		}
	})
	Svc.AddProcessor("TestPanics", func() Decorator {
		return func(p Processor) Processor {
			return ProcessWith(func(e *mail.Envelope, task SelectTask) (Result, error) {
				panic("a processor went wrong")
			})
		}
	})
	// a processor that refuses the message as a matter of policy says so itself
	Svc.AddProcessor("TestRefuses", func() Decorator {
		return func(p Processor) Processor {
			return ProcessWith(func(e *mail.Envelope, task SelectTask) (Result, error) {
				return NewResult("550 5.7.1 not accepted here"), errors.New("policy")
			})
		}
	})
	mainlog, _ := log.GetLogger(log.OutputOff.String(), "info")
	cases := []struct {
		name      string
		processor string
		expect    string
	}{
		{"a processor fails without a result", "TestFailsWithoutResult", "451 4.3.0 Error: the disk is on fire"},
		{"a processor panics", "TestPanics", "451 4.3.0 Error: storage failed"},
		{"a processor refuses the message itself", "TestRefuses", "550 5.7.1 not accepted here"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g, err := New(BackendConfig{"save_process": c.processor, "save_workers_size": 1}, mainlog)
			if err != nil {
				t.Fatal(err)
			}
			if err := g.Start(); err != nil {
				t.Fatal(err)
			}
			if res := g.Process(testEnvelope(), TaskSaveMail).String(); res != c.expect {
				t.Errorf("expected %q, got %q", c.expect, res)
			}
			if err := g.Shutdown(); err != nil {
				t.Fatal(err)
			}
			// the backend is down, as it is for a moment during a config reload
			res := g.Process(testEnvelope(), TaskSaveMail).String()
			if !strings.HasPrefix(res, "451 4.3.0 Transaction failed - backend not running") {
				t.Errorf("expected a transient failure while the backend is not running, got %q", res)
			}
			if err := g.ValidateRcpt(testEnvelope()); err != StorageNotAvailable {
				t.Errorf("expected StorageNotAvailable while the backend is not running, got %v", err)
			}
		})
	}
}

// An error of a processor is turned into a reply whatever its text is. The
// gateway used to slice the first three bytes off it to look for a reply code,
// and panicked on a text shorter than that - on the goroutine of the client's
// connection, which took the whole process down.
func TestGatewayProcessorErrorsOfAnyLength(t *testing.T) {
	var text string
	Svc.AddProcessor("TestFailsWith", func() Decorator {
		return func(p Processor) Processor {
			return ProcessWith(func(e *mail.Envelope, task SelectTask) (Result, error) {
				return nil, errors.New(text)
			})
		}
	})
	mainlog, _ := log.GetLogger(log.OutputOff.String(), "info")
	g, err := New(BackendConfig{"save_process": "TestFailsWith", "save_workers_size": 1}, mainlog)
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
	for _, c := range []struct{ err, expect string }{
		{"", "451 4.3.0 Error: "},
		{"x", "451 4.3.0 Error: x"},
		{"no", "451 4.3.0 Error: no"},
		{"55", "451 4.3.0 Error: 55"},
		{"abc", "451 4.3.0 Error: abc"},
		{"5x0 not a code", "451 4.3.0 Error: 5x0 not a code"},
		// an error that starts with a reply code is the reply
		{"550 5.7.1 go away", "550 5.7.1 go away"},
		{"452", "452"},
	} {
		text = c.err
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("error %q: Process panicked: %v", c.err, r)
				}
			}()
			if got := g.Process(testEnvelope(), TaskSaveMail).String(); got != c.expect {
				t.Errorf("error %q: expected the reply %q, got %q", c.err, c.expect, got)
			}
		}()
	}
}
