package guerrilla

import (
	"os"
	"path/filepath"
	"testing"

	"bufio"
	"net/textproto"
	"strings"
	"sync"

	"crypto/tls"
	"fmt"

	"net"
	"time"

	"github.com/phires/go-guerrilla/backends"
	"github.com/phires/go-guerrilla/log"
	"github.com/phires/go-guerrilla/mail"
	"github.com/phires/go-guerrilla/mocks"
	"github.com/phires/go-guerrilla/tests/testcert"
)

// getMockServerConfig gets a mock ServerConfig struct used for creating a new server
func getMockServerConfig() *ServerConfig {
	sc := &ServerConfig{
		IsEnabled: true, // not tested here
		Hostname:  "saggydimes.test.com",
		MaxSize:   1024, // smtp message max size
		TLS: ServerTLSConfig{
			PrivateKeyFile: "./tests/mail.example.com.key.pem",
			PublicKeyFile:  "./tests/mail.example.com.cert.pem",
			StartTLSOn:     true,
			AlwaysOn:       false,
		},
		Timeout:         5,
		ListenInterface: "127.0.0.1:2529",
		MaxClients:      30, // not tested here
		LogFile:         "./tests/testlog",
	}
	return sc
}

// getMockServerConn gets a new server using sc. Server will be using a mocked TCP connection
// using the dummy backend
// RCP TO command only allows test.com host
func getMockServerConn(sc *ServerConfig, t *testing.T) (*mocks.Conn, *server) {
	var logOpenError error
	var mainlog log.Logger
	mainlog, logOpenError = log.GetLogger(sc.LogFile, "debug")
	if logOpenError != nil {
		mainlog.WithError(logOpenError).Errorf("Failed creating a logger for mock conn [%s]", sc.ListenInterface)
	}
	backend, err := backends.New(
		backends.BackendConfig{"log_received_mails": true, "save_workers_size": 1},
		mainlog)
	if err != nil {
		t.Error("new dummy backend failed because:", err)
	}
	server, err := newServer(sc, backend, mainlog)
	if err != nil {
		//t.Error("new server failed because:", err)
	} else {
		server.setAllowedHosts([]string{"test.com"})
	}
	conn := mocks.NewConn()
	return conn, server
}

// test the RootCAs tls config setting
var rootCAPK = `-----BEGIN CERTIFICATE-----
MIIDqjCCApKgAwIBAgIJALh2TrsBR5MiMA0GCSqGSIb3DQEBCwUAMGkxCzAJBgNV
BAYTAlVTMQswCQYDVQQIDAJDQTEWMBQGA1UEBwwNTW91bnRhaW4gVmlldzEhMB8G
A1UECgwYSW50ZXJuZXQgV2lkZ2l0cyBQdHkgTHRkMRIwEAYDVQQDDAlsb2NhbGhv
c3QwIBcNMTgwNTE4MDYzOTU2WhgPMjExODA0MjQwNjM5NTZaMGkxCzAJBgNVBAYT
AlVTMQswCQYDVQQIDAJDQTEWMBQGA1UEBwwNTW91bnRhaW4gVmlldzEhMB8GA1UE
CgwYSW50ZXJuZXQgV2lkZ2l0cyBQdHkgTHRkMRIwEAYDVQQDDAlsb2NhbGhvc3Qw
ggEiMA0GCSqGSIb3DQEBAQUAA4IBDwAwggEKAoIBAQDCcb0ulYT1o5ysor5UtWYW
q/ZY3PyK3/4YBZq5JoX4xk7GNQQ+3p/Km7QPoBXfgjFLZXEV2R0bE5hHMXfLa5Xb
64acb9VqCqDvPFXcaNP4rEdBKDVN2p0PEi917tcKBSrZn5Yl+iOhtcBpQDvhHgn/
9MdmIAKB3+yK+4l9YhT40XfDXCQqzfg4XcNaEgTzZHcDJz+KjWJuJChprcx27MTI
Ndxs9nmFA2rK16rjgjtwjZ4t9dXsljdOcx59s6dIQ0GnEM8qdKxi/vEx4+M/hbGf
v7H75LsuKRrVJINAmfy9fmc6VAXjFU0ZVxGK5eVnzsh/hY08TSSrlCCKAJpksjJz
AgMBAAGjUzBRMB0GA1UdDgQWBBSZsYWs+8FYe4z4c6LLmFB4TeeV/jAfBgNVHSME
GDAWgBSZsYWs+8FYe4z4c6LLmFB4TeeV/jAPBgNVHRMBAf8EBTADAQH/MA0GCSqG
SIb3DQEBCwUAA4IBAQAcXt/FaILkOCMj8bTUx42vi2N9ZTiEuRbYi24IyGOokbDR
pSsIxiz+HDPUuX6/X/mHidl24aS9wdv5JTXMr44/BeGK1WC7gMueZBxAqONpaG1Q
VU0e3q1YwXKcupKQ7kVWl0fuY3licv0+s4zBcTLKkmWAYqsb/n0KtCMyqewi+Rqa
Zj5Z3OcWOq9Ad9fZWKcG8k/sgeTk9z0X1mZcEyWWxqsUmxvN+SdWLoug1xJVVbMN
CipZ0vBIi9KOhQgzuIFhoTcd6myUtov52/EFqlX6UuFpY2gEWw/f/yu+SI08v4w9
KwxgAKBkhx2JYZKtu1EsPIMDyS0aahcDnHqnrGAi
-----END CERTIFICATE-----`

var clientPrvKey = `-----BEGIN RSA PRIVATE KEY-----
MIIEowIBAAKCAQEA5ZLmMBdKkVyVmN0VhDSFGvgKp24ejHPCv+wfuf3vlU9cwKfH
R3vejleZAVRcidscfA0Jsub/Glsr0XwecagtpvTI+Fp1ik6sICOz+VW3958qaAi8
TjbUMjcDHJeSLcjr725CH5uIvhRzR+daYaJQhAcL2MEt8M9WIF6AjtDZEH9R6oM8
t5FkO0amImlnipYXNBFghmzkZzfGXXRQLw2A+u6keLcjCrn9h2BaofGIjQfYcu/3
fH4cIFR4z/soGKameqnCUz7dWmbf4tAI+8QR0VXXBKhiHDm98tPSeH994hC52Uul
rjEVcM5Uox5hazS2PK06oSc1YuFZONqeeGqj6wIDAQABAoIBADERzRHKaK3ZVEBw
QQEZGLpC+kP/TZhHxgCvv7hJhsQrSnADbJzi5RcXsiSOm5j7tILvZntO1IgVpLAK
D5fLkrZ069/pteXyGuhjuTw6DjBnXPEPrPAq2ABDse6SlzQiFgv/TTLkU74NMPbV
hIQJ5ZvSxb12zRMDviz9Bg2ApmTX6k2iPjQBnEHgKzb64IdMcEb5HE1qNt0v0lRA
sGBMZZKQWbt2m0pSbAbnB3S9GcpJkRgFFMdTaUScIWO6ICT2hBP2pw2/4M2Zrmlt
bsyWu9uswBzhvu+/pg2E66V6mji0EzDMlXqjlO5jro6t7P33t1zkd/i/ykKmtDLp
IpR94UECgYEA9Y4EIjOyaBWJ6TRQ6a/tehGPbwIOgvEiTYXRJqdU49qn/i4YZjSm
F4iibJz+JeOIQXSwa9F7gRlaspIuHgIJoer7BrITMuhr+afqMLkxK0pijul/qAbm
HdpFn8IxjpNu4/GoAENbEVy50SMST9yWh5ulEkHHftd4/NJKoJQ2PZ8CgYEA71bb
lFVh1MFclxRKECmpyoqUAzwGlMoHJy/jaBYuWG4X7rzxqDRrgPH3as6gXpRiSZ+K
5fC+wcU7dKnHtJOkBDk6J5ev2+hbwg+yq3w4+l3bPDvf2TJyXjXjRDZo12pxFD58
ybCOF6ItbIDXqT5pvo3PMjgMwu1Ycie+h6hA3jUCgYEAsq93XpQT/R2/T44cWxEE
VFG2+GacvLhP5+26ttAJPA1/Nb3BT458Vp+84iCT6GpcWpVZU/wKTXVvxIYPPRLq
g4MEzGiFBASRngiMqIv6ta/ZbHmJxXHPvmV5SLn9aezrQsA1KovZFxdMuF03FBpH
B8NBKbnoO+r8Ra2ZVKTFm60CgYAZw8Dpi/N3IsWj4eRDLyj/C8H5Qyn2NHVmq4oQ
d2rPzDI5Wg+tqs7z15hp4Ap1hAW8pTcfn7X5SBEpculzr/0VE1AGWRbuVmoiTuxN
95ZupVHnfw6O5BZZu/VWL4FDx0qbAksOrznso2G+b3RH3NcnUz69yjjddw1xZIPn
OJ6bDQKBgDUcWYu/2amU18D5vJpppUgRq2084WPUeXsaniTbmWfOC8NAn8CKLY0N
V4yGSu98apDuqEVqL0VFQEgqK+5KTvRdXXYi36XYRbbVUgV13xveq2YTvjNbPM60
QWG9YmgH7hVYGusuh5nQeS0qiIpwyws2H5mBVrGXrQ1Xb0MLWj8/
-----END RSA PRIVATE KEY-----`

// signed using the Root (rootCAPK)
var clientPubKey = `-----BEGIN CERTIFICATE-----
MIIDWDCCAkACCQCHoh4OvUySOzANBgkqhkiG9w0BAQsFADBpMQswCQYDVQQGEwJV
UzELMAkGA1UECAwCQ0ExFjAUBgNVBAcMDU1vdW50YWluIFZpZXcxITAfBgNVBAoM
GEludGVybmV0IFdpZGdpdHMgUHR5IEx0ZDESMBAGA1UEAwwJbG9jYWxob3N0MCAX
DTE4MDUxODA2NDQ0NVoYDzMwMTcwOTE4MDY0NDQ1WjBxMQswCQYDVQQGEwJVUzET
MBEGA1UECAwKQ2FsaWZvcm5pYTEWMBQGA1UEBwwNTW91bnRhaW4gVmlldzEhMB8G
A1UECgwYSW50ZXJuZXQgV2lkZ2l0cyBQdHkgTHRkMRIwEAYDVQQDDAlsb2NhbGhv
c3QwggEiMA0GCSqGSIb3DQEBAQUAA4IBDwAwggEKAoIBAQDlkuYwF0qRXJWY3RWE
NIUa+Aqnbh6Mc8K/7B+5/e+VT1zAp8dHe96OV5kBVFyJ2xx8DQmy5v8aWyvRfB5x
qC2m9Mj4WnWKTqwgI7P5Vbf3nypoCLxONtQyNwMcl5ItyOvvbkIfm4i+FHNH51ph
olCEBwvYwS3wz1YgXoCO0NkQf1Hqgzy3kWQ7RqYiaWeKlhc0EWCGbORnN8ZddFAv
DYD67qR4tyMKuf2HYFqh8YiNB9hy7/d8fhwgVHjP+ygYpqZ6qcJTPt1aZt/i0Aj7
xBHRVdcEqGIcOb3y09J4f33iELnZS6WuMRVwzlSjHmFrNLY8rTqhJzVi4Vk42p54
aqPrAgMBAAEwDQYJKoZIhvcNAQELBQADggEBAIQmlo8iCpyYggkbpfDmThBPHfy1
cZcCi/tRFoFe1ccwn2ezLMIKmW38ZebiroawwqrZgU6AP+dMxVKLMjpyLPSrpFKa
3o/LbVF7qMfH8/y2q8t7javd6rxoENH9uxLyHhauzI1iWy0whoDWBNiZrPBTBCjq
jDGZARZqGyrPeXi+RNe1cMvZCxAFy7gqEtWFLWWrp0gYNPvxkHhhQBrUcF+8T/Nf
9G4hKZSN/KAgC0CNBVuNrdyNc3l8H66BfwwL5X0+pesBYZM+MEfmBZOo+p7OWx2r
ug8tR8eSL1vGleONtFRBUVG7NbtjhBf9FhvPZcSRR10od/vWHku9E01i4xg=
-----END CERTIFICATE-----`

func truncateIfExists(filename string) error {
	if _, err := os.Stat(filename); !os.IsNotExist(err) {
		return os.Truncate(filename, 0)
	}
	return nil
}
func deleteIfExists(filename string) error {
	if _, err := os.Stat(filename); !os.IsNotExist(err) {
		return os.Remove(filename)
	}
	return nil
}

func cleanTestArtifacts(t *testing.T) {
	if err := deleteIfExists("rootca.test.pem"); err != nil {
		t.Error(err)
	}
	if err := deleteIfExists("client.test.key"); err != nil {
		t.Error(err)
	}
	if err := deleteIfExists("client.test.pem"); err != nil {
		t.Error(err)
	}
	if err := deleteIfExists("./tests/mail.example.com.key.pem"); err != nil {
		t.Error(err)
	}
	if err := deleteIfExists("./tests/mail.example.com.cert.pem"); err != nil {
		t.Error(err)
	}
	if err := deleteIfExists("./tests/different-go-guerrilla.pid"); err != nil {
		t.Error(err)
	}
	if err := deleteIfExists("./tests/go-guerrilla.pid"); err != nil {
		t.Error(err)
	}
	if err := deleteIfExists("./tests/go-guerrilla2.pid"); err != nil {
		t.Error(err)
	}
	if err := deleteIfExists("./tests/pidfile.pid"); err != nil {
		t.Error(err)
	}
	if err := deleteIfExists("./tests/pidfile2.pid"); err != nil {
		t.Error(err)
	}

	if err := truncateIfExists("./tests/testlog"); err != nil {
		t.Error(err)
	}
	if err := truncateIfExists("./tests/testlog2"); err != nil {
		t.Error(err)
	}
}

func TestTLSConfig(t *testing.T) {

	defer cleanTestArtifacts(t)
	if err := os.WriteFile("rootca.test.pem", []byte(rootCAPK), 0644); err != nil {
		t.Fatal("couldn't create rootca.test.pem file.", err)
		return
	}
	if err := os.WriteFile("client.test.key", []byte(clientPrvKey), 0644); err != nil {
		t.Fatal("couldn't create client.test.key file.", err)
		return
	}
	if err := os.WriteFile("client.test.pem", []byte(clientPubKey), 0644); err != nil {
		t.Fatal("couldn't create client.test.pem file.", err)
		return
	}

	s := server{}
	s.setConfig(&ServerConfig{
		TLS: ServerTLSConfig{
			StartTLSOn:     true,
			PrivateKeyFile: "client.test.key",
			PublicKeyFile:  "client.test.pem",
			RootCAs:        "rootca.test.pem",
			ClientAuthType: "NoClientCert",
			Curves:         []string{"P521", "P384"},
			Ciphers:        []string{"TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384", "TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA"},
			Protocols:      []string{"tls1.0", "tls1.2"},
		},
	})
	if err := s.configureTLS(); err != nil {
		t.Error(err)
	}

	c := s.tlsConfigStore.Load().(*tls.Config)

	if len(c.CurvePreferences) != 2 {
		t.Error("c.CurvePreferences should have two elements")
	} else if c.CurvePreferences[0] != tls.CurveP521 && c.CurvePreferences[1] != tls.CurveP384 {
		t.Error("c.CurvePreferences curves not setup")
	}
	// root_cas_file holds the CAs that client certificates are verified against.
	// On a server that is ClientCAs; RootCAs is what a client verifies servers with.
	if c.ClientCAs == nil {
		t.Fatal("c.ClientCAs not set from root_cas_file")
	}
	if !strings.Contains(string(c.ClientCAs.Subjects()[0]), "Mountain View") {
		t.Error("c.ClientCAs not correctly set")
	}
	if c.RootCAs != nil {
		t.Error("c.RootCAs should not be set on a server")
	}
	if c.ClientAuth != tls.NoClientCert {
		t.Error("c.ClientAuth should be tls.NoClientCert")
	}

	if len(c.CipherSuites) != 2 {
		t.Error("c.CipherSuites length should be 2")
	}

	if c.CipherSuites[0] != tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384 && c.CipherSuites[1] != tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA {
		t.Error("c.CipherSuites not correctly set ")
	}

	if c.MinVersion != tls.VersionTLS10 {
		t.Error("c.MinVersion should be tls.VersionTLS10")
	}

	if c.MaxVersion != tls.VersionTLS12 {
		t.Error("c.MinVersion should be tls.VersionTLS10")
	}

	if c.PreferServerCipherSuites != false {
		t.Error("PreferServerCipherSuites should be false")
	}

}

func TestHandleClient(t *testing.T) {
	var mainlog log.Logger
	var logOpenError error
	defer cleanTestArtifacts(t)
	sc := getMockServerConfig()
	mainlog, logOpenError = log.GetLogger(sc.LogFile, "debug")
	if logOpenError != nil {
		mainlog.WithError(logOpenError).Errorf("Failed creating a logger for mock conn [%s]", sc.ListenInterface)
	}
	conn, server := getMockServerConn(sc, t)
	// call the serve.handleClient() func in a goroutine.
	client := NewClient(conn.Server, 1, mainlog, mail.NewPool(5))
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		server.handleClient(client)
		wg.Done()
	}()
	// Wait for the greeting from the server
	r := textproto.NewReader(bufio.NewReader(conn.Client))
	line, _ := r.ReadLine()
	//	fmt.Println(line)
	w := textproto.NewWriter(bufio.NewWriter(conn.Client))
	if err := w.PrintfLine("HELO test.test.com"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	//fmt.Println(line)
	if err := w.PrintfLine("QUIT"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	//fmt.Println("line is:", line)
	expected := "221 2.0.0 Bye"
	if strings.Index(line, expected) != 0 {
		t.Error("expected", expected, "but got:", line)
	}
	wg.Wait() // wait for handleClient to exit
}

func TestGithubIssue197(t *testing.T) {
	var mainlog log.Logger
	var logOpenError error
	defer cleanTestArtifacts(t)
	sc := getMockServerConfig()
	mainlog, logOpenError = log.GetLogger(sc.LogFile, "debug")
	if logOpenError != nil {
		mainlog.WithError(logOpenError).Errorf("Failed creating a logger for mock conn [%s]", sc.ListenInterface)
	}
	conn, server := getMockServerConn(sc, t)
	server.backend().Start()
	// we assume that 1.1.1.1 is a domain (ip-literal syntax is incorrect)
	// [2001:DB8::FF00:42:8329] is an address literal
	server.setAllowedHosts([]string{"1.1.1.1", "[2001:DB8::FF00:42:8329]"})

	client := NewClient(conn.Server, 1, mainlog, mail.NewPool(5))
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		server.handleClient(client)
		wg.Done()
	}()
	// Wait for the greeting from the server
	r := textproto.NewReader(bufio.NewReader(conn.Client))
	line, _ := r.ReadLine()
	//	fmt.Println(line)
	w := textproto.NewWriter(bufio.NewWriter(conn.Client))
	if err := w.PrintfLine("HELO test.test.com"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	// RCPT is only accepted inside a transaction
	if err := w.PrintfLine("MAIL FROM:<test@example.com>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	// Case 1
	if err := w.PrintfLine("rcpt to: <hi@[1.1.1.1]>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	if client.parser.IP == nil {
		t.Error("[1.1.1.1] not parsed as address-liteal")
	}

	// case 2, should be parsed as domain
	if err := w.PrintfLine("rcpt to: <hi@1.1.1.1>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	if client.parser.IP != nil {
		t.Error("1.1.1.1 should not be parsed as an IP (syntax requires IP addresses to be in braces, eg <hi@[1.1.1.1]>")
	}

	// case 3
	// prefix ipv6 is case insensitive
	if err := w.PrintfLine("rcpt to: <hi@[ipv6:2001:DB8::FF00:42:8329]>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	if client.parser.IP == nil {
		t.Error("[ipv6:2001:DB8::FF00:42:8329] should be parsed as an address-literal, it wasnt")
	}

	// case 4
	if err := w.PrintfLine("rcpt to: <hi@[IPv6:2001:0db8:0000:0000:0000:ff00:0042:8329]>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	if client.parser.Domain != "2001:DB8::FF00:42:8329" && client.parser.IP == nil {
		t.Error("[IPv6:2001:0db8:0000:0000:0000:ff00:0042:8329] is same as 2001:DB8::FF00:42:8329, lol")
	}

	if err := w.PrintfLine("QUIT"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	//fmt.Println("line is:", line)
	expected := "221 2.0.0 Bye"
	if strings.Index(line, expected) != 0 {
		t.Error("expected", expected, "but got:", line)
	}
	wg.Wait() // wait for handleClient to exit
}

var githubIssue198data string

var customBackend = func() backends.Decorator {
	return func(p backends.Processor) backends.Processor {
		return backends.ProcessWith(
			func(e *mail.Envelope, task backends.SelectTask) (backends.Result, error) {
				if task == backends.TaskSaveMail {
					githubIssue198data = e.DeliveryHeader + e.Data.String()
				}
				return p.Process(e, task)
			})
	}
}

// TestGithubIssue198 is an interesting test because it shows how to do an integration test for
// a backend using a custom backend.
func TestGithubIssue198(t *testing.T) {
	var mainlog log.Logger
	var logOpenError error
	defer cleanTestArtifacts(t)
	sc := getMockServerConfig()
	mainlog, logOpenError = log.GetLogger(sc.LogFile, "debug")

	backends.Svc.AddProcessor("custom", customBackend)

	if logOpenError != nil {
		mainlog.WithError(logOpenError).Errorf("Failed creating a logger for mock conn [%s]", sc.ListenInterface)
	}
	conn, server := getMockServerConn(sc, t)
	be, err := backends.New(map[string]interface{}{
		"save_process": "HeadersParser|Header|custom", "primary_mail_host": "example.com"},
		mainlog)
	if err != nil {
		t.Error(err)
		return
	}
	server.setBackend(be)
	if err := server.backend().Start(); err != nil {
		t.Error(err)
		return
	}

	server.setAllowedHosts([]string{"1.1.1.1", "[2001:DB8::FF00:42:8329]"})

	client := NewClient(conn.Server, 1, mainlog, mail.NewPool(5))
	client.RemoteIP = "127.0.0.1"

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		server.handleClient(client)
		wg.Done()
	}()
	// Wait for the greeting from the server
	r := textproto.NewReader(bufio.NewReader(conn.Client))
	line, _ := r.ReadLine()

	w := textproto.NewWriter(bufio.NewWriter(conn.Client))
	// Test with HELO greeting
	line = sendMessage("HELO", true, w, t, line, r, err, client)
	if !strings.Contains(githubIssue198data, " SMTPS ") {
		t.Error("'with SMTPS' not present")
	}

	if !strings.Contains(githubIssue198data, "from 127.0.0.1") {
		t.Error("'from 127.0.0.1' not present")
	}

	/////////////////////
	if err := w.PrintfLine("RSET"); err != nil {
		t.Error(err)
	}
	// Test with EHLO
	line, _ = r.ReadLine()
	line = sendMessage("EHLO", true, w, t, line, r, err, client)
	if !strings.Contains(githubIssue198data, " ESMTPS ") {
		t.Error("'with ESMTPS' not present")
	}
	/////////////////////

	if err := w.PrintfLine("RSET"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	// Test with EHLO & no TLS

	line = sendMessage("EHLO", false, w, t, line, r, err, client)

	/////////////////////

	if !strings.Contains(githubIssue198data, " ESMTP ") {
		t.Error("'with ESTMP' not present")
	}

	if err := w.PrintfLine("QUIT"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	expected := "221 2.0.0 Bye"
	if strings.Index(line, expected) != 0 {
		t.Error("expected", expected, "but got:", line)
	}
	wg.Wait() // wait for handleClient to exit
}

func sendMessage(greet string, TLS bool, w *textproto.Writer, t *testing.T, line string, r *textproto.Reader, err error, client *client) string {
	if err := w.PrintfLine("%s test.test.com", greet); err != nil {
		t.Error(err)
	}
	for {
		line, _ = r.ReadLine()
		if strings.Index(line, "250 ") == 0 {
			break
		}
		if strings.Index(line, "250") != 0 {
			t.Error(err)
		}
	}

	if err := w.PrintfLine("MAIL FROM: test@example.com>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	if err := w.PrintfLine("RCPT TO: <hi@[ipv6:2001:DB8::FF00:42:8329]>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	client.Hashes = append(client.Hashes, "abcdef1526777763")
	client.TLS = TLS
	if err := w.PrintfLine("DATA"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	if err := w.PrintfLine("Subject: Test subject\r\n\r\nHello Sir,\nThis is a test.\r\n."); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	return line
}

func TestGithubIssue199(t *testing.T) {
	var mainlog log.Logger
	var logOpenError error
	defer cleanTestArtifacts(t)
	sc := getMockServerConfig()
	mainlog, logOpenError = log.GetLogger(sc.LogFile, "debug")
	if logOpenError != nil {
		mainlog.WithError(logOpenError).Errorf("Failed creating a logger for mock conn [%s]", sc.ListenInterface)
	}
	conn, server := getMockServerConn(sc, t)
	server.backend().Start()

	server.setAllowedHosts([]string{"inbox.example", "fake.com", "[1.1.1.1]", "[2001:db8::8a2e:370:7334]", "saggydimes.test.com"})

	client := NewClient(conn.Server, 1, mainlog, mail.NewPool(5))
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		server.handleClient(client)
		wg.Done()
	}()
	// Wait for the greeting from the server
	r := textproto.NewReader(bufio.NewReader(conn.Client))
	line, _ := r.ReadLine()
	//	fmt.Println(line)
	w := textproto.NewWriter(bufio.NewWriter(conn.Client))
	if err := w.PrintfLine("HELO test"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	// case 1
	if err := w.PrintfLine(
		"MAIL FROM: <\"  yo-- man wazz'''up? surprise surprise, this is POSSIBLE@fake.com \"@example.com>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	// [SPACE][SPACE]yo--[SPACE]man[SPACE]wazz'''up?[SPACE]surprise[SPACE]surprise,[SPACE]this[SPACE]is[SPACE]POSSIBLE@fake.com[SPACE]
	if client.parser.LocalPart != "  yo-- man wazz'''up? surprise surprise, this is POSSIBLE@fake.com " {
		t.Error("expecting local part: [  yo-- man wazz'''up? surprise surprise, this is POSSIBLE@fake.com ], got client.parser.LocalPart")
	}
	if !client.parser.LocalPartQuotes {
		t.Error("was expecting client.parser.LocalPartQuotes true, got false")
	}
	// from should just as above but without angle brackets <>
	if from := client.MailFrom.String(); from != "\"  yo-- man wazz'''up? surprise surprise, this is POSSIBLE@fake.com \"@example.com" {
		t.Error("mail from was:", from)
	}
	if line != "250 2.1.0 OK" {
		t.Error("line did not have: 250 2.1.0 OK, got", line)
	}

	if err := w.PrintfLine("RSET"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	// case 2, address literal mailboxes
	if err := w.PrintfLine("MAIL FROM: <hi@[1.1.1.1]>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	// stringer should be aware its an ip and return the host part in angle brackets
	if from := client.MailFrom.String(); from != "hi@[1.1.1.1]" {
		t.Error("mail from was:", from)
	}

	if err := w.PrintfLine("RSET"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	// case 3

	if err := w.PrintfLine("MAIL FROM: <hi@[IPv6:2001:0db8:0000:0000:0000:8a2e:0370:7334]>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	// stringer should be aware its an ip and return the host part in angle brackets, and ipv6 should be normalized
	if from := client.MailFrom.String(); from != "hi@[2001:db8::8a2e:370:7334]" {
		t.Error("mail from was:", from)
	}

	if err := w.PrintfLine("RSET"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	// case 4
	// rcpt to: <hi@[IPv6:2001:0db8:0000:0000:0000:ff00:0042:8329]>

	if err := w.PrintfLine("MAIL FROM: <>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	if err := w.PrintfLine("RCPT TO: <Postmaster>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	// stringer should return an empty string
	if from := client.MailFrom.String(); from != "" {
		t.Error("mail from was:", from)
	}

	// note here the saggydimes.test.com was added because no host was specified in the RCPT TO command
	if rcpt := client.RcptTo[0].String(); rcpt != "postmaster@saggydimes.test.com" {
		t.Error("mail from was:", rcpt)
	}

	// additional cases

	/*
		user part:
		" al\ph\a "@inbox.example should be " alpha "@inbox.example.
		"alpha"@inbox.example should be alpha@inbox.example.
		"alp\h\a"@inbox.example should be alpha@inbox.example.
	*/

	if err := w.PrintfLine("RSET"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	// RSET ended the transaction, RCPT needs a new one
	if err := w.PrintfLine("MAIL FROM:<>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	if err := w.PrintfLine("RCPT TO: <\" al\\ph\\a \"@inbox.example>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	if client.RcptTo[0].User != " alpha " {
		t.Error(client.RcptTo[0].User)
	}

	// the unnecessary \\ should be removed
	if rcpt := client.RcptTo[0].String(); rcpt != "\" alpha \"@inbox.example" {
		t.Error(rcpt)
	}

	if err := w.PrintfLine("RSET"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	// RSET ended the transaction, RCPT needs a new one
	if err := w.PrintfLine("MAIL FROM:<>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	if err := w.PrintfLine("RCPT TO: <\"alpha\"@inbox.example>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	// we don't need to quote, so stringer should return without the quotes
	if rcpt := client.RcptTo[0].String(); rcpt != "alpha@inbox.example" {
		t.Error(rcpt)
	}

	if err := w.PrintfLine("RSET"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	// RSET ended the transaction, RCPT needs a new one
	if err := w.PrintfLine("MAIL FROM:<>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	if err := w.PrintfLine("RCPT TO: <\"a\\l\\pha\"@inbox.example>"); err != nil {
		t.Error(err)
	}

	line, _ = r.ReadLine()

	// we don't need to quote, so stringer should return without the quotes
	if rcpt := client.RcptTo[0].String(); rcpt != "alpha@inbox.example" {
		t.Error(rcpt)
	}

	if err := w.PrintfLine("QUIT"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	wg.Wait() // wait for handleClient to exit
}

func TestGithubIssue200(t *testing.T) {
	var mainlog log.Logger
	var logOpenError error
	defer cleanTestArtifacts(t)
	sc := getMockServerConfig()
	mainlog, logOpenError = log.GetLogger(sc.LogFile, "debug")
	if logOpenError != nil {
		mainlog.WithError(logOpenError).Errorf("Failed creating a logger for mock conn [%s]", sc.ListenInterface)
	}
	conn, server := getMockServerConn(sc, t)
	server.backend().Start()
	server.setAllowedHosts([]string{"1.1.1.1", "[2001:DB8::FF00:42:8329]"})

	client := NewClient(conn.Server, 1, mainlog, mail.NewPool(5))
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		server.handleClient(client)
		wg.Done()
	}()
	// Wait for the greeting from the server
	r := textproto.NewReader(bufio.NewReader(conn.Client))
	line, _ := r.ReadLine()
	//	fmt.Println(line)
	w := textproto.NewWriter(bufio.NewWriter(conn.Client))
	if err := w.PrintfLine("HELO test\"><script>alert('hi')</script>test.com"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	if line != "550 5.5.2 Syntax error" {
		t.Error("line expected to be: 550 5.5.2 Syntax error, got", line)
	}

	if err := w.PrintfLine("HELO test.com"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	if !strings.Contains(line, "250") {
		t.Error("line did not have 250 code, got", line)
	}
	if err := w.PrintfLine("QUIT"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	//fmt.Println("line is:", line)
	expected := "221 2.0.0 Bye"
	if strings.Index(line, expected) != 0 {
		t.Error("expected", expected, "but got:", line)
	}
	wg.Wait() // wait for handleClient to exit
}

func TestGithubIssue201(t *testing.T) {
	var mainlog log.Logger
	var logOpenError error
	defer cleanTestArtifacts(t)
	sc := getMockServerConfig()
	mainlog, logOpenError = log.GetLogger(sc.LogFile, "debug")
	if logOpenError != nil {
		mainlog.WithError(logOpenError).Errorf("Failed creating a logger for mock conn [%s]", sc.ListenInterface)
	}
	conn, server := getMockServerConn(sc, t)
	server.backend().Start()
	// note that saggydimes.test.com is the hostname of the server, it comes form the config
	// it will be used for rcpt to:<postmaster> which does not specify a host
	server.setAllowedHosts([]string{"a.com", "saggydimes.test.com"})

	client := NewClient(conn.Server, 1, mainlog, mail.NewPool(5))
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		server.handleClient(client)
		wg.Done()
	}()
	// Wait for the greeting from the server
	r := textproto.NewReader(bufio.NewReader(conn.Client))
	line, _ := r.ReadLine()
	//	fmt.Println(line)
	w := textproto.NewWriter(bufio.NewWriter(conn.Client))
	if err := w.PrintfLine("HELO test"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	// RCPT is only accepted inside a transaction
	if err := w.PrintfLine("MAIL FROM:<test@example.com>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()

	// case 1
	if err := w.PrintfLine("RCPT TO: <postMaStER@a.com>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	if line != "250 2.1.5 OK" {
		t.Error("line did not have: 250 2.1.5 OK, got", line)
	}
	// case 2
	if err := w.PrintfLine("RCPT TO: <Postmaster@not-a.com>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	if line != "454 4.1.1 Error: Relay access denied: not-a.com" {
		t.Error("line is not:454 4.1.1 Error: Relay access denied: not-a.com, got", line)
	}
	// case 3 (no host specified)

	if err := w.PrintfLine("RCPT TO: <poSTmAsteR>"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	if line != "250 2.1.5 OK" {
		t.Error("line is not:[250 2.1.5 OK], got", line)
	}

	// case 4
	if err := w.PrintfLine("RCPT TO: <\"po\\ST\\mAs\\t\\eR\">"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	if line != "250 2.1.5 OK" {
		t.Error("line is not:[250 2.1.5 OK], got", line)
	}
	// the local part should be just "postmaster" (normalized)
	if client.parser.LocalPart != "postmaster" {
		t.Error("client.parser.LocalPart was not postmaster, got:", client.parser.LocalPart)
	}

	if client.parser.LocalPartQuotes {
		t.Error("client.parser.LocalPartQuotes was true, expecting false")
	}

	if err := w.PrintfLine("QUIT"); err != nil {
		t.Error(err)
	}
	line, _ = r.ReadLine()
	//fmt.Println("line is:", line)
	expected := "221 2.0.0 Bye"
	if strings.Index(line, expected) != 0 {
		t.Error("expected", expected, "but got:", line)
	}
	wg.Wait() // wait for handleClient to exit
}

// xclientSession starts handleClient on a mock connection, consumes the greeting
// and returns the client side of the conversation. remoteIP, when set, overrides
// the peer address the server believes it is talking to (the mock connection has
// no real TCP address).
func xclientSession(t *testing.T, sc *ServerConfig, remoteIP string) (*textproto.Writer, *textproto.Reader, *client, *sync.WaitGroup) {
	t.Helper()
	mainlog, logOpenError := log.GetLogger(sc.LogFile, "debug")
	if logOpenError != nil {
		mainlog.WithError(logOpenError).Errorf("Failed creating a logger for mock conn [%s]", sc.ListenInterface)
	}
	conn, server := getMockServerConn(sc, t)
	client := NewClient(conn.Server, 1, mainlog, mail.NewPool(5))
	if remoteIP != "" {
		client.RemoteIP = remoteIP
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		server.handleClient(client)
		wg.Done()
	}()
	r := textproto.NewReader(bufio.NewReader(conn.Client))
	w := textproto.NewWriter(bufio.NewWriter(conn.Client))
	if _, err := r.ReadLine(); err != nil {
		t.Fatal("no greeting from server:", err)
	}
	return w, r, client, &wg
}

// smtpCmd sends one command line and returns the server's single-line reply.
func smtpCmd(t *testing.T, w *textproto.Writer, r *textproto.Reader, cmd string) string {
	t.Helper()
	if err := w.PrintfLine("%s", cmd); err != nil {
		t.Fatal(err)
	}
	line, err := r.ReadLine()
	if err != nil {
		t.Fatalf("no reply to %q: %v", cmd, err)
	}
	return line
}

func xclientQuit(t *testing.T, w *textproto.Writer, r *textproto.Reader, wg *sync.WaitGroup) {
	t.Helper()
	smtpCmd(t, w, r, "QUIT")
	wg.Wait()
}

// A well-formed XCLIENT from the proxy replaces the peer address and HELO once;
// a second XCLIENT in the same session is refused and changes nothing.
// https://github.com/phires/go-guerrilla/security/advisories/GHSA-3rjp-h4r9-4r6p
func TestXClient(t *testing.T) {
	defer cleanTestArtifacts(t)
	sc := getMockServerConfig()
	sc.XClientOn = true
	w, r, client, wg := xclientSession(t, sc, "")

	if line := smtpCmd(t, w, r, "HELO proxy.test.com"); !strings.HasPrefix(line, "250") {
		t.Fatal("expected 250 to HELO, got:", line)
	}
	line := smtpCmd(t, w, r, "XCLIENT ADDR=212.96.64.216 NAME=[UNAVAILABLE] HELO=client.example.net PROTO=ESMTP")
	if !strings.HasPrefix(line, "250 2.1.0 OK") {
		t.Error("expected 250 2.1.0 OK, got:", line)
	}
	if client.RemoteIP != "212.96.64.216" {
		t.Error("client.RemoteIP should be 212.96.64.216, but got:", client.RemoteIP)
	}
	if client.Helo != "client.example.net" {
		t.Error("client.Helo should be client.example.net, but got:", client.Helo)
	}

	line = smtpCmd(t, w, r, "XCLIENT ADDR=1.2.3.5 HELO=other.example.net")
	if !strings.HasPrefix(line, "503 5.5.1 ") {
		t.Error("expected 503 5.5.1 for a second XCLIENT, got:", line)
	}
	if client.RemoteIP != "212.96.64.216" {
		t.Error("second XCLIENT must not change RemoteIP, but got:", client.RemoteIP)
	}
	if client.Helo != "client.example.net" {
		t.Error("second XCLIENT must not change Helo, but got:", client.Helo)
	}
	xclientQuit(t, w, r, wg)
}

// Attributes we do not use, malformed tokens and the bare verb (GHSA-hghq-53p7-c582)
// are accepted and leave the session untouched.
func TestXClientIgnoredAttributes(t *testing.T) {
	for _, cmd := range []string{
		"XCLIENT",
		"XCLIENT c",
		"XCLIENT NAME=proxy.example.net PORT=4711 PROTO=ESMTP LOGIN=bob",
		"XCLIENT ADDR=[UNAVAILABLE] HELO=[TEMPUNAVAIL]",
	} {
		t.Run(cmd, func(t *testing.T) {
			defer cleanTestArtifacts(t)
			sc := getMockServerConfig()
			sc.XClientOn = true
			w, r, client, wg := xclientSession(t, sc, "192.0.2.10")

			if line := smtpCmd(t, w, r, cmd); !strings.HasPrefix(line, "250 2.1.0 OK") {
				t.Error("expected 250 2.1.0 OK, got:", line)
			}
			if client.RemoteIP != "192.0.2.10" {
				t.Error("RemoteIP must be unchanged, but got:", client.RemoteIP)
			}
			if client.Helo != "" {
				t.Error("Helo must be unchanged, but got:", client.Helo)
			}
			xclientQuit(t, w, r, wg)
		})
	}
}

// ADDR must be an IP address. Nothing from a rejected command is applied, not
// even attributes that were valid on their own.
func TestXClientInvalidAddr(t *testing.T) {
	for _, addr := range []string{
		"not-an-ip-at-all",
		"",
		"1.2.3.4.5",
		"999.1.1.1",
		"[1.2.3.4]",
		"1.2.3.4;x",
		"IPV6:1.2.3.4",
		"IPV6:",
	} {
		t.Run(addr, func(t *testing.T) {
			defer cleanTestArtifacts(t)
			sc := getMockServerConfig()
			sc.XClientOn = true
			w, r, client, wg := xclientSession(t, sc, "192.0.2.10")

			line := smtpCmd(t, w, r, "XCLIENT HELO=client.example.net ADDR="+addr)
			if !strings.HasPrefix(line, "550 5.5.2 ") {
				t.Error("expected 550 5.5.2, got:", line)
			}
			if client.RemoteIP != "192.0.2.10" {
				t.Error("RemoteIP must be unchanged, but got:", client.RemoteIP)
			}
			if client.Helo != "" {
				t.Error("Helo must be unchanged after a rejected XCLIENT, but got:", client.Helo)
			}
			xclientQuit(t, w, r, wg)
		})
	}
}

// HELO goes through the same rfc5321 parser as the HELO/EHLO commands.
func TestXClientInvalidHelo(t *testing.T) {
	for _, helo := range []string{
		"-bad.example.net",
		"a..b",
		"client.example.net.",
		"[not-an-ip]",
		"",
	} {
		t.Run(helo, func(t *testing.T) {
			defer cleanTestArtifacts(t)
			sc := getMockServerConfig()
			sc.XClientOn = true
			w, r, client, wg := xclientSession(t, sc, "192.0.2.10")

			line := smtpCmd(t, w, r, "XCLIENT ADDR=203.0.113.9 HELO="+helo)
			if !strings.HasPrefix(line, "550 5.5.2 ") {
				t.Error("expected 550 5.5.2, got:", line)
			}
			if client.RemoteIP != "192.0.2.10" {
				t.Error("RemoteIP must be unchanged after a rejected XCLIENT, but got:", client.RemoteIP)
			}
			if client.Helo != "" {
				t.Error("Helo must be unchanged, but got:", client.Helo)
			}
			xclientQuit(t, w, r, wg)
		})
	}
}

// ADDR is stored in canonical form; the IPV6: prefix from the XCLIENT spec, as
// sent by nginx, is accepted, as are address literals in HELO.
func TestXClientAddrForms(t *testing.T) {
	cases := []struct {
		attrs    string
		remoteIP string
		helo     string
	}{
		{"ADDR=IPV6:2001:db8::1", "2001:db8::1", ""},
		{"ADDR=ipv6:2001:DB8:0:0:0:0:0:1", "2001:db8::1", ""},
		{"ADDR=2001:db8::1", "2001:db8::1", ""},
		{"ADDR=::ffff:198.51.100.7", "198.51.100.7", ""},
		{"ADDR=fe80::1%eth0", "fe80::1", ""},
		{"ADDR=203.0.113.9 HELO=[203.0.113.9]", "203.0.113.9", "203.0.113.9"},
		{"ADDR=203.0.113.9 HELO=[IPv6:2001:db8::1]", "203.0.113.9", "2001:db8::1"},
		{"addr=203.0.113.9 helo=Client.Example.NET", "203.0.113.9", "Client.Example.NET"},
	}
	for _, c := range cases {
		t.Run(c.attrs, func(t *testing.T) {
			defer cleanTestArtifacts(t)
			sc := getMockServerConfig()
			sc.XClientOn = true
			w, r, client, wg := xclientSession(t, sc, "192.0.2.10")

			if line := smtpCmd(t, w, r, "XCLIENT "+c.attrs); !strings.HasPrefix(line, "250 2.1.0 OK") {
				t.Error("expected 250 2.1.0 OK, got:", line)
			}
			if client.RemoteIP != c.remoteIP {
				t.Errorf("RemoteIP: want %q, got %q", c.remoteIP, client.RemoteIP)
			}
			if client.Helo != c.helo {
				t.Errorf("Helo: want %q, got %q", c.helo, client.Helo)
			}
			xclientQuit(t, w, r, wg)
		})
	}
}

// XCLIENT is refused once a mail transaction has started, and the refusal uses
// up the session's single XCLIENT, so RSET does not reopen the window.
func TestXClientInTransaction(t *testing.T) {
	defer cleanTestArtifacts(t)
	sc := getMockServerConfig()
	sc.XClientOn = true
	w, r, client, wg := xclientSession(t, sc, "192.0.2.10")

	if line := smtpCmd(t, w, r, "HELO proxy.test.com"); !strings.HasPrefix(line, "250") {
		t.Fatal("expected 250 to HELO, got:", line)
	}
	// a transaction starts with MAIL FROM; no backend is running in this test, so stop there
	if line := smtpCmd(t, w, r, "MAIL FROM:<sender@test.com>"); !strings.HasPrefix(line, "250") {
		t.Fatal("expected 250 to MAIL FROM, got:", line)
	}
	if line := smtpCmd(t, w, r, "XCLIENT ADDR=203.0.113.9 HELO=evil.example.net"); !strings.HasPrefix(line, "503 5.5.1 ") {
		t.Error("expected 503 5.5.1 for XCLIENT inside a transaction, got:", line)
	}
	if client.RemoteIP != "192.0.2.10" {
		t.Error("RemoteIP must be unchanged, but got:", client.RemoteIP)
	}
	if client.Helo != "proxy.test.com" {
		t.Error("Helo must be unchanged, but got:", client.Helo)
	}
	if line := smtpCmd(t, w, r, "RSET"); !strings.HasPrefix(line, "250") {
		t.Fatal("expected 250 to RSET, got:", line)
	}
	if line := smtpCmd(t, w, r, "XCLIENT ADDR=203.0.113.9"); !strings.HasPrefix(line, "503 5.5.1 ") {
		t.Error("expected 503 5.5.1 for XCLIENT after the session's XCLIENT was used, got:", line)
	}
	if client.RemoteIP != "192.0.2.10" {
		t.Error("RemoteIP must be unchanged, but got:", client.RemoteIP)
	}
	xclientQuit(t, w, r, wg)
}

// Only peers listed in XClientAuthorizedHosts may use XCLIENT. An empty list
// keeps the pre-existing behaviour of trusting every peer.
func TestXClientAuthorizedHosts(t *testing.T) {
	cases := []struct {
		name  string
		peer  string
		hosts []string
		reply string
	}{
		{"empty list allows any peer", "203.0.113.50", nil, "250 2.1.0 OK"},
		{"peer listed as address", "10.0.0.5", []string{"10.0.0.5"}, "250 2.1.0 OK"},
		{"peer inside network", "10.1.2.3", []string{"192.0.2.1", "10.0.0.0/8"}, "250 2.1.0 OK"},
		{"ipv6 peer inside network", "2001:db8::10", []string{"2001:db8::/32"}, "250 2.1.0 OK"},
		// the documented way to keep authorizing every peer once an empty list
		// stops doing that
		{"every peer listed on purpose", "203.0.113.50", []string{"0.0.0.0/0", "::/0"}, "250 2.1.0 OK"},
		{"peer not listed", "203.0.113.50", []string{"10.0.0.0/8", "192.0.2.1"}, "550 5.7.0 "},
		{"ipv4 peer does not match ipv6 network", "10.0.0.5", []string{"2001:db8::/32"}, "550 5.7.0 "},
		{"peer without a parseable address", "tcp", []string{"10.0.0.0/8"}, "550 5.7.0 "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defer cleanTestArtifacts(t)
			sc := getMockServerConfig()
			sc.XClientOn = true
			sc.XClientAuthorizedHosts = c.hosts
			w, r, client, wg := xclientSession(t, sc, c.peer)

			line := smtpCmd(t, w, r, "XCLIENT ADDR=198.51.100.7 HELO=client.example.net")
			if !strings.HasPrefix(line, c.reply) {
				t.Errorf("expected %q, got %q", c.reply, line)
			}
			if strings.HasPrefix(c.reply, "250") {
				if client.RemoteIP != "198.51.100.7" {
					t.Error("RemoteIP should be 198.51.100.7, but got:", client.RemoteIP)
				}
			} else if client.RemoteIP != c.peer {
				t.Error("RemoteIP must be unchanged for an unauthorized peer, but got:", client.RemoteIP)
			}
			xclientQuit(t, w, r, wg)
		})
	}
}

func TestProxy(t *testing.T) {
	var mainlog log.Logger
	var logOpenError error
	defer cleanTestArtifacts(t)
	sc := getMockServerConfig()
	sc.ProxyOn = true
	mainlog, logOpenError = log.GetLogger(sc.LogFile, "debug")
	if logOpenError != nil {
		mainlog.WithError(logOpenError).Errorf("Failed creating a logger for mock conn [%s]", sc.ListenInterface)
	}
	conn, server := getMockServerConn(sc, t)
	// call the serve.handleClient() func in a goroutine.
	client := NewClient(conn.Server, 1, mainlog, mail.NewPool(5))
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		server.handleClient(client)
		wg.Done()
	}()

	w := textproto.NewWriter(bufio.NewWriter(conn.Client))
	r := textproto.NewReader(bufio.NewReader(conn.Client))

	// PROXY header is sent before anything else
	if err := w.PrintfLine("PROXY TCP4 1.2.3.4 127.0.0.1 12345 25"); err != nil {
		t.Error(err)
	}

	// Wait for the greeting from the server
	line, err := r.ReadLine()
	if err != nil {
		t.Error("Got an error after sending PROXY header:", err)
	} else if !strings.HasPrefix(line, "220") {
		t.Error("Expected a 220 response, got:", line)
	}

	if client.RemoteIP != "1.2.3.4" {
		t.Error("client.RemoteIP should be 1.2.3.4, but got:", client.RemoteIP)
	}

	// Ensure the server doesn't allow multiple PROXY headers
	// https://github.com/phires/go-guerrilla/security/advisories/GHSA-c2c3-pqw5-5p7c
	if err = w.PrintfLine("PROXY TCP4 1.2.3.5 127.0.0.1 12345 25"); err != nil {
		t.Error(err)
	}
	if line, err = r.ReadLine(); err != nil {
		t.Error(err)
	}
	if !strings.HasPrefix(line, "554 5.5.1 ") {
		t.Error("Expected a 554 5.5.1 response, got:", line)
	}

	if err = w.PrintfLine("QUIT"); err != nil {
		t.Error(err)
	}
	_, _ = r.ReadLine()
	wg.Wait() // wait for handleClient to exit
}

// proxySession starts a session on a proxyon server. peer is the address at the
// other end of the socket, header the PROXY header that it sends first. The
// session's greeting is returned, or the error from waiting for it.
func proxySession(t *testing.T, sc *ServerConfig, peer string, header string) (*textproto.Writer, *textproto.Reader, *client, *sync.WaitGroup, string, error) {
	t.Helper()
	mainlog, logOpenError := log.GetLogger(sc.LogFile, "debug")
	if logOpenError != nil {
		mainlog.WithError(logOpenError).Errorf("Failed creating a logger for mock conn [%s]", sc.ListenInterface)
	}
	conn, server := getMockServerConn(sc, t)
	client := NewClient(conn.Server, 1, mainlog, mail.NewPool(5))
	client.RemoteIP = peer
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		server.handleClient(client)
		wg.Done()
	}()
	w := textproto.NewWriter(bufio.NewWriter(conn.Client))
	r := textproto.NewReader(bufio.NewReader(conn.Client))
	// the write fails when the server hangs up without reading the header, which
	// is what an unauthorized peer gets - the missing greeting tells the caller
	_ = w.PrintfLine("%s", header)
	greeting, err := r.ReadLine()
	return w, r, client, &wg, greeting, err
}

// Only peers listed in ProxyAuthorizedHosts may send a PROXY header: the header
// replaces the client's address with whatever the peer claims. A connection from
// any other peer is closed before the header is read. An empty list keeps the
// pre-existing behaviour of taking the header from every peer.
func TestProxyAuthorizedHosts(t *testing.T) {
	cases := []struct {
		name     string
		peer     string
		hosts    []string
		accepted bool
	}{
		{"empty list allows any peer", "203.0.113.50", nil, true},
		{"peer listed as address", "10.0.0.5", []string{"10.0.0.5"}, true},
		{"peer inside network", "10.1.2.3", []string{"192.0.2.1", "10.0.0.0/8"}, true},
		{"ipv6 peer inside network", "2001:db8::10", []string{"2001:db8::/32"}, true},
		// the documented way to keep authorizing every peer once an empty list
		// stops doing that
		{"every ipv4 peer listed on purpose", "203.0.113.50", []string{"0.0.0.0/0", "::/0"}, true},
		{"every ipv6 peer listed on purpose", "2001:db8::10", []string{"0.0.0.0/0", "::/0"}, true},
		{"peer not listed", "203.0.113.50", []string{"10.0.0.0/8", "192.0.2.1"}, false},
		{"ipv4 peer does not match ipv6 network", "10.0.0.5", []string{"2001:db8::/32"}, false},
		{"peer without a parseable address", "tcp", []string{"10.0.0.0/8"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defer cleanTestArtifacts(t)
			sc := getMockServerConfig()
			sc.ProxyOn = true
			sc.ProxyAuthorizedHosts = c.hosts
			w, r, client, wg, greeting, err := proxySession(t, sc, c.peer, "PROXY TCP4 198.51.100.7 127.0.0.1 12345 25")

			if c.accepted {
				if err != nil || !strings.HasPrefix(greeting, "220") {
					t.Fatalf("expected a 220 greeting, got %q, %v", greeting, err)
				}
				if client.RemoteIP != "198.51.100.7" {
					t.Error("RemoteIP should be 198.51.100.7, but got:", client.RemoteIP)
				}
				xclientQuit(t, w, r, wg)
				return
			}
			if err == nil {
				t.Errorf("expected the connection to be closed without a greeting, got %q", greeting)
			}
			done := make(chan struct{})
			go func() {
				wg.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("handleClient did not return for an unauthorized peer")
			}
			if client.isAlive() {
				t.Error("client should have been killed, its peer may not send a PROXY header")
			}
			if client.RemoteIP != c.peer {
				t.Error("RemoteIP must be unchanged for an unauthorized peer, but got:", client.RemoteIP)
			}
		})
	}
}

// With proxyon and xclient_on on the same server, the address in a PROXY header
// must not be what authorizes XCLIENT unless the header itself came from an
// authorized proxy. It used to be all it takes: any peer could send
// "PROXY TCP4 <an authorized XCLIENT host>" and then use XCLIENT.
func TestXClientNotAuthorizedByProxyHeader(t *testing.T) {
	const (
		peer        = "203.0.113.50" // whoever connected to us
		xclientHost = "10.0.0.5"     // the host that may use XCLIENT
	)
	cases := []struct {
		name         string
		proxyHosts   []string
		xclientHosts []string
		proxied      string // the source address that the PROXY header claims
		reply        string
	}{
		{
			"an unverified PROXY header does not authorize XCLIENT",
			nil, []string{xclientHost}, xclientHost, "550 5.7.0 ",
		},
		{
			"without a proxy list XCLIENT is authorized by the socket's peer",
			nil, []string{peer}, "192.0.2.99", "250 2.1.0 OK",
		},
		{
			"a PROXY header from an authorized proxy does",
			[]string{peer}, []string{xclientHost}, xclientHost, "250 2.1.0 OK",
		},
		{
			"behind an authorized proxy it is the proxied address that counts",
			[]string{peer}, []string{peer}, "192.0.2.99", "550 5.7.0 ",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defer cleanTestArtifacts(t)
			sc := getMockServerConfig()
			sc.ProxyOn = true
			sc.ProxyAuthorizedHosts = c.proxyHosts
			sc.XClientOn = true
			sc.XClientAuthorizedHosts = c.xclientHosts
			w, r, client, wg, greeting, err := proxySession(t, sc, peer, "PROXY TCP4 "+c.proxied+" 127.0.0.1 12345 25")
			if err != nil || !strings.HasPrefix(greeting, "220") {
				t.Fatalf("expected a 220 greeting, got %q, %v", greeting, err)
			}

			line := smtpCmd(t, w, r, "XCLIENT ADDR=198.51.100.7 HELO=client.example.net")
			if !strings.HasPrefix(line, c.reply) {
				t.Errorf("expected %q, got %q", c.reply, line)
			}
			if strings.HasPrefix(c.reply, "250") {
				if client.RemoteIP != "198.51.100.7" {
					t.Error("RemoteIP should be 198.51.100.7, but got:", client.RemoteIP)
				}
			} else if client.RemoteIP != c.proxied {
				t.Error("RemoteIP must stay what the PROXY header said, but got:", client.RemoteIP)
			}
			xclientQuit(t, w, r, wg)
		})
	}
}

// A server that lets every peer replace its own address has to say so in the log:
// XCLIENT or the PROXY header enabled, but no list of the peers that may use it.
// That an empty list authorizes everyone is deprecated and will be turned around,
// so the warning has to announce that - and listing every peer on purpose, the
// way to keep the behaviour, must not trigger it.
func TestUnrestrictedProxyWarning(t *testing.T) {
	cases := []struct {
		name         string
		xclientOn    bool
		xclientHosts []string
		proxyOn      bool
		proxyHosts   []string
		expect       []string
		unexpected   []string
	}{
		{"neither enabled", false, nil, false, nil,
			nil, []string{"xclient_authorized_hosts", "proxy_authorized_hosts"}},
		{"xclient without a list", true, nil, false, nil,
			[]string{"xclient_on set without xclient_authorized_hosts"}, []string{"proxy_authorized_hosts"}},
		{"proxy without a list", false, nil, true, nil,
			[]string{"proxyon set without proxy_authorized_hosts"}, []string{"xclient_authorized_hosts"}},
		{"both without a list", true, nil, true, nil,
			[]string{"xclient_on set without xclient_authorized_hosts", "proxyon set without proxy_authorized_hosts"}, nil},
		{"both restricted", true, []string{"10.0.0.5"}, true, []string{"10.0.0.0/8"},
			nil, []string{"xclient_authorized_hosts", "proxy_authorized_hosts", "DEPRECATED"}},
		{"every peer listed on purpose", true, []string{"0.0.0.0/0", "::/0"}, true, []string{"0.0.0.0/0", "::/0"},
			nil, []string{"xclient_authorized_hosts", "proxy_authorized_hosts", "DEPRECATED"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defer cleanTestArtifacts(t)
			logFile := filepath.Join(t.TempDir(), "server.log")
			sc := getMockServerConfig()
			sc.LogFile = logFile
			sc.XClientOn = c.xclientOn
			sc.XClientAuthorizedHosts = c.xclientHosts
			sc.ProxyOn = c.proxyOn
			sc.ProxyAuthorizedHosts = c.proxyHosts
			_, server := getMockServerConn(sc, t)
			if server == nil {
				t.Fatal("no server")
			}
			logged, err := os.ReadFile(logFile)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range c.expect {
				if !strings.Contains(string(logged), want) {
					t.Errorf("expected a warning containing %q, the log was:\n%s", want, logged)
				}
			}
			if len(c.expect) > 0 {
				// each warning is a deprecation notice that says what is going to change
				// and how to keep the current behaviour
				for _, want := range []string{"DEPRECATED", "An upcoming version will treat an empty", "0.0.0.0/0 and ::/0"} {
					if n := strings.Count(string(logged), want); n != len(c.expect) {
						t.Errorf("expected %q in each of the %d warnings, found it %d times, the log was:\n%s",
							want, len(c.expect), n, logged)
					}
				}
			}
			for _, unwanted := range c.unexpected {
				if strings.Contains(string(logged), unwanted) {
					t.Errorf("unexpected warning about %q, the log was:\n%s", unwanted, logged)
				}
			}
		})
	}
}

// A PROXY header that announces TCP4/TCP6 but omits the source address must not
// take the process down. Before the fix, params[1] was indexed after the
// "PROXY" prefix had been stripped, so a header carrying only the protocol
// token panicked the connection goroutine and, with no recover() in the
// connection path, the whole daemon.
func TestProxyMissingAddress(t *testing.T) {
	for _, header := range []string{"PROXY TCP4", "PROXY TCP6"} {
		t.Run(header, func(t *testing.T) {
			defer cleanTestArtifacts(t)
			sc := getMockServerConfig()
			sc.ProxyOn = true
			mainlog, logOpenError := log.GetLogger(sc.LogFile, "debug")
			if logOpenError != nil {
				mainlog.WithError(logOpenError).Errorf("Failed creating a logger for mock conn [%s]", sc.ListenInterface)
			}
			conn, server := getMockServerConn(sc, t)
			client := NewClient(conn.Server, 1, mainlog, mail.NewPool(5))
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				server.handleClient(client)
				wg.Done()
			}()

			w := textproto.NewWriter(bufio.NewWriter(conn.Client))
			if err := w.PrintfLine("%s", header); err != nil {
				t.Error(err)
			}

			// The server must reject the header and hang up rather than panic.
			done := make(chan struct{})
			go func() {
				wg.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("handleClient did not return after a malformed PROXY header")
			}

			if client.isAlive() {
				t.Error("client should have been killed after a malformed PROXY header")
			}
		})
	}
}

// The backend gateway should time out after 1 second because it sleeps for 2 sec.
// The transaction should wait until finished, and then test to see if we can do
// a second transaction
func TestGatewayTimeout(t *testing.T) {
	defer cleanTestArtifacts(t)
	bcfg := backends.BackendConfig{
		"save_workers_size":   1,
		"save_process":        "HeadersParser|Debugger",
		"log_received_mails":  true,
		"primary_mail_host":   "example.com",
		"gw_save_timeout":     "1s",
		"gw_val_rcpt_timeout": "1s",
		"sleep_seconds":       2,
	}

	cfg := &AppConfig{
		LogFile:      log.OutputOff.String(),
		AllowedHosts: []string{"inbox.example"},
	}
	cfg.BackendConfig = bcfg

	d := Daemon{Config: cfg}
	err := d.Start()

	if err != nil {
		t.Error("server didn't start")
	} else {

		conn, err := net.Dial("tcp", "127.0.0.1:2525")
		if err != nil {

			return
		}
		in := bufio.NewReader(conn)
		str, err := in.ReadString('\n')
		if err != nil {
			t.Error(err)
		}
		if _, err := fmt.Fprint(conn, "HELO host\r\n"); err != nil {
			t.Error(err)
		}
		str, err = in.ReadString('\n')
		// perform 2 transactions
		// both should panic.
		for i := 0; i < 2; i++ {
			if _, err := fmt.Fprint(conn, "MAIL FROM:<test@example.com>\r\n"); err != nil {
				t.Error(err)
			}
			if str, err = in.ReadString('\n'); err != nil {
				t.Error(err)
			}
			if _, err := fmt.Fprint(conn, "RCPT TO:<test@inbox.example>\r\n"); err != nil {
				t.Error(err)
			}
			if str, err = in.ReadString('\n'); err != nil {
				t.Error(err)
			}
			if _, err := fmt.Fprint(conn, "DATA\r\n"); err != nil {
				t.Error(err)
			}
			if str, err = in.ReadString('\n'); err != nil {
				t.Error(err)
			}
			if _, err := fmt.Fprint(conn, "Subject: Test subject\r\n"); err != nil {
				t.Error(err)
			}
			if _, err := fmt.Fprint(conn, "\r\n"); err != nil {
				t.Error(err)
			}
			if _, err := fmt.Fprint(conn, "A an email body\r\n"); err != nil {
				t.Error(err)
			}
			if _, err := fmt.Fprint(conn, ".\r\n"); err != nil {
				t.Error(err)
			}
			str, err = in.ReadString('\n')
			expect := "transaction timeout"
			if err != nil {
				t.Error(err)
			} else if !strings.Contains(str, expect) {
				t.Error("Expected the reply to have'", expect, "'but got", str)
			}
		}
		_ = str

		d.Shutdown()
	}
}

// The processor will panic and gateway should recover from it
func TestGatewayPanic(t *testing.T) {
	defer cleanTestArtifacts(t)
	bcfg := backends.BackendConfig{
		"save_workers_size":   1,
		"save_process":        "HeadersParser|Debugger",
		"log_received_mails":  true,
		"primary_mail_host":   "example.com",
		"gw_save_timeout":     "2s",
		"gw_val_rcpt_timeout": "2s",
		"sleep_seconds":       1,
	}

	cfg := &AppConfig{
		LogFile:      log.OutputOff.String(),
		AllowedHosts: []string{"inbox.example"},
	}
	cfg.BackendConfig = bcfg

	d := Daemon{Config: cfg}
	err := d.Start()

	if err != nil {
		t.Error("server didn't start")
	} else {

		conn, err := net.Dial("tcp", "127.0.0.1:2525")
		if err != nil {

			return
		}
		in := bufio.NewReader(conn)
		if _, err := in.ReadString('\n'); err != nil {
			t.Error(err)
		}
		if _, err := fmt.Fprint(conn, "HELO host\r\n"); err != nil {
			t.Error(err)
		}
		if _, err = in.ReadString('\n'); err != nil {
			t.Error(err)
		}
		// perform 2 transactions
		// both should timeout. The reason why 2 is because we want to make
		// sure that the client waits until processing finishes, and the
		// timeout event is captured.
		for i := 0; i < 2; i++ {
			if _, err := fmt.Fprint(conn, "MAIL FROM:<test@example.com>\r\n"); err != nil {
				t.Error(err)
			}
			if _, err = in.ReadString('\n'); err != nil {
				t.Error(err)
			}
			if _, err := fmt.Fprint(conn, "RCPT TO:<test@inbox.example>\r\n"); err != nil {
				t.Error(err)
			}
			if _, err = in.ReadString('\n'); err != nil {
				t.Error(err)
			}
			if _, err := fmt.Fprint(conn, "DATA\r\n"); err != nil {
				t.Error(err)
			}
			if _, err = in.ReadString('\n'); err != nil {
				t.Error(err)
			}
			if _, err := fmt.Fprint(conn, "Subject: Test subject\r\n"); err != nil {
				t.Error(err)
			}
			if _, err := fmt.Fprint(conn, "\r\n"); err != nil {
				t.Error(err)
			}
			if _, err := fmt.Fprint(conn, "A an email body\r\n"); err != nil {
				t.Error(err)
			}
			if _, err := fmt.Fprint(conn, ".\r\n"); err != nil {
				t.Error(err)
			}
			if str, err := in.ReadString('\n'); err != nil {
				t.Error(err)
			} else {
				expect := "storage failed"
				if !strings.Contains(str, expect) {
					t.Error("Expected the reply to have'", expect, "'but got", str)
				}
			}
		}
		d.Shutdown()
	}

}

func TestAllowsHosts(t *testing.T) {
	defer cleanTestArtifacts(t)
	s := server{}
	allowedHosts := []string{
		"alias.example",
		"inbox.example",
		"newhost.com",
		"example.*",
		"*.test",
		"wild*.card",
		"multiple*wild*cards.*",
		"[::FFFF:C0A8:1]",          // ip4 in ipv6 format. It's actually 192.168.0.1
		"[2001:db8::ff00:42:8329]", // same as 2001:0db8:0000:0000:0000:ff00:0042:8329
		"[127.0.0.1]",
	}
	s.setAllowedHosts(allowedHosts)

	testTable := map[string]bool{
		"alias.example":           true,
		"dont.match":              false,
		"example.com":             true,
		"another.example.com":     false,
		"anything.test":           true,
		"wild.card":               true,
		"wild.card.com":           false,
		"multipleXwildXcards.com": true,
	}

	for host, allows := range testTable {
		if res := s.allowsHost(host); res != allows {
			t.Error(host, ": expected", allows, "but got", res)
		}
	}

	testTableIP := map[string]bool{

		"192.168.0.1": true,
		"2001:0db8:0000:0000:0000:ff00:0042:8329": true,
		"127.0.0.1": true,
	}

	for host, allows := range testTableIP {
		if res := s.allowsIp(net.ParseIP(host)); res != allows {
			t.Error(host, ": expected", allows, "but got", res)
		}
	}

	// only wildcard - should match anything
	s.setAllowedHosts([]string{"*"})
	if !s.allowsHost("match.me") {
		t.Error("match.me: expected true but got false")
	}

	// turns off
	s.setAllowedHosts([]string{"."})
	if !s.allowsHost("match.me") {
		t.Error("match.me: expected true but got false")
	}

	// no wilcards
	s.setAllowedHosts([]string{"inbox.example", "example.com"})

}

// TestServerStateAndListenerRace covers H1: server.state and server.listener are
// written by the server's own goroutine (Start and the accept loop) while the
// daemon reads them from other goroutines (guerrilla.Start, guerrilla.Shutdown
// and the config reload events). Only meaningful when run with -race.
func TestServerStateAndListenerRace(t *testing.T) {
	defer cleanTestArtifacts(t)
	sc := getMockServerConfig()
	sc.ListenInterface = "127.0.0.1:2531"
	// keep TLS out of the way, this test is only about the state fields
	sc.TLS.StartTLSOn = false
	sc.TLS.AlwaysOn = false
	mainlog, _ := log.GetLogger(log.OutputOff.String(), log.InfoLevel.String())
	backend, err := backends.New(
		backends.BackendConfig{"log_received_mails": true, "save_workers_size": 1},
		mainlog)
	if err != nil {
		t.Fatal("new backend failed because:", err)
	}
	s, err := newServer(sc, backend, mainlog)
	if err != nil {
		t.Fatal("new server failed because:", err)
	}
	if s.getState() != ServerStateNew {
		t.Error("a new server should be in ServerStateNew, got", s.getState())
	}

	// readers keep hammering the fields for the duration of the test, the way
	// the daemon does while a server starts up and shuts down
	stop := make(chan struct{})
	var readers sync.WaitGroup
	for i := 0; i < 4; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = s.getState()
					_ = s.getListener()
				}
			}
		}()
	}

	var startWG sync.WaitGroup
	startWG.Add(1)
	go func() {
		if err := s.Start(&startWG); err != nil {
			t.Error("server did not start because:", err)
		}
	}()
	startWG.Wait()
	if s.getState() != ServerStateRunning {
		t.Error("server should be in ServerStateRunning after Start, got", s.getState())
	}

	s.Shutdown()
	if s.getState() != ServerStateStopped {
		t.Error("server should be in ServerStateStopped after Shutdown, got", s.getState())
	}

	close(stop)
	readers.Wait()
	if err := backend.Shutdown(); err != nil {
		t.Error(err)
	}
}

// newTestServer builds a server on iface with TLS switched off and no separate
// log file, so that it needs neither certificates nor files on disk.
// timeout is the server's client timeout in seconds.
func newTestServer(t *testing.T, iface string, maxClients, timeout int) (*server, backends.Backend) {
	t.Helper()
	mainlog, _ := log.GetLogger(log.OutputOff.String(), log.InfoLevel.String())
	backend, err := backends.New(
		backends.BackendConfig{"log_received_mails": true, "save_workers_size": 1},
		mainlog)
	if err != nil {
		t.Fatal("new backend failed because:", err)
	}
	sc := &ServerConfig{
		IsEnabled:       true,
		Hostname:        "mail.test.com",
		ListenInterface: iface,
		MaxClients:      maxClients,
		MaxSize:         1024,
		Timeout:         timeout,
	}
	s, err := newServer(sc, backend, mainlog)
	if err != nil {
		t.Fatal("new server failed because:", err)
	}
	s.setAllowedHosts([]string{"test.com"})
	return s, backend
}

// waitForActiveClients waits until the server reports want active clients.
// Returns the last count it saw.
func waitForActiveClients(s *server, want int, within time.Duration) int {
	deadline := time.Now().Add(within)
	got := s.GetActiveClientsCount()
	for time.Now().Before(deadline) {
		if got == want {
			return got
		}
		time.Sleep(20 * time.Millisecond)
		got = s.GetActiveClientsCount()
	}
	return got
}

// TestProxyReadHasDeadline covers H4: with proxyon the first thing the server
// does is read the PROXY header, and no deadline had been set on the connection
// at that point - the first setTimeout only happened in flushResponse. A client
// that connects and stays silent parks the connection goroutine and one of the
// MaxClients pool slots forever, which is H11's capacity effect.
func TestProxyReadHasDeadline(t *testing.T) {
	defer cleanTestArtifacts(t)
	// 1 second timeout, so that a working deadline shows up quickly
	s, backend := newTestServer(t, "127.0.0.1:2541", 10, 1)
	sc := s.configStore.Load().(ServerConfig)
	sc.ProxyOn = true
	s.setConfig(&sc)

	var startWG sync.WaitGroup
	startWG.Add(1)
	go func() {
		if err := s.Start(&startWG); err != nil {
			t.Error("server did not start because:", err)
		}
	}()
	startWG.Wait()
	defer func() {
		s.Shutdown()
		if err := backend.Shutdown(); err != nil {
			t.Error(err)
		}
	}()

	// connect and say nothing at all, the way a slowloris client does
	conn, err := net.Dial("tcp", "127.0.0.1:2541")
	if err != nil {
		t.Fatal("could not connect:", err)
	}
	defer func() { _ = conn.Close() }()

	if got := waitForActiveClients(s, 1, 2*time.Second); got != 1 {
		t.Fatal("expected the silent client to be active, got", got)
	}
	// the read deadline has to drop the client and free its pool slot
	if got := waitForActiveClients(s, 0, 5*time.Second); got != 0 {
		t.Error("the silent client still holds a pool slot after the timeout " +
			"should have expired, no deadline was set before the PROXY read")
	}
}

// TestAlwaysOnTLSHandshakeHasDeadline covers H4: with tls.always_on the very
// first operation is the TLS handshake, which ran before any deadline was set.
// A client that opens the connection and never sends a ClientHello holds the
// goroutine and a pool slot forever.
func TestAlwaysOnTLSHandshakeHasDeadline(t *testing.T) {
	defer cleanTestArtifacts(t)
	if err := testcert.GenerateCert("mail.example.com", "", 365*24*time.Hour, false, 2048, "P256", "./tests/"); err != nil {
		t.Fatal("could not generate a test certificate:", err)
	}
	s, backend := newTestServer(t, "127.0.0.1:2542", 10, 1)
	sc := s.configStore.Load().(ServerConfig)
	sc.TLS.AlwaysOn = true
	sc.TLS.PrivateKeyFile = "./tests/mail.example.com.key.pem"
	sc.TLS.PublicKeyFile = "./tests/mail.example.com.cert.pem"
	s.setConfig(&sc)
	if err := s.configureTLS(); err != nil {
		t.Fatal("could not configure TLS:", err)
	}

	var startWG sync.WaitGroup
	startWG.Add(1)
	go func() {
		if err := s.Start(&startWG); err != nil {
			t.Error("server did not start because:", err)
		}
	}()
	startWG.Wait()
	defer func() {
		s.Shutdown()
		if err := backend.Shutdown(); err != nil {
			t.Error(err)
		}
	}()

	// plain TCP, never send a ClientHello
	conn, err := net.Dial("tcp", "127.0.0.1:2542")
	if err != nil {
		t.Fatal("could not connect:", err)
	}
	defer func() { _ = conn.Close() }()

	if got := waitForActiveClients(s, 1, 2*time.Second); got != 1 {
		t.Fatal("expected the silent client to be active, got", got)
	}
	if got := waitForActiveClients(s, 0, 5*time.Second); got != 0 {
		t.Error("the silent client still holds a pool slot after the timeout " +
			"should have expired, the TLS handshake ran without a deadline")
	}
}

// TestSilentClientsDoNotExhaustThePool covers H11: Borrow takes the sem slot
// before handleClient runs, so every connection that hangs without a deadline
// holds one of the MaxClients slots for good. MaxClients silent connections used
// to lock legitimate clients out of the server entirely, at no cost to the
// attacker. Uses proxyon, because the PROXY header read is one of the operations
// that had no deadline.
func TestSilentClientsDoNotExhaustThePool(t *testing.T) {
	defer cleanTestArtifacts(t)
	const maxClients = 3
	s, backend := newTestServer(t, "127.0.0.1:2543", maxClients, 1)
	sc := s.configStore.Load().(ServerConfig)
	sc.ProxyOn = true
	s.setConfig(&sc)

	var startWG sync.WaitGroup
	startWG.Add(1)
	go func() {
		if err := s.Start(&startWG); err != nil {
			t.Error("server did not start because:", err)
		}
	}()
	startWG.Wait()
	defer func() {
		s.Shutdown()
		if err := backend.Shutdown(); err != nil {
			t.Error(err)
		}
	}()

	// occupy every slot with a client that never says anything
	for i := 0; i < maxClients; i++ {
		silent, err := net.Dial("tcp", "127.0.0.1:2543")
		if err != nil {
			t.Fatal("could not connect the silent client:", err)
		}
		defer func() { _ = silent.Close() }()
	}
	if got := waitForActiveClients(s, maxClients, 3*time.Second); got != maxClients {
		t.Fatal("expected", maxClients, "active clients, got", got)
	}

	// A legitimate client has to get served once the deadlines free the slots.
	// It used to wait in the listen backlog until then; a client that connects
	// while the pool is full is turned away with a 421 now, so wait for the
	// slots first.
	if got := waitForActiveClients(s, 0, 5*time.Second); got != 0 {
		t.Fatal("the silent clients are still holding", got, "pool slots after their deadline")
	}
	conn, err := net.Dial("tcp", "127.0.0.1:2543")
	if err != nil {
		t.Fatal("could not connect:", err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprint(conn, "PROXY TCP4 127.0.0.1 127.0.0.1 12345 2543\r\n"); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatal("the legitimate client never got served, the silent ones are still "+
			"holding every pool slot:", err)
	}
	if !strings.HasPrefix(line, "220 ") {
		t.Error("expected a 220 greeting, got:", line)
	}
}

// TestServerShutdownIsIdempotent covers H3: Shutdown never cleared s.listener, so
// a second call closed the already closed listener and then waited forever on
// s.closedListener, which only ever carries a single value. Reached in practice
// through EventConfigServerRemove, which calls Shutdown without checking the
// state - and when that runs under g.guard the whole daemon is wedged.
func TestServerShutdownIsIdempotent(t *testing.T) {
	defer cleanTestArtifacts(t)
	s, backend := newTestServer(t, "127.0.0.1:2538", 10, 5)

	var startWG sync.WaitGroup
	startWG.Add(1)
	go func() {
		if err := s.Start(&startWG); err != nil {
			t.Error("server did not start because:", err)
		}
	}()
	startWG.Wait()

	s.Shutdown()
	if s.getState() != ServerStateStopped {
		t.Error("server should be in ServerStateStopped after Shutdown, got", s.getState())
	}

	// the second call must return instead of blocking on s.closedListener
	done := make(chan struct{})
	go func() {
		s.Shutdown()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the second Shutdown deadlocked, it is waiting for a closedListener " +
			"signal that is never sent again")
	}
	if s.getState() != ServerStateStopped {
		t.Error("server should still be in ServerStateStopped, got", s.getState())
	}

	if err := backend.Shutdown(); err != nil {
		t.Error(err)
	}
}

// TestRemoveServerAfterShutdown covers H3 end to end: the daemon shuts its
// servers down, then a config reload removes one of them. The remove event calls
// server.Shutdown() a second time, which used to block forever.
func TestRemoveServerAfterShutdown(t *testing.T) {
	defer cleanTestArtifacts(t)
	cfg := &AppConfig{
		LogFile:      log.OutputOff.String(),
		AllowedHosts: []string{"inbox.example"},
		Servers: []ServerConfig{
			{
				IsEnabled:       true,
				Hostname:        "mail.test.com",
				ListenInterface: "127.0.0.1:2539",
				MaxClients:      10,
				MaxSize:         1024,
				Timeout:         5,
			},
		},
	}
	d := Daemon{Config: cfg}
	if err := d.Start(); err != nil {
		t.Fatal("daemon did not start:", err)
	}
	d.Shutdown()

	// EventConfigServerRemove shuts the server down again. Publish is synchronous,
	// so a deadlocked handler blocks this goroutine.
	done := make(chan struct{})
	go func() {
		d.Publish(EventConfigServerRemove, &cfg.Servers[0])
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("EventConfigServerRemove deadlocked on an already shut down server")
	}
}

// TestShutdownWithSaturatedPool covers H3: Borrow held poolGuard across the
// blocking wait for a free slot. With the pool full the accept loop is stuck in
// Borrow and never gets back to Accept, so it never notices that Shutdown closed
// the listener - and the only thing that would release Borrow, ShutdownState,
// needs the very lock Borrow is holding.
func TestShutdownWithSaturatedPool(t *testing.T) {
	defer cleanTestArtifacts(t)
	// A single client slot, so that the second connection saturates the pool.
	// The client timeout is deliberately long: a client that keeps its connection
	// open is what makes the deadlock permanent instead of merely stalling until
	// the read deadline expires.
	s, backend := newTestServer(t, "127.0.0.1:2540", 1, 600)

	var startWG sync.WaitGroup
	startWG.Add(1)
	go func() {
		if err := s.Start(&startWG); err != nil {
			t.Error("server did not start because:", err)
		}
	}()
	startWG.Wait()

	// first client takes the only slot and keeps it, it never sends QUIT
	first, err := net.Dial("tcp", "127.0.0.1:2540")
	if err != nil {
		t.Fatal("could not connect the first client:", err)
	}
	defer func() { _ = first.Close() }()
	if _, err := bufio.NewReader(first).ReadString('\n'); err != nil {
		t.Fatal("no greeting for the first client:", err)
	}

	// The second client finds the pool saturated. The accept loop used to wait in
	// Borrow for a slot at this point, which is what the shutdown then hung on.
	// It refuses the client now, the shutdown has to work all the same.
	second, err := net.Dial("tcp", "127.0.0.1:2540")
	if err != nil {
		t.Fatal("could not connect the second client:", err)
	}
	defer func() { _ = second.Close() }()
	// give the accept loop the time to get to the second client
	time.Sleep(200 * time.Millisecond)

	done := make(chan struct{})
	go func() {
		s.Shutdown()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown deadlocked while the client pool was saturated")
	}
	if s.getState() != ServerStateStopped {
		t.Error("server should be in ServerStateStopped after Shutdown, got", s.getState())
	}

	if err := backend.Shutdown(); err != nil {
		t.Error(err)
	}
}

// TestMakeServersMapRace covers H2: every other accessor of g.servers takes
// g.guard, but makeServers read and wrote the map lock-free. It runs at runtime
// through the EventConfigServerNew event, so a config reload that adds a server
// concurrently with Shutdown or mapServers hits a concurrent map write, which is
// a fatal runtime error and takes the daemon down.
func TestMakeServersMapRace(t *testing.T) {
	defer cleanTestArtifacts(t)
	mainlog, _ := log.GetLogger(log.OutputOff.String(), log.InfoLevel.String())
	backend, err := backends.New(
		backends.BackendConfig{"log_received_mails": true, "save_workers_size": 1},
		mainlog)
	if err != nil {
		t.Fatal("new backend failed because:", err)
	}
	// a handful of servers so that makeServers has several map writes to do.
	// TLS off and no LogFile, so that newServer needs neither certs nor files.
	ifaces := []string{
		"127.0.0.1:2534", "127.0.0.1:2535", "127.0.0.1:2536", "127.0.0.1:2537",
	}
	ac := &AppConfig{LogFile: log.OutputOff.String(), AllowedHosts: []string{"inbox.example"}}
	for _, iface := range ifaces {
		ac.Servers = append(ac.Servers, ServerConfig{
			IsEnabled:       true,
			Hostname:        "mail.test.com",
			ListenInterface: iface,
			MaxClients:      2,
			MaxSize:         1024,
			Timeout:         5,
		})
	}
	gg, err := New(ac, backend, mainlog)
	if err != nil {
		t.Fatal("could not create the daemon:", err)
	}
	g := gg.(*guerrilla)

	begin := make(chan struct{})
	stop := make(chan struct{})
	var wg sync.WaitGroup

	// re-creates whatever the remover took out, this is the lock-free writer
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-begin
		for {
			select {
			case <-stop:
				return
			default:
				_ = g.makeServers()
			}
		}
	}()
	// deletes from the map under g.guard, so that the writer above keeps having
	// work to do
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-begin
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				g.removeServer(ifaces[i%len(ifaces)])
			}
		}
	}()
	// iterates the map under g.guard, the way Shutdown does
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-begin
		for {
			select {
			case <-stop:
				return
			default:
				g.mapServers(func(s *server) {
					_ = s.getState()
				})
			}
		}
	}()

	close(begin)
	time.Sleep(200 * time.Millisecond)
	close(stop)
	wg.Wait()

	// makeServers has to have restored the full set
	if err := g.makeServers(); err != nil {
		t.Error("makeServers failed:", err)
	}
	if got := len(g.mapServers(func(s *server) {})); got != len(ifaces) {
		t.Error("expected", len(ifaces), "servers, got", got)
	}
	if err := backend.Shutdown(); err != nil {
		t.Error(err)
	}
}

// TestServerStartErrorHoldsStartWG covers the send-on-closed-channel race in
// guerrilla.Start: a server that cannot listen must hand its error over before
// releasing startWG. Otherwise guerrilla.Start returns from startWG.Wait() and
// closes the error channel while the server's goroutine is still on its way to
// send on it, which panics the whole daemon.
func TestServerStartErrorHoldsStartWG(t *testing.T) {
	defer cleanTestArtifacts(t)
	// occupy the port so that the server cannot listen on it
	blocker, err := net.Listen("tcp", "127.0.0.1:2532")
	if err != nil {
		t.Fatal("could not occupy the test port:", err)
	}
	defer func() {
		if err := blocker.Close(); err != nil {
			t.Error(err)
		}
	}()

	sc := getMockServerConfig()
	sc.ListenInterface = "127.0.0.1:2532"
	sc.TLS.StartTLSOn = false
	sc.TLS.AlwaysOn = false
	mainlog, _ := log.GetLogger(log.OutputOff.String(), log.InfoLevel.String())
	backend, err := backends.New(
		backends.BackendConfig{"log_received_mails": true, "save_workers_size": 1},
		mainlog)
	if err != nil {
		t.Fatal("new backend failed because:", err)
	}
	s, err := newServer(sc, backend, mainlog)
	if err != nil {
		t.Fatal("new server failed because:", err)
	}

	var startWG sync.WaitGroup
	startWG.Add(1)
	if err := s.Start(&startWG); err == nil {
		t.Fatal("Start should have failed, the port is already in use")
	}
	if s.getState() != ServerStateStartError {
		t.Error("server should be in ServerStateStartError, got", s.getState())
	}

	// startWG has to still be held, so that the caller can report the error
	// before whoever waits on it carries on
	waited := make(chan struct{})
	go func() {
		startWG.Wait()
		close(waited)
	}()
	select {
	case <-waited:
		t.Error("Start released startWG before returning its error, guerrilla.Start " +
			"can close the error channel before the error is sent")
	case <-time.After(50 * time.Millisecond):
		// still held, as required
	}
	// the caller releases it once the error is handed over
	startWG.Done()
	select {
	case <-waited:
	case <-time.After(time.Second):
		t.Error("startWG was never released")
	}

	if err := backend.Shutdown(); err != nil {
		t.Error(err)
	}
}

// TestDaemonStartReportsListenError makes sure the daemon still collects the
// startup error of a server that could not listen, and that starting it doesn't
// panic on a double release of startWG.
func TestDaemonStartReportsListenError(t *testing.T) {
	defer cleanTestArtifacts(t)
	blocker, err := net.Listen("tcp", "127.0.0.1:2533")
	if err != nil {
		t.Fatal("could not occupy the test port:", err)
	}
	defer func() {
		if err := blocker.Close(); err != nil {
			t.Error(err)
		}
	}()

	cfg := &AppConfig{
		LogFile:      log.OutputOff.String(),
		AllowedHosts: []string{"inbox.example"},
		Servers: []ServerConfig{
			{
				IsEnabled:       true,
				Hostname:        "mail.test.com",
				ListenInterface: "127.0.0.1:2533",
				MaxClients:      10,
				MaxSize:         1024,
				Timeout:         5,
			},
		},
	}
	d := Daemon{Config: cfg}
	err = d.Start()
	if err == nil {
		t.Fatal("Start should have reported that the server cannot listen")
	}
	if !strings.Contains(err.Error(), "Cannot listen on port") {
		t.Error("expected a listen error, got:", err)
	}
	d.Shutdown()
}

// TestClientKillRace covers H1: the pool's goroutine kills clients (via
// Pool.ShutdownState and Pool.SetTimeout) while the connection's own goroutine
// reads the flag through isAlive(). Only meaningful when run with -race.
func TestClientKillRace(t *testing.T) {
	defer cleanTestArtifacts(t)
	conn := mocks.NewConn()
	mainlog, _ := log.GetLogger(log.OutputOff.String(), log.InfoLevel.String())
	c := NewClient(conn.Server, 1, mainlog, mail.NewPool(1))
	if !c.isAlive() {
		t.Error("a new client should be alive")
	}

	begin := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { // stands in for the pool's goroutine
		defer wg.Done()
		<-begin
		for i := 0; i < 1000; i++ {
			c.kill()
		}
	}()
	go func() { // stands in for the connection's goroutine
		defer wg.Done()
		<-begin
		for i := 0; i < 1000; i++ {
			_ = c.isAlive()
		}
	}()
	close(begin)
	wg.Wait()

	if c.isAlive() {
		t.Error("client should not be alive after kill()")
	}
	// the deprecated KilledAt field has to stay in sync with the kill flag
	if c.KilledAt.IsZero() {
		t.Error("the deprecated KilledAt field should have been set by kill()")
	}
	// a client recycled through the pool has to come back alive
	c.init(conn.Server, 2, mail.NewPool(1))
	if !c.isAlive() {
		t.Error("a client returned from the pool should be alive again")
	}
	if !c.KilledAt.IsZero() {
		t.Error("the deprecated KilledAt field should have been reset by init()")
	}
}

// capturedMail is what the backend was asked to save
type capturedMail struct {
	from       string
	rcpt       []string
	data       string
	binaryMIME bool
	subject    string
}

// captureSession starts a session on a server whose backend keeps a copy of
// every mail it is asked to save. The greeting is read already. mails returns
// what was saved so far.
func captureSession(t *testing.T, sc *ServerConfig) (w *textproto.Writer, r *textproto.Reader, wg *sync.WaitGroup, mails func() []capturedMail) {
	t.Helper()
	return captureSessionWith(t, sc, backends.BackendConfig{"save_process": "TestCapture", "save_workers_size": 1})
}

// captureSessionWith is captureSession with a backend config of the caller's
// choosing. The config has to have the TestCapture processor in its
// save_process for mails to see anything.
func captureSessionWith(t *testing.T, sc *ServerConfig, backendConfig backends.BackendConfig) (w *textproto.Writer, r *textproto.Reader, wg *sync.WaitGroup, mails func() []capturedMail) {
	t.Helper()
	var mu sync.Mutex
	var saved []capturedMail
	backends.Svc.AddProcessor("TestCapture", func() backends.Decorator {
		return func(p backends.Processor) backends.Processor {
			return backends.ProcessWith(func(e *mail.Envelope, task backends.SelectTask) (backends.Result, error) {
				if task == backends.TaskSaveMail {
					m := capturedMail{from: e.MailFrom.String(), data: e.Data.String(), binaryMIME: e.BinaryMIME, subject: e.Subject}
					for i := range e.RcptTo {
						m.rcpt = append(m.rcpt, e.RcptTo[i].String())
					}
					mu.Lock()
					saved = append(saved, m)
					mu.Unlock()
				}
				return p.Process(e, task)
			})
		}
	})
	w, r, wg, _ = mailSessionWith(t, sc, backendConfig)
	mails = func() []capturedMail {
		mu.Lock()
		defer mu.Unlock()
		return append([]capturedMail(nil), saved...)
	}
	return w, r, wg, mails
}

// mailSessionWith also exposes the client for inspecting its buffer after
// the session has ended, including for delivery without a save_process.
func mailSessionWith(t *testing.T, sc *ServerConfig, backendConfig backends.BackendConfig) (w *textproto.Writer, r *textproto.Reader, wg *sync.WaitGroup, c *client) {
	t.Helper()
	// no TLS in these sessions, so the server doesn't need the test certificate
	sc.TLS.StartTLSOn = false
	mainlog, logOpenError := log.GetLogger(sc.LogFile, "debug")
	if logOpenError != nil {
		mainlog.WithError(logOpenError).Errorf("Failed creating a logger for mock conn [%s]", sc.ListenInterface)
	}
	backend, err := backends.New(backendConfig, mainlog)
	if err != nil {
		t.Fatal("new backend failed because:", err)
	}
	if err := backend.Start(); err != nil {
		t.Fatal("backend did not start because:", err)
	}
	t.Cleanup(func() { _ = backend.Shutdown() })
	server, err := newServer(sc, backend, mainlog)
	if err != nil {
		t.Fatal("new server failed because:", err)
	}
	server.setAllowedHosts([]string{"test.com"})
	conn := mocks.NewConn()
	// A failed test may leave the session waiting for input, or for somebody to
	// read its reply. Hanging up releases it.
	t.Cleanup(func() { _ = conn.Client.Close() })
	client := NewClient(conn.Server, 1, mainlog, mail.NewPool(5))
	wg = &sync.WaitGroup{}
	wg.Add(1)
	go func() {
		server.handleClient(client)
		wg.Done()
	}()
	r = textproto.NewReader(bufio.NewReader(conn.Client))
	w = textproto.NewWriter(bufio.NewWriter(conn.Client))
	if _, err := r.ReadLine(); err != nil {
		t.Fatal("no greeting from server:", err)
	}
	return w, r, wg, client
}

// expectReply sends a command and fails the test unless the reply starts with
// prefix. It stops the test at the first reply that is off: from there on the
// client and the server disagree about where in the session they are.
//
// The command is written while the reply is being read, and neither is waited
// for without a limit. The mocked connection is unbuffered in both directions:
// a server that has a reply of its own to get rid of - to a command it found
// in a message body, say - does not read, and a write that waits for it never
// returns. This way such a reply is simply read as the wrong answer.
func expectReply(t *testing.T, w *textproto.Writer, r *textproto.Reader, cmd string, prefix string) {
	t.Helper()
	written := sendRaw(w, cmd+"\r\n")
	type reply struct {
		line string
		err  error
	}
	got := make(chan reply, 1)
	go func() {
		line, err := r.ReadLine()
		got <- reply{line, err}
	}()
	rep := waitFor(t, got, fmt.Sprintf("the reply to %q", cmd))
	if rep.err != nil || !strings.HasPrefix(rep.line, prefix) {
		t.Fatalf("%q: expected a reply starting with %q, got %q, %v", cmd, prefix, rep.line, rep.err)
	}
	if err := waitFor(t, written, fmt.Sprintf("the server to read %q", cmd)); err != nil {
		t.Fatalf("%q: %v", cmd, err)
	}
}

// sendRaw writes data to the server as it is, in a goroutine of its own. The
// mocked connection is unbuffered in both directions, so a write only returns
// once the server has read all of it - which it never does if it stops reading
// to send a reply. The returned channel gets the result of the write.
func sendRaw(w *textproto.Writer, data string) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := w.W.WriteString(data)
		if err == nil {
			err = w.W.Flush()
		}
		done <- err
	}()
	return done
}

// waitFor fails the test if what does not happen within a few seconds
func waitFor[T any](t *testing.T, c <-chan T, what string) (v T) {
	t.Helper()
	select {
	case v = <-c:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
	return v
}

// sessionEnd returns a channel that is closed when handleClient has returned
func sessionEnd(wg *sync.WaitGroup) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	return done
}

// SMTP smuggling: the mail data ends with <CRLF>.<CRLF> and with nothing else.
// The server used to end it on a lone dot whatever the line endings around it
// were, so a message body that contained <LF>.<LF> (or <CRLF>.<LF>, <LF>.<CRLF>)
// was cut there and its rest was executed as commands: a second message with an
// envelope of the attacker's choosing, coming from the relay that forwarded the
// first one.
func TestDataEndOfDataSmuggling(t *testing.T) {
	for _, eod := range []string{"\n.\n", "\r\n.\n", "\n.\r\n"} {
		t.Run(fmt.Sprintf("%q", eod), func(t *testing.T) {
			defer cleanTestArtifacts(t)
			sc := getMockServerConfig()
			w, r, wg, mails := captureSession(t, sc)

			expectReply(t, w, r, "HELO relay.example.net", "250")
			expectReply(t, w, r, "MAIL FROM:<honest@sender.example>", "250")
			expectReply(t, w, r, "RCPT TO:<victim@test.com>", "250")
			expectReply(t, w, r, "DATA", "354")
			// what a relay would forward as the body of ONE message
			body := "Subject: outer\r\n\r\nouter body" + eod +
				"MAIL FROM:<ceo@bank.example>\r\n" +
				"RCPT TO:<victim@test.com>\r\n" +
				"DATA\r\n" +
				"Subject: smuggled\r\n\r\nsmuggled body\r\n.\r\n"
			written := sendRaw(w, body)
			line, err := r.ReadLine()
			if err != nil || !strings.HasPrefix(line, "250 2.0.0 OK: queued as") {
				t.Fatalf("expected the message to be queued, got %q, %v", line, err)
			}
			// The server must have read the whole body as mail data before it
			// answered. If it took the rest for commands, it is now busy answering
			// those and has stopped reading.
			if err := waitFor(t, written, "the server to read the whole message body"); err != nil {
				t.Fatal(err)
			}
			// Nothing else may have been answered: the reply to QUIT has to be the
			// very next line, not the reply to a smuggled MAIL command.
			expectReply(t, w, r, "QUIT", "221")
			waitFor(t, sessionEnd(wg), "the session to end")

			got := mails()
			if len(got) != 1 {
				t.Fatalf("expected 1 message, the backend got %d: %+v", len(got), got)
			}
			if got[0].from != "honest@sender.example" {
				t.Error("unexpected sender:", got[0].from)
			}
			want := "Subject: outer\n\nouter body\n" +
				"MAIL FROM:<ceo@bank.example>\nRCPT TO:<victim@test.com>\nDATA\n" +
				"Subject: smuggled\n\nsmuggled body\n"
			if got[0].data != want {
				t.Errorf("the rest of the body has to stay in the message\n got %q\nwant %q", got[0].data, want)
			}
		})
	}
}

// DATA must be the last command of a pipelined group (RFC 2920 3.1): mail data
// that arrives together with the DATA command was not sent by a client that
// waited for the 354. Don't take it for a message.
func TestDataPipelinedWithItsContent(t *testing.T) {
	defer cleanTestArtifacts(t)
	sc := getMockServerConfig()
	w, r, wg, mails := captureSession(t, sc)

	expectReply(t, w, r, "HELO client.example.net", "250")
	expectReply(t, w, r, "MAIL FROM:<sender@example.net>", "250")
	expectReply(t, w, r, "RCPT TO:<victim@test.com>", "250")
	written := sendRaw(w, "DATA\r\nSubject: early\r\n\r\nbody\r\n.\r\n")
	line, err := r.ReadLine()
	if err != nil || !strings.HasPrefix(line, "554 5.5.0 Error: SMTP protocol synchronization") {
		t.Fatalf("expected 554 5.5.0 Error: SMTP protocol synchronization, got %q, %v", line, err)
	}
	// and the session is over
	waitFor(t, sessionEnd(wg), "the session to end")
	_ = waitFor(t, written, "the write to return")
	if _, err := r.ReadLine(); err == nil {
		t.Error("expected the server to hang up")
	}
	if got := mails(); len(got) != 0 {
		t.Errorf("expected no message, the backend got %+v", got)
	}

	// pipelining the commands up to and including DATA is fine
	w, r, wg, mails = captureSession(t, sc)
	written = sendRaw(w, "HELO client.example.net\r\nMAIL FROM:<sender@example.net>\r\nRCPT TO:<victim@test.com>\r\nDATA\r\n")
	for _, prefix := range []string{"250", "250", "250", "354"} {
		if line, err := r.ReadLine(); err != nil || !strings.HasPrefix(line, prefix) {
			t.Fatalf("expected a %s reply, got %q, %v", prefix, line, err)
		}
	}
	if err := waitFor(t, written, "the server to read the pipelined commands"); err != nil {
		t.Fatal(err)
	}
	expectReply(t, w, r, "Subject: in time\r\n\r\nbody\r\n.", "250 2.0.0 OK: queued as")
	expectReply(t, w, r, "QUIT", "221")
	waitFor(t, sessionEnd(wg), "the session to end")
	if got := mails(); len(got) != 1 || got[0].data != "Subject: in time\n\nbody\n" {
		t.Errorf("expected the pipelined session to deliver its message, the backend got %+v", got)
	}
}

// RFC 5321 3.3: "If a RCPT command appears without a previous MAIL command, the
// server MUST return a 503". It used to answer 250, and DATA then took a message
// that had no sender at all.
func TestRcptAndDataRequireMail(t *testing.T) {
	defer cleanTestArtifacts(t)
	sc := getMockServerConfig()
	w, r, wg, mails := captureSession(t, sc)

	// not even a HELO
	expectReply(t, w, r, "RCPT TO:<victim@test.com>", "503 5.5.1 Error: need MAIL command")
	expectReply(t, w, r, "DATA", "503 5.5.1 Error: No recipients")
	expectReply(t, w, r, "HELO client.example.net", "250")
	expectReply(t, w, r, "RCPT TO:<victim@test.com>", "503 5.5.1 Error: need MAIL command")
	expectReply(t, w, r, "DATA", "503 5.5.1 Error: No recipients")

	// a MAIL command that was refused does not start a transaction
	expectReply(t, w, r, "MAIL FROM:no-brackets@example.net", "501")
	expectReply(t, w, r, "RCPT TO:<victim@test.com>", "503 5.5.1 Error: need MAIL command")

	// RSET ends the transaction
	expectReply(t, w, r, "MAIL FROM:<sender@example.net>", "250")
	expectReply(t, w, r, "RSET", "250")
	expectReply(t, w, r, "RCPT TO:<victim@test.com>", "503 5.5.1 Error: need MAIL command")

	// with a sender: a recipient is accepted, and DATA still wants one
	expectReply(t, w, r, "MAIL FROM:<sender@example.net>", "250")
	expectReply(t, w, r, "DATA", "503 5.5.1 Error: No recipients")
	expectReply(t, w, r, "RCPT TO:<victim@test.com>", "250")
	expectReply(t, w, r, "DATA", "354")
	expectReply(t, w, r, "Subject: ok\r\n\r\nbody\r\n.", "250 2.0.0 OK: queued as")

	// the message ended the transaction
	expectReply(t, w, r, "RCPT TO:<victim@test.com>", "503 5.5.1 Error: need MAIL command")
	expectReply(t, w, r, "QUIT", "221")
	waitFor(t, sessionEnd(wg), "the session to end")

	got := mails()
	if len(got) != 1 || got[0].from != "sender@example.net" {
		t.Errorf("expected exactly the one message with a sender, the backend got %+v", got)
	}
}

// MAIL FROM:<> starts a transaction like any other MAIL command. The null sender
// used to be stored as an empty address, which is what "no MAIL command yet"
// looks like: a second MAIL was accepted, and so was an XCLIENT in the middle of
// the transaction.
func TestNullSenderStartsTransaction(t *testing.T) {
	defer cleanTestArtifacts(t)
	sc := getMockServerConfig()
	sc.XClientOn = true
	w, r, wg, mails := captureSession(t, sc)

	expectReply(t, w, r, "HELO client.example.net", "250")
	expectReply(t, w, r, "MAIL FROM:<>", "250")
	expectReply(t, w, r, "MAIL FROM:<second@example.net>", "503 5.5.1 Error: nested MAIL command")
	expectReply(t, w, r, "XCLIENT ADDR=198.51.100.7", "503 5.5.1 Error: MAIL transaction in progress")
	expectReply(t, w, r, "RCPT TO:<victim@test.com>", "250")
	expectReply(t, w, r, "DATA", "354")
	expectReply(t, w, r, "Subject: bounce\r\n\r\nbody\r\n.", "250 2.0.0 OK: queued as")
	// the transaction is over, the next one may have a sender
	expectReply(t, w, r, "MAIL FROM:<second@example.net>", "250")
	expectReply(t, w, r, "QUIT", "221")
	waitFor(t, sessionEnd(wg), "the session to end")

	got := mails()
	if len(got) != 1 {
		t.Fatalf("expected 1 message, the backend got %+v", got)
	}
	// a bounce has an empty sender
	if got[0].from != "" {
		t.Errorf("expected the null sender to be an empty address, got %q", got[0].from)
	}
}

// A session that ends in the middle of a transaction must leave nothing of it
// behind. The envelope goes back to the pool and to the next connection, which
// used to inherit the sender and the recipients: it could send DATA right away
// and have its message delivered to the recipients of the session before it.
func TestTransactionDoesNotLeakIntoNextSession(t *testing.T) {
	defer cleanTestArtifacts(t)
	sc := getMockServerConfig()
	// no TLS in these sessions, so the server doesn't need the test certificate
	sc.TLS.StartTLSOn = false
	mainlog, logOpenError := log.GetLogger(sc.LogFile, "debug")
	if logOpenError != nil {
		mainlog.WithError(logOpenError).Errorf("Failed creating a logger for mock conn [%s]", sc.ListenInterface)
	}
	connA, server := getMockServerConn(sc, t)
	_ = server.backend().Start()
	defer func() { _ = server.backend().Shutdown() }()
	// a pool of one: the second session gets the envelope of the first
	pool := mail.NewPool(1)

	session := func(conn *mocks.Conn, id uint64) (*client, *textproto.Writer, *textproto.Reader, *sync.WaitGroup) {
		// hang up when the test is over, in case it failed in the middle of a session
		t.Cleanup(func() { _ = conn.Client.Close() })
		c := NewClient(conn.Server, id, mainlog, pool)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			server.handleClient(c)
			wg.Done()
		}()
		r := textproto.NewReader(bufio.NewReader(conn.Client))
		w := textproto.NewWriter(bufio.NewWriter(conn.Client))
		if _, err := r.ReadLine(); err != nil {
			t.Fatal("no greeting from server:", err)
		}
		return c, w, r, &wg
	}

	// session A opens a transaction and leaves, the way a recipient verification
	// callout from another mail server does
	a, w, r, wg := session(connA, 1)
	expectChunking(t, w, r)
	expectReply(t, w, r, "MAIL FROM:<alice@a.example.net>", "250")
	expectReply(t, w, r, "RCPT TO:<bob@test.com>", "250")
	expectReply(t, w, r, "RCPT TO:<carol@test.com>", "250")
	expectReply(t, w, r, "QUIT", "221")
	waitFor(t, sessionEnd(wg), "the session to end")
	// what server.Start does when handleClient returns
	envelope := a.Envelope
	pool.Return(envelope)

	// session B sends neither HELO, MAIL nor RCPT
	b, w, r, wg := session(mocks.NewConn(), 2)
	if b.Envelope != envelope {
		t.Fatal("the test needs session B to get the envelope of session A")
	}
	if len(b.RcptTo) != 0 || !b.MailFrom.IsEmpty() || b.isInTransaction() {
		t.Errorf("session B starts with the transaction of session A: from %q, to %v", b.MailFrom.String(), b.RcptTo)
	}
	expectReply(t, w, r, "DATA", "503 5.5.1 Error: No recipients")
	expectReply(t, w, r, "RCPT TO:<dave@test.com>", "503 5.5.1 Error: need MAIL command")
	// its own MAIL command is not "nested" in anybody else's transaction
	expectReply(t, w, r, "MAIL FROM:<mallory@evil.example>", "250")
	expectReply(t, w, r, "QUIT", "221")
	waitFor(t, sessionEnd(wg), "the session to end")
}
