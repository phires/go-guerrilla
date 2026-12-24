package backends

import (
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/phires/go-guerrilla/log"
	"github.com/phires/go-guerrilla/mail"
)

func TestRedisGeneric(t *testing.T) {

	e := mail.NewEnvelope("127.0.0.1", 1)
	e.RcptTo = append(e.RcptTo, mail.Address{User: "test", Host: "inbox.example"})

	l, _ := log.GetLogger("./test_redis.log", "debug")
	g, err := New(BackendConfig{
		"save_process":         "Hasher|Redis",
		"redis_interface":      "127.0.0.1:6379",
		"redis_expire_seconds": 7200,
	}, l)
	if err != nil {
		t.Error(err)
		return
	}
	err = g.Start()
	if err != nil {
		t.Error(err)
		return
	}
	defer func() {
		err := g.Shutdown()
		if err != nil {
			t.Error(err)
		}
	}()
	if gateway, ok := g.(*BackendGateway); ok {
		r := gateway.Process(e, TaskSaveMail)
		if !strings.Contains(r.String(), "250 2.0.0 OK") {
			t.Error("redis processor didn't result with expected result, it said", r)
		}
	}
	// check the log
	if _, err := os.Stat("./test_redis.log"); err != nil {
		t.Error(err)
		return
	}
	if b, err := os.ReadFile("./test_redis.log"); err != nil {
		t.Error(err)
		return
	} else {
		if !strings.Contains(string(b), "SETEX") {
			t.Error("Log did not contain SETEX, the log was: ", string(b))
		}
	}

	if err := l.Close(); err != nil {
		t.Error(err)
		return
	}

	if err := os.Remove("./test_redis.log"); err != nil {
		t.Error(err)
	}

}

// testRedisConn is a redis connection for the tests. A broken one fails every
// command, the way a connection does after redis went away.
type testRedisConn struct {
	broken bool
	closed *atomic.Int32
}

func (c *testRedisConn) Close() error {
	c.closed.Add(1)
	return nil
}

func (c *testRedisConn) Do(commandName string, args ...interface{}) (interface{}, error) {
	if c.broken {
		return nil, errors.New("write tcp 127.0.0.1:6379: broken pipe")
	}
	return "OK", nil
}

// TestRedisReconnectsAfterError: a connection that failed must not be used
// again. The processor used to remember "connected" forever, so after a redis
// restart or any network fault it failed every message until the daemon itself
// was restarted.
func TestRedisReconnectsAfterError(t *testing.T) {
	origDialer := RedisDialer
	defer func() { RedisDialer = origDialer }()
	var dials, closed atomic.Int32
	RedisDialer = func(network, address string, options ...RedisDialOption) (RedisConn, error) {
		// the first connection is the one that breaks
		return &testRedisConn{broken: dials.Add(1) == 1, closed: &closed}, nil
	}

	l, _ := log.GetLogger(log.OutputOff.String(), "info")
	g, err := New(BackendConfig{
		"save_process":         "Hasher|Redis",
		"redis_interface":      "127.0.0.1:6379",
		"redis_expire_seconds": 7200,
	}, l)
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
	newEnvelope := func() *mail.Envelope {
		e := mail.NewEnvelope("127.0.0.1", 1)
		e.RcptTo = append(e.RcptTo, mail.Address{User: "test", Host: "inbox.example"})
		return e
	}

	// the connection breaks under this message, it cannot be saved
	// and the sender has to be told to try again, not to give up
	if res := g.Process(newEnvelope(), TaskSaveMail); res.Code() != 451 {
		t.Error("expected the first message to fail on the broken connection with a 451, got:", res)
	}
	if n := closed.Load(); n != 1 {
		t.Errorf("expected the broken connection to be closed, it was closed %d times", n)
	}
	// the next message gets a new connection
	if res := g.Process(newEnvelope(), TaskSaveMail); res.Code() != 250 {
		t.Error("expected the processor to reconnect for the second message, got:", res)
	}
	if n := dials.Load(); n != 2 {
		t.Errorf("expected 2 connections to be dialed, got %d", n)
	}
	// and keeps it
	if res := g.Process(newEnvelope(), TaskSaveMail); res.Code() != 250 {
		t.Error("expected the third message to be saved, got:", res)
	}
	if n := dials.Load(); n != 2 {
		t.Errorf("expected the healthy connection to be reused, but %d were dialed", n)
	}
}
