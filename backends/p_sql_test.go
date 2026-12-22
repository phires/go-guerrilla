package backends

import (
	"database/sql"
	"flag"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/phires/go-guerrilla/log"
	"github.com/phires/go-guerrilla/mail"

	_ "github.com/go-sql-driver/mysql"
)

var (
	mailTableFlag = flag.String("mail-table", "test", "Table to use for testing the SQL backend")
	sqlDSNFlag    = flag.String("sql-dsn", "", "DSN to use for testing the SQL backend")
	sqlDriverFlag = flag.String("sql-driver", "mysql", "Driver to use for testing the SQL backend")
)

func TestSQL(t *testing.T) {
	if *sqlDSNFlag == "" {
		t.Skip("requires -sql-dsn to run")
	}

	logger, err := log.GetLogger(log.OutputOff.String(), log.DebugLevel.String())
	if err != nil {
		t.Fatal("get logger:", err)
	}

	cfg := BackendConfig{
		"save_process":      "sql",
		"mail_table":        *mailTableFlag,
		"primary_mail_host": "example.com",
		"sql_driver":        *sqlDriverFlag,
		"sql_dsn":           *sqlDSNFlag,
	}
	backend, err := New(cfg, logger)
	if err != nil {
		t.Fatal("new backend:", err)
	}
	if err := backend.Start(); err != nil {
		t.Fatal("start backend: ", err)
	}

	hash := strconv.FormatInt(time.Now().UnixNano(), 10)
	envelope := &mail.Envelope{
		RcptTo: []mail.Address{{User: "user", Host: "example.com"}},
		Hashes: []string{hash},
	}

	// The SQL processor is expected to use the hash to queue the mail.
	result := backend.Process(envelope, TaskSaveMail)
	if !strings.Contains(result.String(), hash) {
		t.Errorf("expected message to be queued with hash, got %q", result)
	}

	// Ensure that a record actually exists.
	results, err := findRows(hash)
	if err != nil {
		t.Fatal("find rows: ", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected one row, got %d", len(results))
	}
}

func findRows(hash string) ([]string, error) {
	db, err := sql.Open(*sqlDriverFlag, *sqlDSNFlag)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = db.Close()
	}()

	stmt := fmt.Sprintf(`SELECT hash FROM %s WHERE hash = ?`, *mailTableFlag)
	rows, err := db.Query(stmt, hash)
	if err != nil {
		return nil, err
	}

	var results []string
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	return results, nil
}

// A query that fails is our trouble, not the message's: the sender has to be
// told to try again. It used to get "554 Error: could not save email", a
// permanent failure, so every hiccup of the database bounced mail.
func TestSQLErrorIsTransient(t *testing.T) {
	fakeSQLReset()
	defer fakeSQLReset()
	logger, _ := log.GetLogger(log.OutputOff.String(), log.InfoLevel.String())
	g, err := New(BackendConfig{
		"save_process":      "Hasher|Sql",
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
	newEnvelope := func() *mail.Envelope {
		e := mail.NewEnvelope("127.0.0.1", 1)
		e.MailFrom = mail.Address{User: "sender", Host: "example.org"}
		e.PushRcpt(mail.Address{User: "test", Host: "example.com"})
		e.Data.WriteString("Subject: test\n\nbody\n")
		return e
	}

	fakeSQLFail(true)
	if res := g.Process(newEnvelope(), TaskSaveMail).String(); res != "451 4.3.0 Error: could not save email" {
		t.Errorf("expected a transient failure while the database is away, got %q", res)
	}
	fakeSQLFail(false)
	if res := g.Process(newEnvelope(), TaskSaveMail); res.Code() != 250 {
		t.Errorf("expected the next email to be saved, got %q", res)
	}
	if n := len(fakeSQLExecs()); n != 1 {
		t.Errorf("expected 1 insert, got %d", n)
	}
}
