package backends

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/phires/go-guerrilla/log"
	"github.com/phires/go-guerrilla/mail"
)

func TestCompressedData(t *testing.T) {
	var b bytes.Buffer
	var out bytes.Buffer
	str := "Hello Hello Hello Hello Hello Hello Hello!"
	sbj := "Subject:hello\r\n"
	b.WriteString(str)
	cd := newCompressedData()
	cd.set([]byte(sbj), &b)

	// compress
	if _, err := fmt.Fprint(&out, cd); err != nil {
		t.Error(err)
	}

	// decompress
	var result bytes.Buffer
	zReader, _ := zlib.NewReader(bytes.NewReader(out.Bytes()))
	if _, err := io.Copy(&result, zReader); err != nil {
		t.Error(err)
	}
	expect := sbj + str
	if delta := strings.Compare(expect, result.String()); delta != 0 {
		t.Error(delta, "compression did match, expected", expect, "but got", result.String())
	}

}

// The query batchers are taken in turn. The index must always be usable: the
// random draw that this replaces could come out negative.
func TestNextFeeder(t *testing.T) {
	var counter atomic.Uint64
	for _, n := range []int{1, 2, 3} {
		counter.Store(0)
		for i := 0; i < 3*n; i++ {
			index, ok := nextFeeder(&counter, n)
			if !ok {
				t.Fatalf("nextFeeder(%d) found no feeder", n)
			}
			if want := i % n; index != want {
				t.Errorf("nextFeeder(%d), call %d: got index %d, expected %d", n, i, index, want)
			}
		}
	}
	// the counter wraps around without leaving the range
	counter.Store(^uint64(0) - 1)
	for i := 0; i < 4; i++ {
		if index, ok := nextFeeder(&counter, 3); !ok || index < 0 || index > 2 {
			t.Errorf("index %d (ok=%v) out of range around the wrap", index, ok)
		}
	}
	// no batcher is running, e.g. the processor was never initialized
	if _, ok := nextFeeder(&counter, 0); ok {
		t.Error("nextFeeder(0) must not hand out an index")
	}
}

// TestGuerrillaRedisDBSavesMail runs mail through the whole GuerrillaRedisDB
// processor. It used to fail every single message: the hand-off to the query
// batcher drew its index with binary.Read into an int, which always errors, and
// panicked on that error - the client got a 5xx and the mail was dropped.
func TestGuerrillaRedisDBSavesMail(t *testing.T) {
	fakeSQLReset()
	l, _ := log.GetLogger(log.OutputOff.String(), "info")
	g, err := New(BackendConfig{
		"save_process":         "GuerrillaRedisDB",
		"save_workers_size":    1,
		"mail_table":           "new_mail",
		"sql_driver":           fakeSQLDriverName,
		"sql_dsn":              "fake",
		"redis_interface":      "127.0.0.1:6379", // dialed with the mock RedisDialer
		"redis_expire_seconds": 7200,
		"primary_mail_host":    "example.com",
	}, l)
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

	// a full batch, so that the batcher inserts right away instead of waiting for
	// its timer
	for i := 0; i < GuerrillaDBAndRedisBatchMax; i++ {
		e := mail.NewEnvelope("192.0.2.1", uint64(i+1))
		e.MailFrom = mail.Address{User: "sender", Host: "example.org"}
		e.PushRcpt(mail.Address{User: fmt.Sprintf("user%d", i), Host: "example.com"})
		e.Data.WriteString("Subject: test\n\nbody\n")
		res := g.Process(e, TaskSaveMail)
		if res.Code() != 250 {
			t.Fatalf("message %d was not saved, the processor said: %s", i+1, res)
		}
	}

	// the batcher runs in its own goroutine, give it a moment to insert
	var execs []fakeSQLExec
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if execs = fakeSQLExecs(); len(execs) > 0 {
			break
		}
	}
	if len(execs) != 1 {
		t.Fatalf("expected the batch to arrive in 1 insert, got %d", len(execs))
	}
	if !strings.HasPrefix(execs[0].query, "INSERT INTO new_mail ") {
		t.Error("unexpected query:", execs[0].query)
	}
	// 10 values per row, see the VALUES list in prepareInsertQuery
	if want := GuerrillaDBAndRedisBatchMax * 10; len(execs[0].args) != want {
		t.Fatalf("expected %d values in the batch, got %d", want, len(execs[0].args))
	}
	if to, ok := execs[0].args[0].(string); !ok || to != "user0@example.com" {
		t.Errorf("expected the first row to be for user0@example.com, got %v", execs[0].args[0])
	}

	stopped = true
	if err := g.Shutdown(); err != nil {
		t.Error("backend did not shutdown because:", err)
	}
}

// A database that cannot prepare the insert statement right now - it restarted,
// it could not be reached - is a reason to try again, not to exit. The error
// used to be logged with Fatalf, which ended the daemon and every session in it.
func TestGuerrillaRedisDBSurvivesAFailingPrepare(t *testing.T) {
	fakeSQLReset()
	defer fakeSQLReset()
	fakeSQLFailPrepare(true)
	l, _ := log.GetLogger(log.OutputOff.String(), "info")
	g, err := New(BackendConfig{
		"save_process":         "GuerrillaRedisDB",
		"save_workers_size":    1,
		"mail_table":           "new_mail",
		"sql_driver":           fakeSQLDriverName,
		"sql_dsn":              "fake",
		"redis_interface":      "127.0.0.1:6379",
		"redis_expire_seconds": 7200,
		"primary_mail_host":    "example.com",
	}, l)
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

	// the query batcher prepares its statement when it starts, which fails
	for deadline := time.Now().Add(3 * time.Second); fakeSQLFailedPrepares() == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the query batcher never tried to prepare its statement")
		}
	}
	// ... and we are still here. Once the database is back, mail is saved.
	fakeSQLFailPrepare(false)
	for i := 0; i < GuerrillaDBAndRedisBatchMax; i++ {
		e := mail.NewEnvelope("192.0.2.1", uint64(i+1))
		e.MailFrom = mail.Address{User: "sender", Host: "example.org"}
		e.PushRcpt(mail.Address{User: fmt.Sprintf("user%d", i), Host: "example.com"})
		e.Data.WriteString("Subject: test\n\nbody\n")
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
		t.Fatalf("expected the batch to arrive in 1 insert once the database was back, got %d", len(execs))
	}
	stopped = true
	if err := g.Shutdown(); err != nil {
		t.Error("backend did not shutdown because:", err)
	}
}
