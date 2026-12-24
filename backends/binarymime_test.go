package backends

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/phires/go-guerrilla/log"
	"github.com/phires/go-guerrilla/mail"
)

func binaryMailData() string {
	var data strings.Builder
	data.WriteString("Subject: binary\r\nContent-Type: application/octet-stream\r\n" +
		"Content-Transfer-Encoding: binary\r\n\r\n")
	for i := 0; i < 256; i++ {
		data.WriteByte(byte(i))
	}
	data.WriteString("\r\n.\r\n\xff\x00")
	return data.String()
}

func saveBinaryTestMail(t *testing.T, raw string, cfg BackendConfig) *mail.Envelope {
	t.Helper()
	cfg["save_workers_size"] = 1
	cfg["primary_mail_host"] = "example.com"
	cfg["redis_interface"] = "127.0.0.1:6379"
	cfg["redis_expire_seconds"] = 7200
	logger, _ := log.GetLogger(log.OutputOff.String(), log.InfoLevel.String())
	g, err := New(cfg, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Shutdown() })
	e := mail.NewEnvelope("192.0.2.1", 1)
	e.ESMTP, e.BinaryMIME = true, true
	e.MailFrom = mail.Address{User: "from", Host: "example.net"}
	e.PushRcpt(mail.Address{User: "to", Host: "example.com"})
	e.Data.WriteString(raw)
	if res := g.Process(e, TaskSaveMail); res.Code() != 250 {
		t.Fatalf("save failed: %s", res)
	}
	return e
}

// Run against a disposable MySQL table prepared with schema/mysql. Unlike
// the fake driver this checks for truncation and character set conversion.
func TestMySQLBinaryMIME(t *testing.T) {
	if *sqlDriverFlag != "mysql" || *sqlDSNFlag == "" {
		t.Skip("requires a MySQL test database via -sql-dsn and -mail-table")
	}
	db, err := sql.Open("mysql", *sqlDSNFlag)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Exceed the capacity of an ordinary MySQL BLOB.
	raw := binaryMailData() + strings.Repeat("\x00\xff", 1<<15)
	for _, tc := range []struct{ chain, body string }{
		{"HeadersParser|Hasher|Header|Sql", ""},
		{"HeadersParser|Hasher|Header|Compressor|Sql", "gzip"},
		{"GuerrillaRedisDB", "gzencode"},
	} {
		t.Run(tc.chain, func(t *testing.T) {
			usePrintingRedis(t, true) // force the SQL fallback without contacting Redis
			e := saveBinaryTestMail(t, raw, BackendConfig{
				"save_process": tc.chain,
				"mail_table":   *mailTableFlag,
				"sql_driver":   "mysql",
				"sql_dsn":      *sqlDSNFlag,
			})
			var body, stored string
			// GuerrillaRedisDB writes a batch asynchronously.
			deadline := time.Now().Add(2 * GuerrillaDBAndRedisBatchTimeout)
			for {
				err := db.QueryRow("SELECT body, mail FROM "+*mailTableFlag+" WHERE hash = ?", e.QueuedId).Scan(&body, &stored)
				if err == sql.ErrNoRows && tc.chain == "GuerrillaRedisDB" && time.Now().Before(deadline) {
					time.Sleep(50 * time.Millisecond)
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				break
			}
			if body != tc.body {
				t.Fatalf("body = %q, want %q", body, tc.body)
			}
			if body != "" {
				stored = inflate(t, stored)
			}
			if !strings.HasPrefix(stored, "Delivered-To: ") || !strings.HasSuffix(stored, raw) {
				t.Fatal("MySQL round trip changed the delivery header or message bytes")
			}
		})
	}
}

func TestBinaryMIMEStorage(t *testing.T) {
	for _, chain := range []string{"Sql", "Compressor|Sql", "Redis", "Compressor|Redis"} {
		t.Run(chain, func(t *testing.T) {
			fakeSQLReset()
			t.Cleanup(fakeSQLReset)
			printed := usePrintingRedis(t, false)
			raw := binaryMailData()
			e := saveBinaryTestMail(t, raw, BackendConfig{
				"save_process": "HeadersParser|Hasher|Header|" + chain,
				"mail_table":   "new_mail",
				"sql_driver":   fakeSQLDriverName,
				"sql_dsn":      "fake",
			})
			if e.Subject != "binary" || e.Data.String() != raw || !e.BinaryMIME {
				t.Fatal("processor changed the message data or lost its headers or mode")
			}
			if e.DeliveryHeader == "" || strings.Contains(strings.ReplaceAll(e.DeliveryHeader, "\r\n", ""), "\n") {
				t.Fatal("expected CRLF delivery headers")
			}
			var stored string
			if strings.HasSuffix(chain, "Sql") {
				execs := fakeSQLExecs()
				if len(execs) != 1 {
					t.Fatalf("got %d inserts, want 1", len(execs))
				}
				b, ok := execs[0].args[4].([]byte)
				if !ok {
					t.Fatalf("wanted a binary mail parameter, got %T", execs[0].args[4])
				}
				stored = string(b)
			} else {
				writes := printed()
				if len(writes) != 1 {
					t.Fatalf("got %d Redis writes, want 1", len(writes))
				}
				stored = writes[0]
			}
			if strings.HasPrefix(chain, "Compressor|") {
				stored = inflate(t, stored)
			}
			if stored != e.DeliveryHeader+raw {
				t.Error("stored message differs from the original bytes with delivery headers")
			}
		})
	}
}

// The signed test fixture has different content. Binary transport must
// neither bypass the configured DKIM policy nor mutate the input on failure.
func TestBinaryMIMEDKIM(t *testing.T) {
	logger, _ := log.GetLogger(log.OutputOff.String(), log.InfoLevel.String())
	g, err := New(BackendConfig{"save_process": "HeadersParser|DKIM", "save_workers_size": 1}, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Shutdown() })
	e := mail.NewEnvelope("192.0.2.1", 1)
	e.BinaryMIME = true
	raw := strings.ReplaceAll(verifiedMailString, "\n", "\r\n") + binaryMailData()
	e.Data.WriteString(raw)
	if res := g.Process(e, TaskTest); res.Code() != 556 || e.Header.Get(DKIMSignatureHeaderFieldName) == "" {
		t.Fatalf("expected DKIM to reject the changed body, got %s", res)
	}
	if e.Data.String() != raw {
		t.Error("DKIM changed the input bytes")
	}
}
