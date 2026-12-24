package guerrilla

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/phires/go-guerrilla/backends"
	"github.com/phires/go-guerrilla/log"
	"github.com/phires/go-guerrilla/mail"
	"github.com/phires/go-guerrilla/mail/rfc5321"
	"github.com/phires/go-guerrilla/response"
)

const (
	CommandVerbMaxLength = 16
	CommandLineMaxLength = 1024
	// Number of allowed unrecognized commands before we terminate the connection
	MaxUnrecognizedCommands = 5
	// MaxErrors is the number of commands that a client may have refused - answered
	// with a 4xx or 5xx reply - without delivering a message in between. The
	// session is ended with a 421 when it gets there. A client that only produces
	// errors is not here to deliver mail, but it holds one of the MaxClients
	// connections for as long as we let it, and each of its errors goes to the log.
	// The number is the default of Postfix's smtpd_hard_error_limit.
	MaxErrors = 20
	// MaxJunkCommands is the number of commands that do nothing for a mail
	// transaction - HELO, EHLO, HELP, NOOP, RSET, VRFY - that a client may send
	// without delivering a message in between. Each one after that counts as an
	// error, see MaxErrors: a NOOP ahead of every timeout would otherwise keep a
	// connection for good. The number is the default of Postfix's
	// smtpd_junk_command_limit.
	MaxJunkCommands = 100
)

// refuseWriteTimeout is how long telling a client that it was refused may take
const refuseWriteTimeout = time.Second

const (
	// server has just been created
	ServerStateNew = iota
	// Server has just been stopped
	ServerStateStopped
	// Server has been started and is running
	ServerStateRunning
	// Server could not start due to an error
	ServerStateStartError
)

// Server listens for SMTP clients on the port specified in its config
type server struct {
	configStore     atomic.Value // stores guerrilla.ServerConfig
	tlsConfigStore  atomic.Value
	timeout         atomic.Value // stores time.Duration
	listenInterface string
	clientPool      *Pool
	//lint:ignore U1000 unused
	wg sync.WaitGroup // for waiting to shutdown
	// listener is written by the server's own goroutine and read by the daemon,
	// listenerGuard guards access to it
	listener      net.Listener
	listenerGuard sync.Mutex
	// listen opens the listener in Start, nil stands for net.Listen. The tests
	// set it to get a listener of their own between the server and the network.
	listen func(network, address string) (net.Listener, error)
	// shutdownGuard serializes Shutdown calls, so that a second one can't wait for
	// a closedListener signal that the first one already consumed
	shutdownGuard  sync.Mutex
	closedListener chan bool
	hosts          allowedHosts // stores map[string]bool for faster lookup
	// state stores one of the ServerState* constants. Read and written from
	// multiple goroutines, so only touch it via setState / getState
	state atomic.Int32
	// If log changed after a config reload, newLogStore stores the value here until it's safe to change it
	logStore     atomic.Value
	mainlogStore atomic.Value
	backendStore atomic.Value
	envelopePool *mail.Pool
}

// acceptBackoff paces the retries of an Accept that fails: 5ms after the first
// failure, twice as long after each further one, up to a second. The same
// schedule that net/http uses.
//
// Accept fails without delay for as long as its cause lasts. The usual cause is
// that the process is out of file descriptors, which lasts until a client goes
// away. Retrying at once turns that into a busy loop that writes a log line per
// round.
type acceptBackoff struct {
	delay time.Duration
}

const (
	acceptBackoffMin = 5 * time.Millisecond
	acceptBackoffMax = time.Second
)

// next returns how long to wait before the next attempt
func (b *acceptBackoff) next() time.Duration {
	if b.delay == 0 {
		b.delay = acceptBackoffMin
	} else {
		b.delay *= 2
	}
	if b.delay > acceptBackoffMax {
		b.delay = acceptBackoffMax
	}
	return b.delay
}

// reset starts the schedule over, to be called when an Accept has succeeded
func (b *acceptBackoff) reset() {
	b.delay = 0
}

type allowedHosts struct {
	table      map[string]bool // host lookup table
	wildcards  []string        // host wildcard list (* is used as a wildcard)
	sync.Mutex                 // guard access to the map
}

type command []byte

var (
	cmdHELO     command = []byte("HELO")
	cmdEHLO     command = []byte("EHLO")
	cmdHELP     command = []byte("HELP")
	cmdXCLIENT  command = []byte("XCLIENT")
	cmdMAIL     command = []byte("MAIL FROM:")
	cmdRCPT     command = []byte("RCPT TO:")
	cmdRSET     command = []byte("RSET")
	cmdVRFY     command = []byte("VRFY")
	cmdNOOP     command = []byte("NOOP")
	cmdQUIT     command = []byte("QUIT")
	cmdDATA     command = []byte("DATA")
	cmdBDAT     command = []byte("BDAT")
	cmdSTARTTLS command = []byte("STARTTLS")
	// PROXY isn't part of the SMTP protocol; instead, it encapsulates the SMTP conversation.
	// The conversation is prefixed with a header that always starts with []byte("PROXY "),
	// so we can reuse the command logic.
	cmdPROXY command = []byte("PROXY ")
	// PROXY v2 binary format header. Not currently supported, but we can at least
	// detect it and emit a helpful error.
	cmdPROXY2 command = []byte("\x0D\x0A\x0D\x0A\x00\x0D\x0AQUIT\x0A")
)

func (c command) match(in []byte) bool {
	return bytes.Index(in, []byte(c)) == 0
}

// Creates and returns a new ready-to-run Server from a ServerConfig configuration
func newServer(sc *ServerConfig, b backends.Backend, mainlog log.Logger) (*server, error) {
	server := &server{
		clientPool:      NewPool(sc.MaxClients),
		closedListener:  make(chan bool, 1),
		listenInterface: sc.ListenInterface,
		envelopePool:    mail.NewPool(sc.MaxClients),
	}
	server.setState(ServerStateNew)
	server.mainlogStore.Store(mainlog)
	server.backendStore.Store(b)
	if sc.LogFile == "" {
		// none set, use the mainlog for the server log
		server.logStore.Store(mainlog)
		server.log().Info("server [" + sc.ListenInterface + "] did not configure a separate log file, so using the main log")
	} else {
		// set level to same level as mainlog level
		if l, logOpenError := log.GetLogger(sc.LogFile, server.mainlog().GetLevel()); logOpenError != nil {
			server.log().WithError(logOpenError).Errorf("Failed creating a logger for server [%s]", sc.ListenInterface)
			return server, logOpenError
		} else {
			server.logStore.Store(l)
		}
	}
	server.setConfig(sc)
	server.setTimeout(sc.Timeout)
	if err := server.configureTLS(); err != nil {
		return server, err
	}
	return server, nil
}

func (s *server) configureTLS() error {
	sConfig := s.configStore.Load().(ServerConfig)
	if sConfig.TLS.AlwaysOn || sConfig.TLS.StartTLSOn {
		cert, err := tls.LoadX509KeyPair(sConfig.TLS.PublicKeyFile, sConfig.TLS.PrivateKeyFile)
		if err != nil {
			return fmt.Errorf("error while loading the certificate: %s", err)
		}
		tlsConfig := &tls.Config{
			Certificates: []tls.Certificate{cert},
			ServerName:   sConfig.Hostname,
			MinVersion:   tls.VersionTLS10, // #nosec G402 -- we need to keep at least TLS1.0 for backward compatibility
		}
		// A name that we don't know is ignored, which leaves the server with other
		// settings than the config asks for: a misspelled minimum version leaves it
		// at TLS 1.0. Deprecated behaviour, kept so that existing configs keep
		// working. An upcoming version will refuse the config instead.
		unknown := func(option, name string) {
			s.log().Warnf("DEPRECATED: server [%s] has the unknown name %q in tls.%s, it is ignored. "+
				"An upcoming version will refuse to start with a name it does not know.",
				sConfig.ListenInterface, name, option)
		}
		if len(sConfig.TLS.Protocols) > 0 {
			if min, ok := TLSProtocols[sConfig.TLS.Protocols[0]]; ok {
				tlsConfig.MinVersion = min
			} else {
				unknown("protocols", sConfig.TLS.Protocols[0])
			}
		}
		if len(sConfig.TLS.Protocols) > 1 {
			if max, ok := TLSProtocols[sConfig.TLS.Protocols[1]]; ok {
				tlsConfig.MaxVersion = max
			} else {
				unknown("protocols", sConfig.TLS.Protocols[1])
			}
		}
		if len(sConfig.TLS.Ciphers) > 0 {
			for _, val := range sConfig.TLS.Ciphers {
				if c, ok := TLSCiphers[val]; ok {
					tlsConfig.CipherSuites = append(tlsConfig.CipherSuites, c)
				} else {
					unknown("ciphers", val)
				}
			}
		}
		if len(sConfig.TLS.Curves) > 0 {
			for _, val := range sConfig.TLS.Curves {
				if c, ok := TLSCurves[val]; ok {
					tlsConfig.CurvePreferences = append(tlsConfig.CurvePreferences, c)
				} else {
					unknown("curves", val)
				}
			}
		}
		clientAuth, clientCAs, warning, err := sConfig.TLS.clientAuth()
		if err != nil {
			return fmt.Errorf("error in the TLS client authentication config: %s", err)
		}
		if warning != "" {
			s.log().Warnf("server [%s]: %s", sConfig.ListenInterface, warning)
		}
		tlsConfig.ClientAuth = clientAuth
		// ClientCAs is what a server verifies the certificates of its clients
		// against. This used to be assigned to RootCAs, which is the client's side
		// of it - what a client verifies a server with - and has no effect on a
		// server: root_cas_file was ignored and client certificates were checked
		// against the system's root CAs.
		tlsConfig.ClientCAs = clientCAs
		// Deprecated TLS 1.3
		//tlsConfig.PreferServerCipherSuites = sConfig.TLS.PreferServerCipherSuites
		tlsConfig.Rand = rand.Reader
		s.tlsConfigStore.Store(tlsConfig)
	}
	return nil
}

// setState stores the server's state, goroutine safe.
// Takes one of the ServerState* constants.
func (s *server) setState(state int32) {
	s.state.Store(state)
}

// getState loads the server's state, goroutine safe.
// Returns one of the ServerState* constants.
func (s *server) getState() int32 {
	return s.state.Load()
}

// setListener stores the server's listener, goroutine safe
func (s *server) setListener(l net.Listener) {
	s.listenerGuard.Lock()
	defer s.listenerGuard.Unlock()
	s.listener = l
}

// getListener loads the server's listener, goroutine safe.
// Returns nil if the server isn't listening.
func (s *server) getListener() net.Listener {
	s.listenerGuard.Lock()
	defer s.listenerGuard.Unlock()
	return s.listener
}

// takeListener returns the server's listener and clears the field, goroutine
// safe. Returns nil if the listener was already taken, which is what makes
// Shutdown idempotent: only the caller that got the listener waits for the
// accept loop to report back.
func (s *server) takeListener() net.Listener {
	s.listenerGuard.Lock()
	defer s.listenerGuard.Unlock()
	l := s.listener
	s.listener = nil
	return l
}

// setBackend sets the backend to use for processing email envelopes
func (s *server) setBackend(b backends.Backend) {
	s.backendStore.Store(b)
}

// backend gets the backend used to process email envelopes
func (s *server) backend() backends.Backend {
	if b, ok := s.backendStore.Load().(backends.Backend); ok {
		return b
	}
	return nil
}

// Set the timeout for the server and all clients
func (s *server) setTimeout(seconds int) {
	duration := time.Duration(int64(seconds))
	s.clientPool.SetTimeout(duration)
	s.timeout.Store(duration)
}

// goroutine safe config store
func (s *server) setConfig(sc *ServerConfig) {
	s.configStore.Store(*sc)
	s.warnUnrestrictedProxy(sc)
}

// warnUnrestrictedProxy logs a deprecation warning when the server lets every
// peer replace its own address: XCLIENT or the PROXY header is enabled, but the
// list of peers that may use it is empty. That is only safe as long as nothing
// but the proxy can reach the server, which is not something we can check from
// in here.
//
// Deprecated behaviour: an empty list authorizing every peer is only kept so
// that existing configs keep working. An upcoming version will turn it around
// and treat an empty list as "no peer is authorized". When that happens, this
// warning becomes the place to refuse the config instead.
func (s *server) warnUnrestrictedProxy(sc *ServerConfig) {
	warn := func(option, list, what string) {
		s.log().Warnf("DEPRECATED: server [%s] has %s set without %s, so every peer that can connect may %s. "+
			"An upcoming version will treat an empty %s as \"no peer is authorized\". "+
			"List your proxies in %s now, or 0.0.0.0/0 and ::/0 to keep accepting every peer on purpose.",
			sc.ListenInterface, option, list, what, list, list)
	}
	if sc.XClientOn && len(sc.XClientAuthorizedHosts) == 0 {
		warn("xclient_on", "xclient_authorized_hosts", "replace its address and HELO with XCLIENT")
	}
	if sc.ProxyOn && len(sc.ProxyAuthorizedHosts) == 0 {
		warn("proxyon", "proxy_authorized_hosts", "replace its address with a PROXY header")
	}
}

// goroutine safe
func (s *server) isEnabled() bool {
	sc := s.configStore.Load().(ServerConfig)
	return sc.IsEnabled
}

// Set the allowed hosts for the server
func (s *server) setAllowedHosts(allowedHosts []string) {
	s.hosts.Lock()
	defer s.hosts.Unlock()
	s.hosts.table = make(map[string]bool, len(allowedHosts))
	s.hosts.wildcards = nil
	for _, h := range allowedHosts {
		if strings.Contains(h, "*") {
			s.hosts.wildcards = append(s.hosts.wildcards, strings.ToLower(h))
		} else if len(h) > 5 && h[0] == '[' && h[len(h)-1] == ']' {
			if ip := net.ParseIP(h[1 : len(h)-1]); ip != nil {
				// this will save the normalized ip, as ip.String always returns ipv6 in short form
				s.hosts.table["["+ip.String()+"]"] = true
			}
		} else {
			s.hosts.table[strings.ToLower(h)] = true
		}
	}
}

// Begin accepting SMTP clients. Will block unless there is an error or server.Shutdown() is called
//
// startWG is released as soon as the server is listening, so that the caller can
// carry on while Start keeps blocking in the accept loop.
//
// If the server cannot listen at all, Start returns the error *without* releasing
// startWG. The caller has to release it itself, after it has taken care of the
// error: otherwise whoever waits on startWG races ahead and may stop collecting
// startup errors before this one was even reported.
func (s *server) Start(startWG *sync.WaitGroup) error {
	var clientID uint64 = 0

	listen := s.listen
	if listen == nil {
		listen = net.Listen
	}
	listener, err := listen("tcp", s.listenInterface)
	s.setListener(listener)
	if err != nil {
		s.setState(ServerStateStartError)
		// deliberately not calling startWG.Done() here, see the doc comment
		return fmt.Errorf("[%s] Cannot listen on port: %s ", s.listenInterface, err.Error())
	}

	s.log().Infof("Listening on TCP %s", s.listenInterface)
	s.setState(ServerStateRunning)
	startWG.Done() // start successful, don't wait for me

	var backoff acceptBackoff
	// the connections that were refused since the last log line about them
	var refused int
	var refusedLogged time.Time
	for {
		s.log().Debugf("[%s] Waiting for a new client. Next Client ID: %d", s.listenInterface, clientID+1)
		conn, err := listener.Accept()
		clientID++
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				s.log().Infof("Server [%s] has stopped accepting new clients", s.listenInterface)
				// the listener has been closed, wait for clients to exit
				s.log().Infof("shutting down pool [%s]", s.listenInterface)
				s.clientPool.ShutdownState()
				s.clientPool.ShutdownWait()
				s.setState(ServerStateStopped)
				s.closedListener <- true
				return nil
			}
			// Every other error is taken to be one that passes - out of file
			// descriptors, a connection that was reset before we got to it - and
			// Accept is tried again, but not at once: see acceptBackoff. The pause
			// also keeps the log to a line a second at most while the error lasts.
			// A shutdown closes the listener, which the next Accept reports.
			delay := backoff.next()
			s.mainlog().WithError(err).Warnf("[%s] Error accepting client, retrying in %s", s.listenInterface, delay)
			time.Sleep(delay)
			continue
		}
		backoff.reset()
		// Never wait for a client here. This loop is the only thing that takes
		// connections off the listener: while it waits, nobody gets a greeting or a
		// refusal, and the clients that hold on to the pool decide for how long. A
		// connection that there is no room for is told so and closed.
		p, borrowErr := s.clientPool.TryBorrow(conn, clientID, s.log(), s.envelopePool)
		c, ok := p.(*client)
		if borrowErr == nil && !ok {
			borrowErr = fmt.Errorf("pool returned a %T, not a *client", p)
			s.clientPool.Return(p)
		}
		if borrowErr != nil {
			s.refuseClient(conn, borrowErr)
			// a log line a second at most, however many are turned away
			refused++
			if now := time.Now(); now.Sub(refusedLogged) >= time.Second {
				s.log().WithError(borrowErr).Infof("[%s] couldn't borrow a new client, refused %d connection(s)", s.listenInterface, refused)
				refused, refusedLogged = 0, now
			}
			continue
		}
		go s.serveClient(c)
	}
}

// serveClient runs the session of c and gives the client back to the pool when
// it is over.
//
// A panic in the session is recovered here. Nothing did that before, so a bug
// anywhere between the first byte from a client and the reply of a processor did
// not end one connection, it ended the process and with it every other session.
// The connection is closed by handleClient on its way out. The client goes back
// to the pool, it is set up again from scratch before it is used; the envelope
// does not, whatever state the session left it in.
func (s *server) serveClient(c *client) {
	defer func() {
		if r := recover(); r != nil {
			s.log().Errorf("[%s] recovered from a panic in the session of client id %d: %v\n%s",
				s.listenInterface, c.ID, r, debug.Stack())
			// a new one in its place keeps the pool's count right
			c.Envelope = mail.NewEnvelope("", c.ID)
		}
		s.envelopePool.Return(c.Envelope)
		s.clientPool.Return(c)
	}()
	s.handleClient(c)
}

// refuseClient closes a connection that no client could be borrowed for. If
// that is because all of them are busy, the connection is told so first: a 421
// in place of the greeting has the sender try again later.
func (s *server) refuseClient(conn net.Conn, reason error) {
	if errors.Is(reason, ErrPoolFull) {
		// On a server that does TLS from the first byte there is nothing that we
		// could say in plain text, the connection is just closed.
		if sc, ok := s.configStore.Load().(ServerConfig); ok && !sc.TLS.AlwaysOn {
			// A handful of bytes into the send buffer of a new connection: this does
			// not wait for the client. The deadline is for the case that it does.
			_ = conn.SetWriteDeadline(time.Now().Add(refuseWriteTimeout))
			_, _ = conn.Write([]byte(response.Canned.ErrorTooManyConnections.String() + "\r\n"))
		}
	}
	_ = conn.Close()
}

// Shutdown stops the server from accepting new clients and waits for the active
// ones to finish. Safe to call more than once, and safe to call on a server that
// was never started - EventConfigServerRemove does exactly that.
func (s *server) Shutdown() {
	s.shutdownGuard.Lock()
	defer s.shutdownGuard.Unlock()
	if l := s.takeListener(); l != nil {
		// Signal the pool before closing the listener: the accept loop may be
		// waiting in Borrow for a free client slot, and it would never get back to
		// Accept to notice that the listener is gone. ShutdownState releases it.
		s.clientPool.ShutdownState()
		// This will cause Start function to return, by causing an error on listener.Accept
		_ = l.Close()
		// wait for the listener to listener.Accept
		<-s.closedListener
		// At this point Start will exit and close down the pool
		return
	}
	// No listener: the server either never started, or it has already been shut
	// down and the accept loop has run the pool down for us.
	if s.getState() == ServerStateStopped {
		return
	}
	s.clientPool.ShutdownState()
	// listener already closed, wait for clients to exit
	s.clientPool.ShutdownWait()
	s.setState(ServerStateStopped)
}

func (s *server) GetActiveClientsCount() int {
	return s.clientPool.GetActiveClientsCount()
}

// Verifies that the host is a valid recipient.
// host checking turned off if there is a single entry and it's a dot.
func (s *server) allowsHost(host string) bool {
	s.hosts.Lock()
	defer s.hosts.Unlock()
	// if hosts contains a single dot, further processing is skipped
	if len(s.hosts.table) == 1 {
		if _, ok := s.hosts.table["."]; ok {
			return true
		}
	}
	if _, ok := s.hosts.table[strings.ToLower(host)]; ok {
		return true
	}
	// check the wildcards
	for _, w := range s.hosts.wildcards {
		if matched, err := filepath.Match(w, strings.ToLower(host)); matched && err == nil {
			return true
		}
	}
	return false
}

func (s *server) allowsIp(ip net.IP) bool {
	ipStr := ip.String()
	return s.allowsHost("[" + ipStr + "]")
}

// rcptErrorResponse picks the reply for a recipient that the backend did not
// accept.
//
// Not every error says something about the recipient. When the backend is not
// available, too busy, timed out or failed, we simply don't know - and must not
// answer "550 User unknown", which makes the sender bounce the mail and possibly
// strike a perfectly good address off its list. Those get a transient reply, the
// sender tries again. Everything else refuses the recipient for good, as before.
func rcptErrorResponse(err backends.RcptError) *response.Response {
	switch {
	case errors.Is(err, backends.StorageNotAvailable),
		errors.Is(err, backends.StorageTooBusy),
		errors.Is(err, backends.StorageTimeout),
		errors.Is(err, backends.StorageError):
		return response.Canned.ErrorRcptCmd
	case errors.Is(err, backends.QuotaExceeded):
		return response.Canned.ErrorMailboxFull
	}
	return response.Canned.FailRcptCmd
}

// parseIPOrPrefix parses a single IP address or a CIDR network into a prefix.
func parseIPOrPrefix(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		return netip.ParsePrefix(s)
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

// peerAuthorized reports whether peer, an IP address, is covered by authorized,
// the list of peers that may use XCLIENT or send a PROXY header. An empty list
// allows every peer; otherwise the peer must be covered by one of the listed
// addresses or networks. Entries that do not parse (Validate rejects them at
// config load) never match.
//
// Deprecated behaviour: the empty list allowing every peer is kept for
// compatibility and will be turned around in an upcoming version, see
// warnUnrestrictedProxy. To allow every peer on purpose, list 0.0.0.0/0 and ::/0.
func peerAuthorized(authorized []string, peer string) bool {
	if len(authorized) == 0 {
		return true
	}
	addr, err := netip.ParseAddr(peer)
	if err != nil {
		return false
	}
	addr = addr.Unmap().WithZone("")
	for _, h := range authorized {
		if prefix, err := parseIPOrPrefix(h); err == nil && prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// parseXClient parses the attribute list of an XCLIENT command (everything after the
// verb) and returns the client address and HELO name it carries, each empty when the
// attribute is absent or [UNAVAILABLE]/[TEMPUNAVAIL]. Attributes we do not use (NAME,
// PORT, PROTO, LOGIN, DESTADDR, DESTPORT) and tokens without a '=' are ignored. An
// error means nothing from the command may be applied.
func parseXClient(attrs []byte) (remoteIP string, helo string, err error) {
	for _, tok := range bytes.Split(attrs, []byte{' '}) {
		vals := bytes.SplitN(tok, []byte{'='}, 2)
		if len(vals) != 2 {
			continue
		}
		name, value := bytes.ToUpper(vals[0]), vals[1]
		if bytes.Equal(value, []byte("[UNAVAILABLE]")) || bytes.Equal(value, []byte("[TEMPUNAVAIL]")) {
			continue
		}
		switch string(name) {
		case "ADDR":
			if remoteIP, err = parseXClientAddr(value); err != nil {
				return "", "", fmt.Errorf("XCLIENT ADDR: %w", err)
			}
		case "HELO":
			// the same parser the EHLO command goes through: a domain or an address literal
			var p rfc5321.Parser
			if helo, _, err = p.Ehlo(append([]byte{' '}, value...)); err != nil {
				return "", "", fmt.Errorf("XCLIENT HELO %q: %w", value, err)
			}
		}
	}
	return remoteIP, helo, nil
}

// parseXClientAddr validates the value of an XCLIENT ADDR attribute: an IPv4 address,
// or an IPv6 address optionally carrying the "IPV6:" prefix the XCLIENT spec
// prescribes. The address is returned in canonical form.
func parseXClientAddr(value []byte) (string, error) {
	const ipv6Prefix = "IPV6:"
	wantV6 := len(value) >= len(ipv6Prefix) && strings.EqualFold(string(value[:len(ipv6Prefix)]), ipv6Prefix)
	if wantV6 {
		value = value[len(ipv6Prefix):]
	}
	addr, err := netip.ParseAddr(string(value))
	if err != nil {
		return "", err
	}
	addr = addr.Unmap().WithZone("")
	if wantV6 && !addr.Is6() {
		return "", fmt.Errorf("IPV6: prefix on an IPv4 address %s", addr)
	}
	return addr.String(), nil
}

const commandSuffix = "\r\n"

// Reads from the client until a \n terminator is encountered,
// or until a timeout occurs.
//
// Removes the line ending and reports whether it was CRLF. BDAT needs
// an unambiguous boundary between its command line and the first octet.
//
// Note that the returned slice is only valid until the next
// read. Callers are responsible for copying the data if it must
// persist between reads.
func (s *server) readCommand(client *client) ([]byte, bool, error) {
	bs, err := s.readSlice(client, '\n')
	if err != nil {
		return bs, false, err
	}
	// setLimit only counts reads below the buffer. A pipelined command
	// can already be partly buffered when that limit is set.
	if len(bs) > CommandLineMaxLength {
		return nil, false, ErrLineLimitExceeded
	}
	if bytes.HasSuffix(bs, []byte(commandSuffix)) {
		return bs[:len(bs)-2], true, nil
	}
	return bs[:len(bs)-1], false, nil
}

// Reads from the client until delim is encountered. The delimiter
// is preserved.
//
// Note that the returned slice is only valid until the next
// read. Callers are responsible for copying the data if it must
// persist between reads.
func (s *server) readSlice(client *client, delim byte) ([]byte, error) {
	return client.bufin.ReadSlice(delim)
}

// flushResponse a response to the client. Flushes the client.bufout buffer to the connection
func (s *server) flushResponse(client *client) error {
	if err := client.setTimeout(s.timeout.Load().(time.Duration)); err != nil {
		return err
	}
	return client.bufout.Flush()
}

func (s *server) isShuttingDown() bool {
	return s.clientPool.IsShuttingDown()
}

// Handles an entire client SMTP exchange
func (s *server) handleClient(client *client) {
	defer client.closeConn()
	sc := s.configStore.Load().(ServerConfig)
	// Nothing below here may touch the network without a deadline. With
	// tls.always_on the handshake is the very first operation, with proxyon it's
	// the PROXY header read, and both used to run before the first flushResponse
	// ever set one - a silent client parked a goroutine and a pool slot for good.
	if err := client.setTimeout(s.timeout.Load().(time.Duration)); err != nil {
		s.log().WithError(err).Warnf("[%s] could not set a deadline on the connection", client.RemoteIP)
		return
	}
	s.log().Infof("Handle client [%s], id: %d", client.RemoteIP, client.ID)

	// peerIP is the address at the other end of the socket. client.RemoteIP starts
	// out as the same address, but gets replaced by what a PROXY header or XCLIENT
	// says, and what those say must not decide who is allowed to say it.
	peerIP := client.RemoteIP
	// xclientPeer is the address that XCLIENT is authorized against: the socket's
	// peer, or the address from a PROXY header that came from an authorized proxy.
	xclientPeer := peerIP

	helo := fmt.Sprintf("250 %s Hello", sc.Hostname)
	// ehlo is a multi-line reply and need additional \r\n at the end
	ehlo := fmt.Sprintf("250-%s Hello\r\n", sc.Hostname)

	// Extended feature advertisements
	messageSize := fmt.Sprintf("250-SIZE %d\r\n", sc.MaxSize)
	pipelining := "250-PIPELINING\r\n"
	chunking := "250-CHUNKING\r\n"
	if sc.EnableBinaryMIME {
		chunking += "250-BINARYMIME\r\n"
	}
	advertiseTLS := "250-STARTTLS\r\n"
	advertiseEnhancedStatusCodes := "250-ENHANCEDSTATUSCODES\r\n"
	// The last line doesn't need \r\n since string will be printed as a new line.
	// Also, Last line has no dash -
	help := "250 HELP"

	if sc.TLS.AlwaysOn {
		tlsConfig, ok := s.tlsConfigStore.Load().(*tls.Config)
		if !ok {
			s.mainlog().Error("Failed to load *tls.Config")
		} else if err := client.upgradeToTLS(tlsConfig); err == nil {
			advertiseTLS = ""
		} else {
			s.log().WithError(err).Warnf("[%s] Failed TLS handshake", client.RemoteIP)
			// server requires TLS, but can't handshake
			client.kill()
		}
	}
	if !sc.TLS.StartTLSOn {
		// STARTTLS turned off, don't advertise it
		advertiseTLS = ""
	}
	r := response.Canned
	for client.isAlive() {
		switch client.state {
		case ClientConnected:
			if sc.ProxyOn {
				client.state = ClientProxy
			} else {
				client.state = ClientGreeting
			}

		case ClientProxy:
			// The header replaces the client's address with whatever the peer claims,
			// so only read it from the proxies we were told about.
			if !peerAuthorized(sc.ProxyAuthorizedHosts, peerIP) {
				s.log().Warnf("Connection from %s refused, the peer is not in proxy_authorized_hosts, client id %d", peerIP, client.ID)
				client.kill()
				return
			}
			// Worst case v1 header length is 107 bytes per https://www.haproxy.org/download/1.8/doc/proxy-protocol.txt#:~:text=The%20maximum%20line%20lengths%20the%20receiver%20must%20support%20including%20the%20CRLF%20are
			client.bufin.setLimit(107)
			input, err := s.readSlice(client, '\n')
			if err != nil {
				// We don't care about the specific error; regardless of the error type, we need to kill the connection
				s.log().WithError(err).Warnf("Error reading PROXY header from %s. Disable \"proxyon\" in your configuration file if you're not using a reverse proxy.", client.RemoteIP)
				// Depending on the error, the client might already be dead.
				if client.isAlive() {
					client.kill()
				}
				return
			}

			// PROXY is its own protocol; it's not part of SMTP, and it has different constraints.
			// Notably:
			//  - The prefix must be exactly []byte("PROXY ") (note the space)
			//  - All parameters must be separated by exactly one space
			//  - The header must be terminated by []byte("\r\n"), not just '\n'
			if cmdPROXY.match(input) && bytes.HasSuffix(input, []byte("\r\n")) {
				// Any data we use from params/input must be copied if it persists beyond this loop.
				input = input[0 : len(input)-2] // Remove trailing "\r\n"
				s.log().Debugf("Received PROXY header: %s", input)

				params := bytes.Split(input, []byte{' '})
				params = params[1:] // Remove "PROXY" prefix
				if len(params) < 1 {
					// not Fatal: a connection handler has no business ending the process
					s.log().Error("logic error: because we check for \"PROXY \", including the trailing space, we should see at least one param")
					client.kill()
					return
				}

				proto := string(params[0])
				switch proto {
				case "UNKNOWN":
					// Remaining params are optional.
					client.RemoteIP = ""
					s.log().Infof("Proxying from %s", proto)
				case "TCP4", "TCP6":
					// A well-formed v1 header carries 5 params after the protocol
					// token; we only read the source address, so require at least
					// that one rather than trusting the peer to send them all.
					if len(params) < 2 {
						s.log().Errorf("PROXY header specified protocol %s but omitted the source address", proto)
						client.kill()
						return
					}
					ipStr := string(params[1])
					if ip, err := netip.ParseAddr(ipStr); err != nil {
						s.log().WithError(err).Errorf("Invalid IP address in PROXY header from %s: %s", client.RemoteIP, string(params[1]))
						client.kill()
						return
					} else if ipStr != ip.String() {
						s.log().Errorf("Source IP address in PROXY header must be normalized per proxy protocol spec, but the IP address sent by the proxy isn't normalized. Received %s, but the normalized form is %s.", ipStr, ip.String())
						client.kill()
						return
					} else if ip.Is4() != (proto == "TCP4") {
						var ipVersion string
						if ip.Is4() {
							ipVersion = "IPv4"
						} else {
							ipVersion = "IPv6"
						}
						s.log().Errorf("PROXY header specified protocol %s, but offered an %s address: %v", proto, ipVersion, ip)
					}
					// TODO We may want to validate the destination IP address, source port, and destination port as well.
					client.RemoteIP = ipStr
					s.log().Infof("Proxying from %s %v", proto, ipStr)
				default:
					s.log().Errorf("PROXY header specified unknown protocol %s", proto)
					client.kill()
					return
				}
				if len(sc.ProxyAuthorizedHosts) > 0 {
					// The header came from a proxy we were told to trust, so the address in
					// it is the one XCLIENT gets authorized against. Without that list the
					// address is just a claim, and XCLIENT stays tied to the socket's peer:
					// otherwise "PROXY TCP4 <an authorized host>" would be all it takes to
					// get around xclient_authorized_hosts.
					xclientPeer = client.RemoteIP
				}
				client.state = ClientGreeting
			} else if cmdPROXY2.match(input) {
				// Note: If we ever decide to support v2, we need to re-evaluate the previous call to
				// client.bufin.setLimit. The limit we currently set--107 bytes--is for v1.
				s.log().Warnf("Received a connection with a PROXY v2 binary header, but we only support v1: %s", client.RemoteIP)
				client.kill()
				return
			} else {
				s.log().Warnf("Initial command wasn't a valid PROXY header from %s. Disable \"proxyon\" in your configuration file if you're not using a reverse proxy.", client.RemoteIP)
				client.kill()
				return
			}

		case ClientGreeting:
			client.sendResponse(sc.smtpGreeting())
			client.state = ClientCmd

		case ClientCmd:
			client.bufin.setLimit(CommandLineMaxLength)
			input, crlf, err := s.readCommand(client)
			s.log().Debugf("Client sent: %s", input)
			if err == io.EOF {
				s.log().WithError(err).Warnf("Client closed the connection: %s", client.RemoteIP)
				return
			} else if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
				s.log().WithError(err).Warnf("Timeout: %s", client.RemoteIP)
				return
			} else if err == ErrLineLimitExceeded {
				client.sendResponse(r.FailLineTooLong)
				client.kill()
				break
			} else if err != nil {
				s.log().WithError(err).Warnf("Read error: %s", client.RemoteIP)
				client.kill()
				break
			}
			cmdLen := len(input)
			if cmdLen > CommandVerbMaxLength {
				cmdLen = CommandVerbMaxLength
			}
			cmd := bytes.ToUpper(input[:cmdLen])
			switch {
			// Even a refused BDAT has a payload. Consume it before looking
			// for RSET or any other command in a pipelined group.
			case cmdBDAT.match(cmd):
				s.handleBDAT(client, input[len(cmdBDAT):], crlf, sc.MaxSize)

			case s.isShuttingDown():
				client.state = ClientShutdown
				continue

			case client.bdat == bdatFailed && !bytes.Equal(cmd, cmdRSET) && !bytes.Equal(cmd, cmdQUIT):
				client.sendResponse(r.FailBDATSequence)

			case client.bdat == bdatReceiving && (cmdRCPT.match(cmd) || cmdMAIL.match(cmd) || cmdSTARTTLS.match(cmd)):
				client.bdat = bdatFailed
				client.sendResponse(r.FailBDATSequence)

			case cmdHELO.match(cmd):
				client.countJunk()
				if h, err := client.parser.Helo(input[4:]); err == nil {
					client.Helo = h
				} else {
					s.log().WithFields(logrus.Fields{"helo": h, "client": client.ID}).Warn("invalid helo")
					client.sendResponse(r.FailSyntaxError)
					break
				}
				client.ESMTP = false
				client.resetTransaction()
				client.sendResponse(helo)

			case cmdEHLO.match(cmd):
				client.countJunk()
				if h, _, err := client.parser.Ehlo(input[4:]); err == nil {
					client.Helo = h
				} else {
					client.sendResponse(r.FailSyntaxError)
					s.log().WithFields(logrus.Fields{"ehlo": h, "client": client.ID}).Warn("invalid ehlo")
					client.sendResponse(r.FailSyntaxError)
					break
				}
				client.ESMTP = true
				client.resetTransaction()
				client.sendResponse(ehlo,
					messageSize,
					pipelining,
					chunking,
					advertiseTLS,
					advertiseEnhancedStatusCodes,
					help)

			case cmdHELP.match(cmd):
				client.countJunk()
				quote := response.GetQuote()
				client.sendResponse("214-OK\r\n", quote)

			case sc.XClientOn && cmdXCLIENT.match(cmd):
				// XCLIENT (https://www.postfix.org/XCLIENT_README.html) lets a proxy such as
				// nginx hand us the address and HELO of the client it is fronting. Whatever
				// it sends becomes the Received header, the log entry and the SPF input, so
				// like the PROXY header it is only honoured from an authorized peer, once per
				// session, outside a mail transaction, and only when every attribute parses.
				if !peerAuthorized(sc.XClientAuthorizedHosts, xclientPeer) {
					s.log().Warnf("XCLIENT from unauthorized peer %s, client id %d", xclientPeer, client.ID)
					client.sendResponse(r.FailXClientNotAuthorized)
					break
				}
				if client.xclientReceived {
					s.log().Warnf("Repeated XCLIENT from %s, client id %d", client.RemoteIP, client.ID)
					client.sendResponse(r.FailXClientAlreadyReceived)
					break
				}
				client.xclientReceived = true
				if client.isInTransaction() {
					s.log().Warnf("XCLIENT inside a mail transaction from %s, client id %d", client.RemoteIP, client.ID)
					client.sendResponse(r.FailXClientInTransaction)
					break
				}
				remoteIP, helo, err := parseXClient(input[len(cmdXCLIENT):])
				if err != nil {
					s.log().WithError(err).Warnf("Invalid XCLIENT from %s, client id %d", client.RemoteIP, client.ID)
					client.sendResponse(r.FailSyntaxError)
					break
				}
				if remoteIP != "" {
					s.log().Infof("XCLIENT from %s: client address is %s", client.RemoteIP, remoteIP)
					client.RemoteIP = remoteIP
				}
				if helo != "" {
					client.Helo = helo
				}
				client.sendResponse(r.SuccessMailCmd)

			case cmdMAIL.match(cmd):
				if client.isInTransaction() {
					client.sendResponse(r.FailNestedMailCmd)
					break
				}
				from, err := client.parsePath(input[10:], client.parser.MailFrom)
				if err != nil {
					s.log().WithError(err).Error("MAIL parse error", "["+string(input[10:])+"]")
					client.sendResponse(err)
					break
				}
				binary, failure := mailBody(from.PathParams, client.ESMTP && sc.EnableBinaryMIME)
				if failure != nil {
					client.sendResponse(failure)
					break
				}
				client.MailFrom = from
				client.BinaryMIME = binary
				client.sendResponse(r.SuccessMailCmd)

			case cmdRCPT.match(cmd):
				// RFC 5321 3.3: "If a RCPT command appears without a previous MAIL
				// command, the server MUST return a 503"
				if !client.isInTransaction() {
					client.sendResponse(r.FailNoSenderRcptCmd)
					break
				}
				if len(client.RcptTo) > rfc5321.LimitRecipients {
					client.sendResponse(r.ErrorTooManyRecipients)
					break
				}
				to, err := client.parsePath(input[8:], client.parser.RcptTo)
				if err != nil {
					s.log().WithError(err).Error("RCPT parse error", "["+string(input[8:])+"]")
					client.sendResponse(err.Error())
					break
				}
				// BODY selects the transfer mode for the whole message at MAIL FROM.
				if slices.ContainsFunc(to.PathParams, func(p []string) bool { return strings.EqualFold(p[0], "BODY") }) {
					client.sendResponse(r.FailBodyUnsupported)
					break
				}
				s.defaultHost(&to)
				if (to.IP != nil && !s.allowsIp(to.IP)) || (to.IP == nil && !s.allowsHost(to.Host)) {
					client.sendResponse(r.ErrorRelayDenied, " ", to.Host)
				} else {
					// the transaction as it is without this recipient
					state := client.sessionState()
					client.PushRcpt(to)
					rcptError := s.backend().ValidateRcpt(client.Envelope)
					if client.envelopeBusy() {
						// The validation timed out and a worker is still looking at the
						// envelope. Don't take the recipient back out from under it, and
						// don't wait for it: carry on with a copy of the transaction.
						client.detachEnvelope(state)
					} else if rcptError != nil {
						client.PopRcpt()
					}
					if rcptError != nil {
						client.sendResponse(rcptErrorResponse(rcptError), " ", rcptError.Error())
					} else {
						client.sendResponse(r.SuccessRcptCmd)
					}
				}

			case cmdRSET.match(cmd):
				client.countJunk()
				client.resetTransaction()
				client.sendResponse(r.SuccessResetCmd)

			case cmdVRFY.match(cmd):
				client.countJunk()
				client.sendResponse(r.SuccessVerifyCmd)

			case cmdNOOP.match(cmd):
				client.countJunk()
				client.sendResponse(r.SuccessNoopCmd)

			case cmdQUIT.match(cmd):
				client.sendResponse(r.SuccessQuitCmd)
				client.kill()

			case cmdDATA.match(cmd):
				// RFC 3030 sections 2 and 3: either a previous chunk or
				// BODY=BINARYMIME rules out DATA, even before the first BDAT.
				if client.bdat == bdatReceiving || client.BinaryMIME {
					client.bdat = bdatFailed
					client.sendResponse(r.FailBDATSequence)
					break
				}
				if len(client.RcptTo) == 0 {
					client.sendResponse(r.FailNoRecipientsDataCmd)
					break
				}
				// RCPT insists on a sender, so recipients without one should not exist.
				// If they ever do, don't take a message for them.
				if !client.isInTransaction() {
					client.sendResponse(r.FailNoSenderDataCmd)
					break
				}
				// DATA has to be the last command of a pipelined group (RFC 2920 3.1):
				// the client must wait for our 354 before it sends the mail data. Input
				// that is here already was not sent by a client that follows the
				// protocol. It is what commands look like that were smuggled in through
				// the body of another message, so don't guess what it's meant to be.
				if client.bufin.Buffered() > 0 {
					s.log().Warnf("[%s] input after the DATA command before it was answered, client id %d", client.RemoteIP, client.ID)
					client.sendResponse(r.FailUnauthPipelining)
					client.kill()
					break
				}
				client.sendResponse(r.SuccessDataCmd)
				client.state = ClientData

			case sc.TLS.StartTLSOn && cmdSTARTTLS.match(cmd):

				client.sendResponse(r.SuccessStartTLSCmd)
				client.state = ClientStartTLS
			default:
				client.errors++
				if client.errors >= MaxUnrecognizedCommands {
					client.sendResponse(r.FailMaxUnrecognizedCmd)
					client.kill()
				} else {
					client.sendResponse(r.FailUnrecognizedCmd)
				}
			}

		case ClientData:

			// intentionally placed the limit 1MB above so that reading does not return with an error
			// if the client goes a little over. Anything above will err
			client.bufin.setLimit(sc.MaxSize + 1024000) // This a hard limit.

			n, err := client.Data.ReadFrom(newDataReader(client.bufin.Reader))
			if n > sc.MaxSize {
				err = ErrMessageSizeExceeded
			}
			if err != nil {
				if err == ErrLineLimitExceeded {
					client.sendResponse(r.FailReadLimitExceededDataCmd, " ", ErrLineLimitExceeded.Error())
					client.kill()
				} else if err == ErrMessageSizeExceeded {
					// A permanent failure: the message will be just as big the next time.
					// This used to fall through to the 451 below, which made the sender
					// upload the whole message again on every retry.
					client.sendSizeExceeded(sc.MaxSize)
					client.kill()
				} else {
					client.sendResponse(r.FailReadErrorDataCmd, " ", err.Error())
					client.kill()
				}
				s.log().WithError(err).Warn("Error reading data")
				client.resetTransaction()
				break
			}

			s.finishMessage(client)

		case ClientStartTLS:
			if !client.TLS && sc.TLS.StartTLSOn {
				tlsConfig, ok := s.tlsConfigStore.Load().(*tls.Config)
				if !ok {
					s.mainlog().Error("Failed to load *tls.Config")
				} else if err := client.upgradeToTLS(tlsConfig); err == nil {
					advertiseTLS = ""
					client.ESMTP = false
					client.resetTransaction()
				} else {
					s.log().WithError(err).Warnf("[%s] Failed TLS handshake", client.RemoteIP)
					// Don't disconnect, let the client decide if it wants to continue
				}
			}
			// change to command state
			client.state = ClientCmd
		case ClientShutdown:
			// shutdown state
			client.sendResponse(r.ErrorShutdown)
			client.kill()
		}

		if client.bufErr != nil {
			s.log().WithError(client.bufErr).Debug("client could not buffer a response")
			return
		}
		// A reply that is waiting to be written is the reply to what the client
		// just did. If it adds up to more failures than a session gets, the reply
		// is followed by a 421 and the session ends, see MaxErrors.
		if client.bufout.Buffered() > 0 && client.isAlive() && client.countReply() {
			s.log().Warnf("[%s] too many errors, closing the connection, client id %d", client.RemoteIP, client.ID)
			client.appendResponse(r.ErrorTooManyErrors)
			client.kill()
		}
		// flush the response buffer
		if client.bufout.Buffered() > 0 {
			if s.log().IsDebug() {
				s.log().Debugf("Writing response to client: \n%s", client.response.String())
			}
			err := s.flushResponse(client)
			if err != nil {
				s.log().WithError(err).Debug("error writing response")
				return
			}
		}

	}
}

// finishMessage submits a complete DATA or BDAT message once, sends the
// backend reply and releases the transaction. A failed BDAT also needs RSET.
func (s *server) finishMessage(client *client) bool {
	// what belongs to the connection, the transaction ends here either way
	state := client.sessionState()
	state.mailFrom, state.rcptTo, state.binaryMIME = mail.Address{}, nil, false
	res := s.backend().Process(client.Envelope, backends.TaskSaveMail)
	success := res.Code() < 300
	if success {
		client.messagesSent++
		// a client that delivers mail starts over with a clean record
		client.failures = 0
		client.junk = 0
	}
	client.sendResponse(res)
	client.state = ClientCmd
	if s.isShuttingDown() {
		client.state = ClientShutdown
	}
	if client.envelopeBusy() {
		// The backend timed out and a worker is still saving the message.
		// Waiting for it here would keep the reply from the client, and the
		// session busy for as long as the worker takes.
		client.detachEnvelope(state)
	} else {
		client.resetTransaction()
	}
	return success
}

func (s *server) log() log.Logger {
	return s.loadLog(&s.logStore)
}

func (s *server) mainlog() log.Logger {
	return s.loadLog(&s.mainlogStore)
}

func (s *server) loadLog(value *atomic.Value) log.Logger {
	if l, ok := value.Load().(log.Logger); ok {
		return l
	}
	out := log.OutputStderr.String()
	level := log.InfoLevel.String()
	if value == &s.logStore {
		if sc, ok := s.configStore.Load().(ServerConfig); ok && sc.LogFile != "" {
			out = sc.LogFile
		}
		level = s.mainlog().GetLevel()
	}

	l, err := log.GetLogger(out, level)
	if err == nil {
		value.Store(l)
	}
	return l
}

// defaultHost ensures that the host attribute is set, if addressed to Postmaster
func (s *server) defaultHost(a *mail.Address) {
	if a.Host == "" && a.IsPostmaster() {
		sc := s.configStore.Load().(ServerConfig)
		a.Host = sc.Hostname
		if !s.allowsHost(a.Host) {
			s.log().WithFields(
				logrus.Fields{"hostname": sc.Hostname}).
				Warn("the hostname is not present in AllowedHosts config setting")
		}
	}
}
