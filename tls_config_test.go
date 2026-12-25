package guerrilla

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/phires/go-guerrilla/backends"
	"github.com/phires/go-guerrilla/log"
	"github.com/phires/go-guerrilla/mail"
)

// testPKI is a private CA with what it takes to test TLS client authentication:
// a server certificate and a client certificate issued by the CA, and a client
// certificate that is self-signed, i.e. one the CA knows nothing about.
type testPKI struct {
	caFile      string // the CA's certificate, PEM
	serverCert  string // the server's certificate, PEM
	serverKey   string // the server's key, PEM
	emptyFile   string // a file without a certificate in it
	missingFile string // a file that doesn't exist
	caPool      *x509.CertPool
	clientCert  tls.Certificate // issued by the CA
	selfSigned  tls.Certificate // not issued by the CA
}

func newTestPKI(t *testing.T) *testPKI {
	t.Helper()
	dir := t.TempDir()
	writePEM := func(name, typ string, der []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// issue makes a certificate for cn, signed by parent, or by itself without one
	issue := func(cn string, isCA bool, usage x509.ExtKeyUsage, parent *x509.Certificate, parentKey *ecdsa.PrivateKey) (*x509.Certificate, *ecdsa.PrivateKey, []byte) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
		tpl := &x509.Certificate{
			SerialNumber:          serial,
			Subject:               pkix.Name{CommonName: cn},
			NotBefore:             time.Now().Add(-time.Hour),
			NotAfter:              time.Now().Add(24 * time.Hour),
			KeyUsage:              x509.KeyUsageDigitalSignature,
			BasicConstraintsValid: true,
			DNSNames:              []string{"mx.example.com"},
		}
		if isCA {
			tpl.IsCA = true
			tpl.KeyUsage |= x509.KeyUsageCertSign
		} else {
			tpl.ExtKeyUsage = []x509.ExtKeyUsage{usage}
		}
		if parent == nil {
			parent, parentKey = tpl, key
		}
		der, err := x509.CreateCertificate(rand.Reader, tpl, parent, &key.PublicKey, parentKey)
		if err != nil {
			t.Fatal(err)
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		return cert, key, der
	}

	ca, caKey, caDER := issue("test CA", true, 0, nil, nil)
	_, serverKey, serverDER := issue("mx.example.com", false, x509.ExtKeyUsageServerAuth, ca, caKey)
	_, clientKey, clientDER := issue("client of the test CA", false, x509.ExtKeyUsageClientAuth, ca, caKey)
	_, selfKey, selfDER := issue("self-signed client", false, x509.ExtKeyUsageClientAuth, nil, nil)
	serverKeyDER, err := x509.MarshalECPrivateKey(serverKey)
	if err != nil {
		t.Fatal(err)
	}

	p := &testPKI{
		caFile:      writePEM("ca.pem", "CERTIFICATE", caDER),
		serverCert:  writePEM("server.pem", "CERTIFICATE", serverDER),
		serverKey:   writePEM("server.key", "EC PRIVATE KEY", serverKeyDER),
		emptyFile:   filepath.Join(dir, "empty.pem"),
		missingFile: filepath.Join(dir, "does-not-exist.pem"),
		caPool:      x509.NewCertPool(),
		clientCert:  tls.Certificate{Certificate: [][]byte{clientDER}, PrivateKey: clientKey},
		selfSigned:  tls.Certificate{Certificate: [][]byte{selfDER}, PrivateKey: selfKey},
	}
	if err := os.WriteFile(p.emptyFile, []byte("not a certificate\n"), 0600); err != nil {
		t.Fatal(err)
	}
	p.caPool.AddCert(ca)
	return p
}

// serverConfig returns the config of a server that offers STARTTLS with the
// PKI's server certificate, and logs to a file of its own
func (p *testPKI) serverConfig(t *testing.T) *ServerConfig {
	sc := getMockServerConfig()
	sc.LogFile = filepath.Join(t.TempDir(), "server.log")
	sc.TLS = ServerTLSConfig{
		StartTLSOn:     true,
		PublicKeyFile:  p.serverCert,
		PrivateKeyFile: p.serverKey,
	}
	return sc
}

// testServer makes a server from sc, the way the daemon does, and returns it
// together with the error of doing so and the logger the server was given
func testServer(t *testing.T, sc *ServerConfig) (*server, log.Logger, error) {
	t.Helper()
	mainlog, err := log.GetLogger(sc.LogFile, "debug")
	if err != nil {
		t.Fatal(err)
	}
	backend, err := backends.New(backends.BackendConfig{"log_received_mails": false, "save_workers_size": 1}, mainlog)
	if err != nil {
		t.Fatal("new backend failed because:", err)
	}
	server, err := newServer(sc, backend, mainlog)
	return server, mainlog, err
}

// The policy for TLS client authentication, and the CAs that go with it.
func TestTLSClientAuth(t *testing.T) {
	p := newTestPKI(t)
	cases := []struct {
		name     string
		authType string
		rootCAs  string
		policy   tls.ClientAuthType
		cas      bool   // are the CAs of root_cas_file in use
		warning  string // part of the warning, if there is to be one
		err      string // part of the error, if there is to be one
	}{
		{"nothing configured: clients are not asked for a certificate",
			"", "", tls.NoClientCert, false, "", ""},
		{"only root_cas_file: a certificate is verified if the client has one",
			"", p.caFile, tls.VerifyClientCertIfGiven, true, "", ""},
		{"an explicit policy is used as it is",
			"RequireAndVerifyClientCert", p.caFile, tls.RequireAndVerifyClientCert, true, "", ""},
		{"an explicit policy without root_cas_file verifies against the system's CAs",
			"VerifyClientCertIfGiven", "", tls.VerifyClientCertIfGiven, false, "", ""},
		{"NoClientCert with root_cas_file",
			"NoClientCert", p.caFile, tls.NoClientCert, true, "", ""},

		// what must not be guessed
		{"an unknown policy is an error",
			"RequireAndVerifyClientCerts", p.caFile, tls.NoClientCert, false, "", "unknown client_auth_type"},
		{"the names are case sensitive",
			"noclientcert", "", tls.NoClientCert, false, "", "unknown client_auth_type"},
		{"verification was asked for, root_cas_file is missing",
			"RequireAndVerifyClientCert", p.missingFile, tls.NoClientCert, false, "", "needs root_cas_file"},
		{"verification was asked for, root_cas_file has no certificate",
			"VerifyClientCertIfGiven", p.emptyFile, tls.NoClientCert, false, "", "no certificate found"},

		// what is not worth refusing the config for
		{"nothing is verified against a root_cas_file that is missing",
			"NoClientCert", p.missingFile, tls.NoClientCert, false, "root_cas_file is ignored", ""},
		{"nothing is verified against a root_cas_file that has no certificate",
			"RequireAnyClientCert", p.emptyFile, tls.RequireAnyClientCert, false, "root_cas_file is ignored", ""},
		{"only an unusable root_cas_file: clients are not asked for a certificate",
			"", p.missingFile, tls.NoClientCert, false, "client certificates are not asked for", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stc := ServerTLSConfig{ClientAuthType: c.authType, RootCAs: c.rootCAs}
			policy, cas, warning, err := stc.clientAuth()
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("expected an error containing %q, got %v", c.err, err)
				}
				return
			}
			if err != nil {
				t.Fatal("unexpected error:", err)
			}
			if policy != c.policy {
				t.Errorf("expected the policy %v, got %v", c.policy, policy)
			}
			if (cas != nil) != c.cas {
				t.Errorf("expected CAs from root_cas_file: %v, got: %v", c.cas, cas != nil)
			}
			if c.warning == "" && warning != "" {
				t.Errorf("unexpected warning %q", warning)
			} else if !strings.Contains(warning, c.warning) {
				t.Errorf("expected a warning containing %q, got %q", c.warning, warning)
			}
		})
	}
}

// smtpTLS runs a session through STARTTLS or implicit TLS and a NOOP, then
// returns the parameters negotiated by the client and the server.
func smtpTLS(t *testing.T, sc *ServerConfig, clientConfig *tls.Config) (tls.ConnectionState, error) {
	t.Helper()
	server, mainlog, err := testServer(t, sc)
	if err != nil {
		t.Fatal("new server failed because:", err)
	}
	// a real socket: a TLS handshake has both sides writing at the same time,
	// which the unbuffered mock connection can't take
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	served := make(chan struct{})
	go func() {
		defer close(served)
		if c, err := ln.Accept(); err == nil {
			server.handleClient(NewClient(c, 1, mainlog, mail.NewPool(5)))
		}
	}()
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = conn.Close()
		select {
		case <-served:
		case <-time.After(5 * time.Second):
			t.Error("the server did not end the session after the client hung up")
		}
	}()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	buf := bufio.NewReader(conn)
	r := textproto.NewReader(buf)
	expect := func(what, prefix string) {
		t.Helper()
		for {
			line, err := r.ReadLine()
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			if !strings.HasPrefix(line, prefix[:3]) {
				t.Fatalf("%s: expected a %s reply, got %q", what, prefix[:3], line)
			}
			if strings.HasPrefix(line, prefix) {
				return
			}
		}
	}
	if !sc.TLS.AlwaysOn {
		expect("greeting", "220 ")
		_, _ = fmt.Fprint(conn, "EHLO client.example.net\r\n")
		expect("EHLO", "250 ")
		_, _ = fmt.Fprint(conn, "STARTTLS\r\n")
		expect("STARTTLS", "220 ")
	}

	tlsConn := tls.Client(conn, clientConfig)
	if err := tlsConn.Handshake(); err != nil {
		return tls.ConnectionState{}, err
	}
	buf.Reset(tlsConn)
	if sc.TLS.AlwaysOn {
		expect("greeting", "220 ")
	}
	// With TLS 1.3 the client is done with the handshake before the server has
	// looked at its certificate. What the server made of it shows on the first read.
	if _, err := fmt.Fprint(tlsConn, "NOOP\r\n"); err != nil {
		return tls.ConnectionState{}, err
	}
	line, err := r.ReadLine()
	if err != nil {
		return tls.ConnectionState{}, err
	}
	if !strings.HasPrefix(line, "2") {
		return tls.ConnectionState{}, fmt.Errorf("unexpected reply to NOOP inside TLS: %q", line)
	}
	return tlsConn.ConnectionState(), nil
}

func TestTLSKeyExchange(t *testing.T) {
	p := newTestPKI(t)
	hybrid := []tls.CurveID{tls.X25519MLKEM768, tls.CurveP384}
	for _, tc := range []struct {
		name     string
		implicit bool
		curves   []string
		offered  []tls.CurveID
		want     tls.CurveID
	}{
		{"STARTTLS defaults", false, nil, hybrid, tls.X25519MLKEM768},
		{"implicit TLS defaults", true, nil, hybrid, tls.X25519MLKEM768},
		{"classical client", false, nil, []tls.CurveID{tls.CurveP384}, tls.CurveP384},
		{"classical server policy", false, []string{"P384"}, hybrid, tls.CurveP384},
		{"explicit hybrid group", false, []string{"P384", "X25519MLKEM768"}, hybrid, tls.X25519MLKEM768},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sc := p.serverConfig(t)
			sc.TLS.AlwaysOn, sc.TLS.StartTLSOn = tc.implicit, !tc.implicit
			sc.TLS.Curves = tc.curves
			state, err := smtpTLS(t, sc, &tls.Config{
				RootCAs: p.caPool, ServerName: "mx.example.com", CurvePreferences: tc.offered,
			})
			if err != nil {
				t.Fatal(err)
			}
			if state.Version != tls.VersionTLS13 || state.CurveID != tc.want {
				t.Fatalf("negotiated %s with %v, want TLS 1.3 with %v", tls.VersionName(state.Version), state.CurveID, tc.want)
			}
			logged, err := os.ReadFile(sc.LogFile)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(logged), "key exchange="+tc.want.String()) {
				t.Errorf("negotiated group missing from debug log: %s", logged)
			}
		})
	}
}

func TestTLSCipherNames(t *testing.T) {
	for name, want := range map[string]uint16{
		"TLS_AES_128_GCM_SHA256":                      tls.TLS_AES_128_GCM_SHA256,
		"TLS_AES_256_GCM_SHA384":                      tls.TLS_AES_256_GCM_SHA384,
		"TLS_CHACHA20_POLY1305_SHA256":                tls.TLS_CHACHA20_POLY1305_SHA256,
		"TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305":        tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
		"TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256": tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
		"TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305":      tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
	} {
		if got := TLSCiphers[name]; got != want {
			t.Errorf("TLSCiphers[%q] = %x, want %x", name, got, want)
		}
	}
}

func TestTLSRejectsInsecureCipherSuites(t *testing.T) {
	p := newTestPKI(t)
	for _, suite := range tls.InsecureCipherSuites() {
		t.Run(suite.Name, func(t *testing.T) {
			if _, ok := TLSCiphers[suite.Name]; ok {
				t.Error("insecure suite is listed as an available cipher")
			}
			sc := p.serverConfig(t)
			sc.TLS.Ciphers = []string{suite.Name}
			if err := sc.Validate(); err == nil || !strings.Contains(err.Error(), suite.Name) {
				t.Errorf("Validate should reject %s, got %v", suite.Name, err)
			}
			if _, _, err := testServer(t, sc); err == nil || !strings.Contains(err.Error(), suite.Name) {
				t.Errorf("newServer should reject %s, got %v", suite.Name, err)
			}
		})
	}
}

func TestTLSInsecureCipherReload(t *testing.T) {
	p := newTestPKI(t)
	sc := p.serverConfig(t)
	sc.ListenInterface = "127.0.0.1:0"
	sc.TLS.AlwaysOn, sc.TLS.StartTLSOn = true, false
	const allowed = "TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256"
	const rejected = "TLS_RSA_WITH_RC4_128_SHA"
	sc.TLS.Ciphers = []string{allowed}
	d := Daemon{Config: &AppConfig{LogFile: sc.LogFile, Servers: []ServerConfig{*sc}}}
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Shutdown)
	s, err := d.g.(*guerrilla).findServer(sc.ListenInterface)
	if err != nil {
		t.Fatal(err)
	}
	before := s.tlsConfigStore.Load().(*tls.Config)
	sc.TLS.Ciphers = []string{allowed, rejected}
	err = d.ReloadConfig(AppConfig{LogFile: sc.LogFile, Servers: []ServerConfig{*sc}})
	if err == nil || !strings.Contains(err.Error(), rejected) {
		t.Fatalf("reload should reject the entire mixed list, got %v", err)
	}
	if got := d.Config.Servers[0].TLS.Ciphers; len(got) != 1 || got[0] != allowed || s.tlsConfigStore.Load() != before {
		t.Fatal("rejected reload changed the active TLS settings")
	}

	// A new TLS 1.2 connection must still negotiate the configured suite.
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", s.getListener().Addr().String(), &tls.Config{
		RootCAs: p.caPool, ServerName: "mx.example.com", MaxVersion: tls.VersionTLS12,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if got := tls.CipherSuiteName(conn.ConnectionState().CipherSuite); got != allowed {
		t.Fatalf("negotiated %s after rejected reload, want %s", got, allowed)
	}
}

func TestTLSDefaultMinimum(t *testing.T) {
	p := newTestPKI(t)
	for _, v := range []uint16{tls.VersionTLS11, tls.VersionTLS12} {
		t.Run(tls.VersionName(v), func(t *testing.T) {
			_, err := smtpTLS(t, p.serverConfig(t), &tls.Config{
				RootCAs: p.caPool, ServerName: "mx.example.com", MinVersion: v, MaxVersion: v,
			})
			if v == tls.VersionTLS11 && err == nil {
				t.Fatal("server accepted TLS 1.1 by default")
			}
			if v == tls.VersionTLS12 && err != nil {
				t.Fatal(err)
			}
		})
	}
}

// root_cas_file holds the CAs that client certificates are verified against, and
// a server that was not told about any does not ask its clients for one.
//
// The CAs used to end up in tls.Config.RootCAs, which a server does not look at,
// and the policy defaulted to VerifyClientCertIfGiven. So certificates were
// verified against the system's root CAs whatever the config said: the clients
// of the configured CA were turned away, and so was every sender that presents a
// self-signed certificate - on a server that had not asked for client
// authentication at all.
func TestTLSClientAuthHandshake(t *testing.T) {
	p := newTestPKI(t)
	const (
		noCert = iota
		fromCA
		selfSigned
	)
	cases := []struct {
		name     string
		rootCAs  bool
		authType string
		client   int
		accepted bool
	}{
		{"default: a client without a certificate", false, "", noCert, true},
		{"default: a client with a self-signed certificate", false, "", selfSigned, true},
		{"default: a client with a certificate of a private CA", false, "", fromCA, true},

		{"CA and RequireAndVerifyClientCert: a certificate of the CA", true, "RequireAndVerifyClientCert", fromCA, true},
		{"CA and RequireAndVerifyClientCert: a self-signed certificate", true, "RequireAndVerifyClientCert", selfSigned, false},
		{"CA and RequireAndVerifyClientCert: no certificate", true, "RequireAndVerifyClientCert", noCert, false},

		{"CA only: a certificate of the CA", true, "", fromCA, true},
		{"CA only: no certificate", true, "", noCert, true},
		{"CA only: a self-signed certificate", true, "", selfSigned, false},

		{"CA and NoClientCert: a self-signed certificate is not even asked for", true, "NoClientCert", selfSigned, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sc := p.serverConfig(t)
			sc.TLS.ClientAuthType = c.authType
			if c.rootCAs {
				sc.TLS.RootCAs = p.caFile
			}
			clientConfig := &tls.Config{RootCAs: p.caPool, ServerName: "mx.example.com"}
			// The client presents its certificate whenever the server asks for one,
			// as mail servers do. Go's own client would hold a certificate back
			// that is not from one of the CAs the server names in its request.
			present := func(cert *tls.Certificate) {
				clientConfig.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
					return cert, nil
				}
			}
			switch c.client {
			case fromCA:
				present(&p.clientCert)
			case selfSigned:
				present(&p.selfSigned)
			}
			_, err := smtpTLS(t, sc, clientConfig)
			if c.accepted && err != nil {
				t.Errorf("expected the client to be accepted, got: %v", err)
			}
			if !c.accepted && err == nil {
				t.Error("expected the client to be turned away, but the session went on over TLS")
			}
		})
	}
}

// A config that asks for client certificates to be verified, but cannot be
// carried out as written, must be refused when it is loaded - and again by the
// server, which a config reload goes through.
func TestTLSClientAuthIsValidated(t *testing.T) {
	p := newTestPKI(t)
	cases := []struct {
		name     string
		authType string
		rootCAs  string
		err      string
	}{
		{"valid", "RequireAndVerifyClientCert", p.caFile, ""},
		{"nothing configured", "", "", ""},
		{"unused root_cas_file that is missing", "NoClientCert", p.missingFile, ""},
		{"unknown policy", "RequireAndVerifyClientCerts", p.caFile, "unknown client_auth_type"},
		{"missing root_cas_file", "RequireAndVerifyClientCert", p.missingFile, "needs root_cas_file"},
		{"root_cas_file without a certificate", "VerifyClientCertIfGiven", p.emptyFile, "no certificate found"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sc := p.serverConfig(t)
			sc.TLS.ClientAuthType = c.authType
			sc.TLS.RootCAs = c.rootCAs

			check := func(what string, err error) {
				t.Helper()
				if c.err == "" {
					if err != nil {
						t.Errorf("%s: unexpected error: %v", what, err)
					}
				} else if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Errorf("%s: expected an error containing %q, got %v", what, c.err, err)
				}
			}
			check("Validate", sc.Validate())
			_, _, err := testServer(t, sc)
			check("newServer", err)
		})
	}

	// a server that is disabled, or has TLS turned off, is not held to it
	sc := p.serverConfig(t)
	sc.TLS.ClientAuthType = "RequireAndVerifyClientCerts"
	sc.IsEnabled = false
	if err := sc.Validate(); err != nil {
		t.Error("a disabled server's TLS config was validated:", err)
	}
	sc.IsEnabled = true
	sc.TLS.StartTLSOn = false
	if err := sc.Validate(); err != nil {
		t.Error("the TLS config was validated although TLS is off:", err)
	}
}

// A protocol, cipher or curve name that we don't know is ignored, as it always
// was - but no longer without a word. That it is tolerated is deprecated, and the
// warning has to say so.
func TestTLSUnknownNamesAreReported(t *testing.T) {
	p := newTestPKI(t)
	sc := p.serverConfig(t)
	sc.TLS.Protocols = []string{"TLS1.2", "tls1.3"} // the names are lower case
	sc.TLS.Ciphers = []string{"TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384", "TLS_NOT_A_CIPHER"}
	sc.TLS.Curves = []string{"P256", "P999"}
	server, _, err := testServer(t, sc)
	if err != nil {
		t.Fatal("unknown names must not keep the server from starting (yet):", err)
	}
	// what is known was applied, what isn't was left out
	c := server.tlsConfigStore.Load().(*tls.Config)
	if c.MinVersion != tls.VersionTLS12 || c.MaxVersion != tls.VersionTLS13 {
		t.Errorf("unexpected versions: min %x, max %x", c.MinVersion, c.MaxVersion)
	}
	if len(c.CipherSuites) != 1 || c.CipherSuites[0] != tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384 {
		t.Errorf("unexpected cipher suites: %v", c.CipherSuites)
	}
	if len(c.CurvePreferences) != 1 || c.CurvePreferences[0] != tls.CurveP256 {
		t.Errorf("unexpected curves: %v", c.CurvePreferences)
	}

	logged, err := os.ReadFile(sc.LogFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`TLS1.2`, `TLS_NOT_A_CIPHER`, `P999`} {
		found := false
		for _, line := range strings.Split(string(logged), "\n") {
			if strings.Contains(line, "DEPRECATED") && strings.Contains(line, want) &&
				strings.Contains(line, "An upcoming version will refuse to start") {
				found = true
			}
		}
		if !found {
			t.Errorf("expected a DEPRECATED warning about %s, the log was:\n%s", want, logged)
		}
	}
	if n := strings.Count(string(logged), "DEPRECATED"); n != 3 {
		t.Errorf("expected 3 warnings, got %d, the log was:\n%s", n, logged)
	}

	// a config without unknown names is not warned about
	sc = p.serverConfig(t)
	sc.TLS.Protocols = []string{"tls1.2", "tls1.3"}
	sc.TLS.Ciphers = []string{"TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384"}
	sc.TLS.Curves = []string{"P256", "X25519"}
	if _, _, err := testServer(t, sc); err != nil {
		t.Fatal(err)
	}
	if logged, _ := os.ReadFile(sc.LogFile); strings.Contains(string(logged), "DEPRECATED") {
		t.Errorf("unexpected warning, the log was:\n%s", logged)
	}
}
