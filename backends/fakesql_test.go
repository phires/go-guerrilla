package backends

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
)

// A minimal database/sql driver for the tests. It accepts every statement and
// records what was executed, so that the SQL processors can be exercised without
// a database server. Use the driver name fakeSQLDriverName in a backend config.
const fakeSQLDriverName = "guerrilla_fake_sql"

// fakeSQLExec is one statement that the fake driver was asked to execute
type fakeSQLExec struct {
	query string
	args  []driver.Value
}

var fakeSQL struct {
	sync.Mutex
	execs []fakeSQLExec
	// failExec makes every statement fail, like a database that went away
	failExec bool
	// failPrepare makes preparing an INSERT fail, failedPrepares counts how often
	failPrepare    bool
	failedPrepares int
}

func init() {
	sql.Register(fakeSQLDriverName, fakeSQLDriver{})
}

// fakeSQLExecs returns the statements executed since the last fakeSQLReset
func fakeSQLExecs() []fakeSQLExec {
	fakeSQL.Lock()
	defer fakeSQL.Unlock()
	return append([]fakeSQLExec(nil), fakeSQL.execs...)
}

func fakeSQLReset() {
	fakeSQL.Lock()
	defer fakeSQL.Unlock()
	fakeSQL.execs = nil
	fakeSQL.failExec = false
	fakeSQL.failPrepare = false
	fakeSQL.failedPrepares = 0
}

// fakeSQLFailPrepare makes preparing INSERT statements fail, or work again
func fakeSQLFailPrepare(fail bool) {
	fakeSQL.Lock()
	defer fakeSQL.Unlock()
	fakeSQL.failPrepare = fail
}

// fakeSQLFailedPrepares returns how many INSERT statements could not be prepared
func fakeSQLFailedPrepares() int {
	fakeSQL.Lock()
	defer fakeSQL.Unlock()
	return fakeSQL.failedPrepares
}

// fakeSQLFail makes the statements that follow fail, or succeed again
func fakeSQLFail(fail bool) {
	fakeSQL.Lock()
	defer fakeSQL.Unlock()
	fakeSQL.failExec = fail
}

type fakeSQLDriver struct{}

func (fakeSQLDriver) Open(string) (driver.Conn, error) { return fakeSQLConn{}, nil }

type fakeSQLConn struct{}

func (fakeSQLConn) Prepare(query string) (driver.Stmt, error) {
	fakeSQL.Lock()
	defer fakeSQL.Unlock()
	if fakeSQL.failPrepare && strings.HasPrefix(query, "INSERT") {
		fakeSQL.failedPrepares++
		return nil, errors.New("the database has gone away")
	}
	return fakeSQLStmt{query}, nil
}
func (fakeSQLConn) Close() error              { return nil }
func (fakeSQLConn) Begin() (driver.Tx, error) { return fakeSQLTx{}, nil }

type fakeSQLTx struct{}

func (fakeSQLTx) Commit() error   { return nil }
func (fakeSQLTx) Rollback() error { return nil }

type fakeSQLStmt struct{ query string }

func (fakeSQLStmt) Close() error { return nil }

// NumInput returns -1: the driver doesn't know, database/sql won't check
func (fakeSQLStmt) NumInput() int { return -1 }

func (s fakeSQLStmt) Exec(args []driver.Value) (driver.Result, error) {
	fakeSQL.Lock()
	defer fakeSQL.Unlock()
	if fakeSQL.failExec {
		return nil, errors.New("the database has gone away")
	}
	fakeSQL.execs = append(fakeSQL.execs, fakeSQLExec{s.query, append([]driver.Value(nil), args...)})
	return driver.RowsAffected(1), nil
}

func (fakeSQLStmt) Query([]driver.Value) (driver.Rows, error) { return &fakeSQLRows{}, nil }

// fakeSQLRows is a result of a single row with a single column
type fakeSQLRows struct{ done bool }

func (*fakeSQLRows) Columns() []string { return []string{"mail_id"} }
func (*fakeSQLRows) Close() error      { return nil }
func (r *fakeSQLRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = int64(1)
	return nil
}
