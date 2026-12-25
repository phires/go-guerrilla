package guerrilla

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/phires/go-guerrilla/backends"
	"github.com/phires/go-guerrilla/log"
	"github.com/phires/go-guerrilla/mail"
	"github.com/phires/go-guerrilla/mail/rfc5321"
	"github.com/phires/go-guerrilla/response"
)

// initialConnDeadline is the deadline a connection starts out with, so that no
// read and no TLS handshake can ever run without one. handleClient replaces it
// with the server's configured timeout as soon as it takes the client over, this
// is only the safety net for the window in between.
const initialConnDeadline = 30 * time.Second

// ClientState indicates which part of the SMTP transaction a given client is in.
type ClientState int

const (
	// The client has connected
	ClientConnected = iota
	// We're awaiting a PROXY header from the client
	ClientProxy
	// The client is awaiting our first response
	ClientGreeting
	// We have responded to the client's connection and are awaiting a command
	ClientCmd
	// We have received the sender and recipient information
	ClientData
	// We have agreed with the client to secure the connection over TLS
	ClientStartTLS
	// Server will shutdown, client to shutdown on next command turn
	ClientShutdown
)

type client struct {
	*mail.Envelope
	ID          uint64
	ConnectedAt time.Time

	// KilledAt mirrors the kill timestamp for callers that read it directly.
	// It's only ever written while holding killedGuard.
	//
	// Deprecated: reading this field is not goroutine safe, a time.Time is three
	// words wide and the pool's goroutine may be writing it. Use isAlive().
	KilledAt time.Time
	// killedGuard guards writes to the deprecated KilledAt field
	killedGuard sync.Mutex
	// killedAt is the authoritative kill flag: the unix nano timestamp of when
	// the client was killed, or 0 while it's still alive. The pool's goroutine
	// kills clients while the connection's own goroutine reads the flag on every
	// turn, so it's accessed atomically.
	killedAt atomic.Int64

	// Number of errors encountered during session with this client
	errors int
	// failures counts the commands that were refused, with a 4xx or 5xx reply,
	// since the session began or last delivered a message. See MaxErrors.
	failures int
	// junk counts the commands that do nothing for a mail transaction, since the
	// session began or last delivered a message. See MaxJunkCommands.
	junk int
	// replyClass is the first digit of the reply that sendResponse buffered last
	replyClass   byte
	state        ClientState
	bdat         bdatState
	bdatBytes    int64
	stream       *backends.Observation
	messagesSent int
	// xclientReceived is set once the session has seen an XCLIENT command; only one is honoured
	xclientReceived bool
	// Response to be written to the client (for debugging)
	response bytes.Buffer
	bufErr   error
	conn     net.Conn
	bufin    *smtpBufferedReader
	bufout   *bufio.Writer
	//lint:ignore U1000 unused
	ar *adjustableLimitedReader
	// guards access to conn
	connGuard sync.Mutex
	log       log.Logger
	parser    rfc5321.Parser
}

// NewClient allocates a new client.
func NewClient(conn net.Conn, clientID uint64, logger log.Logger, envelope *mail.Pool) *client {
	c := &client{
		conn: conn,
		// Envelope will be borrowed from the envelope pool
		// the envelope could be 'detached' from the client later when processing
		Envelope:    envelope.Borrow(getRemoteAddr(conn), clientID),
		ConnectedAt: time.Now(),
		bufin:       newSMTPBufferedReader(conn),
		bufout:      bufio.NewWriter(conn),
		ID:          clientID,
		log:         logger,
	}

	if err := conn.SetDeadline(time.Now().Add(initialConnDeadline)); err != nil {
		c.log.WithError(err).Warn("could not set the initial deadline on the connection")
	}
	return c
}

// sendResponse adds a response to be written on the next turn
// the response gets buffered
func (c *client) sendResponse(r ...interface{}) {
	c.bufout.Reset(c.conn)
	if c.log.IsDebug() {
		// an additional buffer so that we can log the response in debug mode only
		c.response.Reset()
	}
	var out string
	if c.bufErr != nil {
		c.bufErr = nil
	}
	c.replyClass = 0
	for _, item := range r {
		switch v := item.(type) {
		case error:
			out = v.Error()
		case fmt.Stringer:
			out = v.String()
		case string:
			out = v
		}
		if c.replyClass == 0 && len(out) > 0 {
			c.replyClass = out[0]
		}
		if _, c.bufErr = c.bufout.WriteString(out); c.bufErr != nil {
			c.log.WithError(c.bufErr).Error("could not write to c.bufout")
		}
		if c.log.IsDebug() {
			c.response.WriteString(out)
		}
		if c.bufErr != nil {
			return
		}
	}
	_, c.bufErr = c.bufout.WriteString("\r\n")
	if c.log.IsDebug() {
		c.response.WriteString("\r\n")
	}
}

func (c *client) sendSizeExceeded(maxSize int64) {
	c.sendResponse(response.Canned.FailMessageSizeExceeded, " ", ErrMessageSizeExceeded.Error(),
		fmt.Sprintf(" (%d)", maxSize))
}

// appendResponse adds another reply behind the one that sendResponse has
// buffered, to be written with it
func (c *client) appendResponse(r fmt.Stringer) {
	out := r.String() + "\r\n"
	if _, err := c.bufout.WriteString(out); err != nil && c.bufErr == nil {
		c.bufErr = err
	}
	if c.log.IsDebug() {
		c.response.WriteString(out)
	}
}

// countJunk counts a command that does nothing for a mail transaction. Past
// MaxJunkCommands of them each one counts as a failure, which puts an end to the
// session when there are MaxErrors of those.
func (c *client) countJunk() {
	c.junk++
	if c.junk > MaxJunkCommands {
		c.failures++
	}
}

// countReply counts the reply that sendResponse buffered last if it refused the
// command, and reports whether the session has had as many failures as it gets
func (c *client) countReply() (tooMany bool) {
	if c.replyClass == '4' || c.replyClass == '5' {
		c.failures++
	}
	return c.failures >= MaxErrors
}

// messageWriter runs after SMTP framing. Only the first accepted chunk can
// open a stream, even if a backend reload occurs between BDAT commands.
func (c *client) messageWriter(b backends.Backend) io.Writer {
	if c.bdat == bdatIdle {
		if sb, ok := b.(backends.StreamingBackend); ok {
			c.stream = sb.OpenStream(c.Envelope)
		}
	}
	if c.stream != nil {
		if c.stream.Required() {
			return c.stream
		}
		return io.MultiWriter(&c.Data, c.stream)
	}
	return &c.Data
}

func (c *client) abortStream() {
	if c.stream != nil {
		c.stream.Abort()
		c.stream = nil
	}
}

// resetTransaction resets the SMTP transaction, ready for the next email (doesn't disconnect)
// A greeting, RSET, a TLS handshake or a completed message ends the transaction.
func (c *client) resetTransaction() {
	c.abortStream()
	c.bdat = bdatIdle
	c.bdatBytes = 0
	c.Envelope.ResetTransaction()
}

// sessionState is what a session keeps of its envelope when it has to leave the
// envelope behind, see detachEnvelope
type sessionState struct {
	remoteIP   string
	helo       string
	tls        bool
	esmtp      bool
	binaryMIME bool
	mailFrom   mail.Address
	rcptTo     []mail.Address
}

// sessionState takes a snapshot of what the session keeps in its envelope. It
// has to be taken before the envelope is handed to the backend: once the backend
// timed out on it, a processor may still be reading and writing the envelope, so
// the session must not touch it again.
func (c *client) sessionState() sessionState {
	return sessionState{
		remoteIP:   c.RemoteIP,
		helo:       c.Helo,
		tls:        c.TLS,
		esmtp:      c.ESMTP,
		binaryMIME: c.BinaryMIME,
		mailFrom:   c.MailFrom,
		rcptTo:     c.RcptTo,
	}
}

// envelopeBusy reports whether the backend still holds on to the envelope. The
// gateway locks the envelope when it gives up waiting for a worker, and unlocks
// it once that worker is done with it.
func (c *client) envelopeBusy() bool {
	if c.Envelope.TryLock() {
		c.Envelope.Unlock()
		return false
	}
	return true
}

// detachEnvelope gives the session a new envelope, set up from state, and leaves
// the old one to the backend that is still working on it.
//
// The session used to wait for the backend instead: resetTransaction blocks until
// the envelope is unlocked. That held the reply back which says that the backend
// timed out, and with it the session, its goroutine and its slot in the pool, for
// as long as the processor took - forever, if it never returned.
//
// The new envelope does not come from the pool. The old one keeps counting as
// the borrowed one until the server returns the new one in its place, so the
// pool's accounting stays as it is, and the old one is garbage once the backend
// lets go of it.
func (c *client) detachEnvelope(state sessionState) {
	e := mail.NewEnvelope(state.remoteIP, c.ID)
	e.Helo = state.helo
	e.TLS = state.tls
	e.ESMTP = state.esmtp
	e.BinaryMIME = state.binaryMIME
	e.MailFrom = state.mailFrom
	// a copy: the backing array of the old slice still belongs to the old envelope
	e.RcptTo = append([]mail.Address{}, state.rcptTo...)
	c.Envelope = e
}

// isInTransaction returns true if the connection is inside a transaction.
// A transaction starts after a MAIL command gets issued by the client, which
// includes MAIL FROM:<> - the null sender has no user, but it is marked as
// NullPath. Call resetTransaction to end the transaction
func (c *client) isInTransaction() bool {
	if len(c.MailFrom.User) == 0 && !c.MailFrom.NullPath {
		return false
	}
	return true
}

// kill flags the connection to close on the next turn, goroutine safe
func (c *client) kill() {
	now := time.Now()
	c.killedAt.Store(now.UnixNano())
	c.killedGuard.Lock()
	c.KilledAt = now // deprecated, kept in sync for API compatibility
	c.killedGuard.Unlock()
}

// isAlive returns true if the client is to close on the next turn, goroutine safe
func (c *client) isAlive() bool {
	return c.killedAt.Load() == 0
}

// setTimeout adjust the timeout on the connection, goroutine safe
func (c *client) setTimeout(t time.Duration) (err error) {
	defer c.connGuard.Unlock()
	c.connGuard.Lock()
	if c.conn != nil {
		err = c.conn.SetDeadline(time.Now().Add(t * time.Second))
	}
	return
}

// closeConn closes a client connection, , goroutine safe
func (c *client) closeConn() {
	defer c.connGuard.Unlock()
	c.connGuard.Lock()
	_ = c.conn.Close()
	c.conn = nil
}

// init is called after the client is borrowed from the pool, to get it ready for the connection
func (c *client) init(conn net.Conn, clientID uint64, ep *mail.Pool) {
	c.conn = conn
	if err := conn.SetDeadline(time.Now().Add(initialConnDeadline)); err != nil {
		c.log.WithError(err).Warn("could not set the initial deadline on the connection")
	}
	// reset our reader & writer
	c.bufout.Reset(conn)
	c.bufin.Reset(conn)
	// reset session data
	c.state = 0
	c.bdat = bdatIdle
	c.bdatBytes = 0
	c.killedAt.Store(0)
	c.killedGuard.Lock()
	c.KilledAt = time.Time{} // deprecated, kept in sync for API compatibility
	c.killedGuard.Unlock()
	c.ConnectedAt = time.Now()
	c.ID = clientID
	c.errors = 0
	c.failures = 0
	c.junk = 0
	c.replyClass = 0
	c.xclientReceived = false
	// borrow an envelope from the envelope pool
	c.Envelope = ep.Borrow(getRemoteAddr(conn), clientID)
}

// getID returns the client's unique ID
func (c *client) getID() uint64 {
	return c.ID
}

// UpgradeToTLS upgrades a client connection to TLS
func (c *client) upgradeToTLS(tlsConfig *tls.Config) error {
	// The pool's goroutine reads c.conn under connGuard (setTimeout, closeConn),
	// so both the read and the swap below have to hold it. The handshake itself
	// must not: it's a blocking network operation, and holding the lock across it
	// would stop the pool from lowering our timeout during a shutdown.
	c.connGuard.Lock()
	conn := c.conn
	c.connGuard.Unlock()
	if conn == nil {
		return errors.New("cannot upgrade a closed connection to TLS")
	}
	// wrap the connection in a new TLS server side connection
	tlsConn := tls.Server(conn, tlsConfig)
	// Call handshake here to get any handshake error before reading starts
	if err := tlsConn.Handshake(); err != nil {
		return err
	}
	if c.log.IsDebug() {
		state := tlsConn.ConnectionState()
		c.log.Debugf("Client %d negotiated %s, key exchange=%v, cipher=%s",
			c.ID, tls.VersionName(state.Version), state.CurveID, tls.CipherSuiteName(state.CipherSuite))
	}
	c.connGuard.Lock()
	c.conn = tlsConn
	c.connGuard.Unlock()
	c.bufout.Reset(tlsConn)
	c.bufin.Reset(tlsConn)
	c.TLS = true
	return nil
}

func getRemoteAddr(conn net.Conn) string {
	if addr, ok := conn.RemoteAddr().(*net.TCPAddr); ok {
		// we just want the IP (not the port)
		return addr.IP.String()
	} else {
		return conn.RemoteAddr().Network()
	}
}

type pathParser func([]byte) error

func (c *client) parsePath(in []byte, p pathParser) (mail.Address, error) {
	address := mail.Address{}
	var err error
	if err = p(in); err == rfc5321.ErrPathTooLong {
		return address, errors.New(response.Canned.FailPathTooLong.String())
	} else if err != nil {
		return address, errors.New(response.Canned.FailInvalidAddress.String())
	} else if c.parser.NullPath {
		// A bounce has an empty from address. It still is a sender: NullPath is what
		// tells "MAIL FROM:<> was received" apart from "no MAIL command yet".
		address = mail.Address{NullPath: true, PathParams: c.parser.PathParams}
	} else if len(c.parser.LocalPart) > rfc5321.LimitLocalPart {
		err = errors.New(response.Canned.FailLocalPartTooLong.String())
	} else if len(c.parser.Domain) > rfc5321.LimitDomain {
		err = errors.New(response.Canned.FailDomainTooLong.String())
	} else {
		address = mail.Address{
			User:       c.parser.LocalPart,
			Host:       c.parser.Domain,
			ADL:        c.parser.ADL,
			PathParams: c.parser.PathParams,
			NullPath:   c.parser.NullPath,
			Quoted:     c.parser.LocalPartQuotes,
			IP:         c.parser.IP,
		}
	}
	return address, err
}

// rcptTo parses the recipient address
// currently unused
/*
func (s *server) rcptTo() (address mail.Address, err error) {
	return address, err
}
*/
