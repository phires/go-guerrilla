package backends

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/phires/go-guerrilla/log"
	"github.com/phires/go-guerrilla/mail"
)

// inflate decompresses what a compressor returned
func inflate(t *testing.T, compressed string) string {
	t.Helper()
	r, err := zlib.NewReader(strings.NewReader(compressed))
	if err != nil {
		t.Fatalf("not a zlib stream: %v", err)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("could not decompress: %v", err)
	}
	return string(b)
}

// printingRedisConn is a redis connection that does with the arguments of a
// command what the real driver does with a value it has no special case for: it
// prints it. For the compressors that means a call to String().
type printingRedisConn struct {
	fail bool
	// the last argument of each command, as it was printed
	mu      *sync.Mutex
	printed *[]string
}

func (c *printingRedisConn) Close() error { return nil }

func (c *printingRedisConn) Do(commandName string, args ...interface{}) (interface{}, error) {
	if len(args) > 0 {
		value := fmt.Sprint(args[len(args)-1])
		c.mu.Lock()
		*c.printed = append(*c.printed, value)
		c.mu.Unlock()
	}
	if c.fail {
		// the command was sent, the connection broke before the reply
		return nil, errors.New("read tcp 127.0.0.1:6379: connection reset by peer")
	}
	return "OK", nil
}

// usePrintingRedis replaces the redis driver until the test is over, and returns
// a func that gets what was printed for redis so far
func usePrintingRedis(t *testing.T, fail bool) func() []string {
	t.Helper()
	var mu sync.Mutex
	var printed []string
	orig := RedisDialer
	RedisDialer = func(network, address string, options ...RedisDialOption) (RedisConn, error) {
		return &printingRedisConn{fail: fail, mu: &mu, printed: &printed}, nil
	}
	t.Cleanup(func() { RedisDialer = orig })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), printed...)
	}
}

const testEmailData = "Subject: compress me\n\nthe body of the email\n"

// String() must give the whole email every time, and leave the envelope's data
// alone. It used to drain the buffer it reads from: the first call returned the
// email, every call after it only the headers.
func TestDataCompressorDoesNotDrainTheData(t *testing.T) {
	var data bytes.Buffer
	data.WriteString(testEmailData)
	c := newCompressor()
	c.set([]byte("Received: by test\n"), &data)

	want := "Received: by test\n" + testEmailData
	for i := 1; i <= 3; i++ {
		if got := inflate(t, c.String()); got != want {
			t.Errorf("call %d: expected %q, got %q", i, want, got)
		}
	}
	if data.String() != testEmailData {
		t.Errorf("the data was changed, it is now %q", data.String())
	}
}

// the same for the compressor of the GuerrillaRedisDB processor
func TestCompressedDataDoesNotDrainTheData(t *testing.T) {
	var data bytes.Buffer
	data.WriteString(testEmailData)
	c := newCompressedData()
	c.set([]byte("Received: by test\r\n"), &data)

	want := "Received: by test\r\n" + testEmailData
	for i := 1; i <= 3; i++ {
		if got := inflate(t, c.String()); got != want {
			t.Errorf("call %d: expected %q, got %q", i, want, got)
		}
	}
	if data.String() != testEmailData {
		t.Errorf("the data was changed, it is now %q", data.String())
	}
}

// Compressor|Sql stores a row per recipient, and each row has to hold the email.
// All but the first used to get the delivery header alone, while the sender was
// told "250 OK".
func TestCompressorSQLStoresTheEmailForEveryRecipient(t *testing.T) {
	fakeSQLReset()
	defer fakeSQLReset()
	logger, _ := log.GetLogger(log.OutputOff.String(), log.InfoLevel.String())
	g, err := New(BackendConfig{
		"save_process":      "Hasher|Header|Compressor|Sql",
		"mail_table":        "new_mail",
		"primary_mail_host": "example.com",
		"sql_driver":        fakeSQLDriverName,
		"sql_dsn":           "fake",
	}, logger)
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

	e := mail.NewEnvelope("192.0.2.1", 1)
	e.MailFrom = mail.Address{User: "sender", Host: "example.org"}
	for _, user := range []string{"first", "second", "third"} {
		e.PushRcpt(mail.Address{User: user, Host: "example.com"})
	}
	e.Data.WriteString(testEmailData)
	if res := g.Process(e, TaskSaveMail); res.Code() != 250 {
		t.Fatalf("the email was not saved, the backend said: %s", res)
	}

	execs := fakeSQLExecs()
	if len(execs) != 3 {
		t.Fatalf("expected a row per recipient, got %d inserts", len(execs))
	}
	if e.DeliveryHeader == "" {
		t.Fatal("the Header processor set no delivery header")
	}
	want := e.DeliveryHeader + testEmailData
	for i, exec := range execs {
		// the columns: to, from, subject, body, mail, ...
		if body, _ := exec.args[3].(string); body != "gzip" {
			t.Errorf("row %d: expected the body column to say gzip, got %v", i+1, exec.args[3])
		}
		stored, ok := exec.args[4].(string)
		if !ok {
			t.Fatalf("row %d: the mail column is a %T", i+1, exec.args[4])
		}
		if got := inflate(t, stored); got != want {
			t.Errorf("row %d: expected the whole email %q, got %q", i+1, want, got)
		}
	}
	// and whatever comes after the processors still has the email
	if e.Data.String() != testEmailData {
		t.Errorf("the envelope's data was changed, it is now %q", e.Data.String())
	}
}

// Handing the email to redis must not take it away from the envelope: the
// driver prints the compressor to send it, and every processor after Redis used
// to find the email empty.
func TestCompressorRedisLeavesTheEmailInTheEnvelope(t *testing.T) {
	printed := usePrintingRedis(t, false)
	logger, _ := log.GetLogger(log.OutputOff.String(), log.InfoLevel.String())
	g, err := New(BackendConfig{
		"save_process":         "Hasher|Compressor|Redis",
		"redis_interface":      "127.0.0.1:6379",
		"redis_expire_seconds": 7200,
	}, logger)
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

	e := mail.NewEnvelope("192.0.2.1", 1)
	e.MailFrom = mail.Address{User: "sender", Host: "example.org"}
	e.PushRcpt(mail.Address{User: "test", Host: "example.com"})
	e.Data.WriteString(testEmailData)
	if res := g.Process(e, TaskSaveMail); res.Code() != 250 {
		t.Fatalf("the email was not saved, the backend said: %s", res)
	}

	sent := printed()
	if len(sent) != 1 {
		t.Fatalf("expected 1 command to redis, got %d", len(sent))
	}
	if got := inflate(t, sent[0]); got != testEmailData {
		t.Errorf("expected redis to get the whole email, got %q", got)
	}
	if e.Data.String() != testEmailData {
		t.Errorf("the envelope's data was changed, it is now %q", e.Data.String())
	}
}

// GuerrillaRedisDB stores the email in SQL when it could not be written to redis.
// The email has to be complete in that case of all cases. Redis had been handed
// the data by then, which used to leave only the headers for SQL.
func TestGuerrillaRedisDBFallsBackToSQLWithTheWholeEmail(t *testing.T) {
	fakeSQLReset()
	defer fakeSQLReset()
	usePrintingRedis(t, true)
	logger, _ := log.GetLogger(log.OutputOff.String(), log.InfoLevel.String())
	g, err := New(BackendConfig{
		"save_process":         "GuerrillaRedisDB",
		"save_workers_size":    1,
		"mail_table":           "new_mail",
		"sql_driver":           fakeSQLDriverName,
		"sql_dsn":              "fake",
		"redis_interface":      "127.0.0.1:6379",
		"redis_expire_seconds": 7200,
		"primary_mail_host":    "example.com",
	}, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	defer func() {
		if !stopped {
			_ = g.Shutdown()
		}
	}()

	// a full batch, so that the batcher inserts right away
	for i := 0; i < GuerrillaDBAndRedisBatchMax; i++ {
		e := mail.NewEnvelope("192.0.2.1", uint64(i+1))
		e.MailFrom = mail.Address{User: "sender", Host: "example.org"}
		e.PushRcpt(mail.Address{User: fmt.Sprintf("user%d", i), Host: "example.com"})
		if i == 0 {
			e.BinaryMIME = true
			e.Data.WriteString(binaryMailData())
		} else {
			e.Data.WriteString(testEmailData)
		}
		if res := g.Process(e, TaskSaveMail); res.Code() != 250 {
			t.Fatalf("message %d was not saved, the processor said: %s", i+1, res)
		}
	}
	var execs []fakeSQLExec
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if execs = fakeSQLExecs(); len(execs) > 0 {
			break
		}
	}
	if len(execs) != 1 {
		t.Fatalf("expected the batch to arrive in 1 insert, got %d", len(execs))
	}
	// 10 values per row: to, from, subject, body, mail, ...
	args := execs[0].args
	for row := 0; row < GuerrillaDBAndRedisBatchMax; row++ {
		if body, _ := args[row*10+3].(string); body != "gzencode" {
			t.Fatalf("row %d: expected the email to be stored in SQL (gzencode), the body column says %v", row+1, args[row*10+3])
		}
		want := testEmailData
		stored, _ := args[row*10+4].(string)
		if row == 0 {
			b, ok := args[4].([]byte)
			if !ok {
				t.Fatalf("expected a binary SQL fallback, got %T", args[4])
			}
			want, stored = binaryMailData(), string(b)
		}
		got := inflate(t, stored)
		if !strings.HasPrefix(got, "Delivered-To: ") || !strings.HasSuffix(got, want) {
			t.Fatalf("row %d: expected the delivery header followed by the whole email, got %q", row+1, got)
		}
	}

	stopped = true
	if err := g.Shutdown(); err != nil {
		t.Error("backend did not shutdown because:", err)
	}
}
