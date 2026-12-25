package guerrilla

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/phires/go-guerrilla/backends"
	"github.com/phires/go-guerrilla/log"
	"github.com/phires/go-guerrilla/tests/testcert"
)

func TestStreamingBackendDefaults(t *testing.T) {
	for _, mode := range []string{"legacy", "hybrid", "stream"} {
		cfg := AppConfig{BackendConfig: backends.BackendConfig{"processing_mode": mode}}
		if err := cfg.setBackendDefaults(); err != nil {
			t.Fatal(err)
		}
		if save, ok := cfg.BackendConfig["save_process"]; mode == "stream" {
			if ok {
				t.Errorf("stream mode received an implicit save_process %v", save)
			}
		} else if save != "HeadersParser|Header|Debugger" {
			t.Errorf("%s default save_process changed to %v", mode, save)
		}
	}
}

// a configuration file with a dummy backend

var configJsonA = `
{
    "log_file" : "./tests/testlog",
    "log_level" : "debug",
    "pid_file" : "tests/go-guerrilla.pid",
    "allowed_hosts": ["alias.example","inbox.example"],
    "backend_config" :
        {
            "log_received_mails" : true
        },
    "servers" : [
        {
            "is_enabled" : true,
            "host_name":"mail.example.com",
            "max_size": 100017,
            "timeout":160,
            "listen_interface":"127.0.0.1:2526",
            "max_clients": 2,
			"tls" : {
				"start_tls_on":false,
            	"tls_always_on":false,
				"private_key_file":"config_test.go",
            	"public_key_file":"config_test.go"
			}
        },
        {
            "is_enabled" : true,
            "host_name":"mail2.example.com",
            "max_size":1000001,
            "timeout":180,
            "listen_interface":"127.0.0.1:2527",
			"max_clients":1,
			"tls" : {
				"private_key_file":"./tests/mail2.example.com.key.pem",
				"public_key_file":"./tests/mail2.example.com.cert.pem",
				"tls_always_on":false,
            	"start_tls_on":true
			}
        },

        {
            "is_enabled" : true,
            "host_name":"mail.stopme.com",
            "max_size": 100017, 
            "timeout":160,
            "listen_interface":"127.0.0.1:9999", 
            "max_clients": 2,
			"tls" : {
				"private_key_file":"config_test.go",
            	"public_key_file":"config_test.go",
				"start_tls_on":false,
            	"tls_always_on":false
			}
        },
        {
            "is_enabled" : true,
            "host_name":"mail.disableme.com",
            "max_size": 100017,
            "timeout":160,
            "listen_interface":"127.0.0.1:3333",
            "max_clients": 2,
			"tls" : { 
				"private_key_file":"config_test.go",
            	"public_key_file":"config_test.go",
				"start_tls_on":false,
				"tls_always_on":false
			}
        }
    ]
}
`

// B is A's configuration with different values from B
// 127.0.0.1:4654 will be added
// A's 127.0.0.1:3333 is disabled
// B's 127.0.0.1:9999 is removed

var configJsonB = `
{
    "log_file" : "./tests/testlog",
    "log_level" : "debug",
    "pid_file" : "tests/different-go-guerrilla.pid",
    "allowed_hosts": ["alias.example","inbox.example","newhost.com"],
    "backend_config" :
        {
            "log_received_mails" : true
        },
    "servers" : [
        {
            "is_enabled" : true,
            "host_name":"mail.example.com",
            "max_size": 100017,
            "timeout":161,
            "listen_interface":"127.0.0.1:2526",
            "max_clients": 3,
			"tls" : {
				"private_key_file":"./tests/mail2.example.com.key.pem",
				"public_key_file": "./tests/mail2.example.com.cert.pem",
				"start_tls_on":false,
            	"tls_always_on":true
			}
        },
        {
            "is_enabled" : true,
            "host_name":"mail2.example.com",
            "max_size": 100017,
            "timeout":160,
            "listen_interface":"127.0.0.1:2527",
            "log_file" : "./tests/testlog",
            "max_clients": 2,
			"tls" : {
				"private_key_file":"./tests/mail2.example.com.key.pem",
				"public_key_file": "./tests/mail2.example.com.cert.pem",
				"start_tls_on":true,
            	"tls_always_on":false
			}
        },

        {
            "is_enabled" : true,
            "host_name":"mail.example.com",
            "max_size":1000001,
            "timeout":180,
            "listen_interface":"127.0.0.1:4654",
            "max_clients":1,
			"tls" : {
				"private_key_file":"config_test.go",
				"public_key_file":"config_test.go",
				"start_tls_on":false,
            	"tls_always_on":false
			}
        },

        {
            "is_enabled" : false,
            "host_name":"mail.disbaleme.com",
            "max_size": 100017,
            "timeout":160,
            "listen_interface":"127.0.0.1:3333",
            "max_clients": 2,
			"tls" : {
				"private_key_file":"config_test.go",
            	"public_key_file":"config_test.go",
				"start_tls_on":false,
            	"tls_always_on":false
			}
        }
    ]
}
`

// TLS configuration tests
// Copy of configuration A, but
var configJsonC = `
{
    "log_file" : "./tests/testlog",
    "log_level" : "debug",
    "pid_file" : "tests/go-guerrilla.pid",
    "allowed_hosts": ["alias.example","inbox.example"],
    "backend_config" :
        {
            "log_received_mails" : true
        },
    "servers" : [
        {
            "is_enabled" : true,
            "host_name":"mail.example.com",
            "max_size": 100017,
            "timeout":160,
            "listen_interface":"127.0.0.1:2526",
            "max_clients": 2,
			"tls" : {
				"start_tls_on":false,
            	"tls_always_on":false,
				"private_key_file":"not_existing_file.pem",
            	"public_key_file":"not_existing_file.pem"
			}
        },
        {
            "is_enabled" : false,
            "host_name":"mail2.example.com",
            "max_size":1000001,
            "timeout":180,
            "listen_interface":"127.0.0.1:2527",
			"max_clients":1,
			"tls" : {
 				"private_key_file":"not_existing_file.pem",
            	"public_key_file":"not_existing_file.pem",
				"tls_always_on":false,
            	"start_tls_on":true
			}
        }
    ]
}
`

func TestConfigLoad(t *testing.T) {
	if err := testcert.GenerateCert("mail2.example.com", "", 365*24*time.Hour, false, 2048, "P256", "./tests/"); err != nil {
		t.Error(err)
	}
	defer func() {
		if err := deleteIfExists("./tests/mail2.example.com.cert.pem"); err != nil {
			t.Error(err)
		}
		if err := deleteIfExists("./tests/mail2.example.com.key.pem"); err != nil {
			t.Error(err)
		}
	}()

	// Test Configuration A
	ac := &AppConfig{}
	if err := ac.Load([]byte(configJsonA)); err != nil {
		t.Error("Cannot load config |", err)
		t.SkipNow()
	}
	expectedLen := 4
	if len(ac.Servers) != expectedLen {
		t.Error("len(ac.Servers), expected", expectedLen, "got", len(ac.Servers))
		t.SkipNow()
	}
	// did we got the timestamps? Yes? We shouldn't have! All TLS options are disabled on server id 0
	if ac.Servers[0].TLS._privateKeyFileMtime > 0 {
		t.Error("failed to read timestamp for _privateKeyFileMtime, got", ac.Servers[0].TLS._privateKeyFileMtime)
	}
	// on server id 1 we should have timestamps
	if ac.Servers[1].TLS._privateKeyFileMtime <= 0 {
		t.Error("failed to read timestamp for _privateKeyFileMtime, got", ac.Servers[1].TLS._privateKeyFileMtime)
	}

	// Test Configuration C
	cc := &AppConfig{}
	if err := cc.Load([]byte(configJsonC)); err != nil {
		t.Error("Cannot load config |", err)
		t.SkipNow()
	}
	expectedLen = 2
	if len(cc.Servers) != expectedLen {
		t.Error("len(cc.Servers), expected", expectedLen, "got", len(cc.Servers))
		t.SkipNow()
	}
}

func TestSMTPBannerValidation(t *testing.T) {
	const host = "mail.example.org"
	sc := ServerConfig{Hostname: host}
	sc.SMTPBanner = strings.Repeat("x", 512-len("220 "+host+" \r\n"))
	if err := sc.Validate(); err != nil {
		t.Fatal("512-byte greeting rejected:", err)
	}
	for _, banner := range []string{
		sc.SMTPBanner + "x", "ready\r\n250 OK", "ready\r", "ready\n", "a\x00b", "a\x7fb", "Grüße",
	} {
		sc.SMTPBanner = banner
		if err := sc.Validate(); err == nil || !strings.Contains(err.Error(), "smtp_banner") {
			t.Errorf("expected smtp_banner error for %q, got %v", banner, err)
		}
	}
	sc = ServerConfig{Hostname: host + "\r\n250 OK"}
	if err := sc.Validate(); err == nil || !strings.Contains(err.Error(), "host_name") {
		t.Errorf("expected host_name error for a multiline greeting, got %v", err)
	}
}

func TestBinaryMIMEConfig(t *testing.T) {
	var cfg AppConfig
	if err := cfg.Load([]byte(`{"servers":[
		{"listen_interface":"127.0.0.1:2525"},
		{"listen_interface":"127.0.0.1:2526","enable_binarymime":true},
		{"listen_interface":"127.0.0.1:2527","enable_binarymime":false}
	]}`)); err != nil {
		t.Fatal(err)
	}
	for i, sc := range cfg.Servers {
		if sc.EnableBinaryMIME != (i == 1) {
			t.Errorf("unexpected enable_binarymime on %s: %t", sc.ListenInterface, sc.EnableBinaryMIME)
		}
	}
}

// Test the sample config to make sure a valid one is given!
func TestSampleConfig(t *testing.T) {
	fileName := "goguerrilla.conf.sample"
	if jsonBytes, err := os.ReadFile(fileName); err == nil {
		ac := &AppConfig{}
		if err := ac.Load(jsonBytes); err != nil {
			// sample config can have broken tls certs
			if strings.Index(err.Error(), "cannot use TLS config for [127.0.0.1:25") != 0 {
				t.Error("Cannot load config", fileName, "|", err)
				t.FailNow()
			}
		}
	} else {
		t.Error("Error reading", fileName, "|", err)
	}
}

// make sure that we get all the config change events
func TestConfigChangeEvents(t *testing.T) {
	if err := testcert.GenerateCert("mail2.example.com", "", 365*24*time.Hour, false, 2048, "P256", "./tests/"); err != nil {
		t.Error(err)
	}
	defer func() {
		if err := deleteIfExists("./tests/mail2.example.com.cert.pem"); err != nil {
			t.Error(err)
		}
		if err := deleteIfExists("./tests/mail2.example.com.key.pem"); err != nil {
			t.Error(err)
		}
	}()

	confA := &AppConfig{}
	if err := confA.Load([]byte(configJsonA)); err != nil {
		t.Error(err)
	}
	logger, _ := log.GetLogger(confA.LogFile, confA.LogLevel)
	bcfg := backends.BackendConfig{"log_received_mails": true}
	backend, err := backends.New(bcfg, logger)
	if err != nil {
		t.Error("cannot create backend", err)
	}
	app, err := New(confA, backend, logger)
	if err != nil {
		t.Error("cannot create daemon", err)
	}
	// simulate timestamp change

	time.Sleep(time.Second + time.Millisecond*500)
	if err := os.Chtimes(confA.Servers[1].TLS.PrivateKeyFile, time.Now(), time.Now()); err != nil {
		t.Error(err)
	}
	if err := os.Chtimes(confA.Servers[1].TLS.PublicKeyFile, time.Now(), time.Now()); err != nil {
		t.Error(err)
	}

	// Config B
	newconf := &AppConfig{}
	if err := newconf.Load([]byte(configJsonB)); err != nil {
		t.Error(err)
	}
	newconf.Servers[0].LogFile = log.OutputOff.String() // test for log file change
	newconf.LogLevel = log.InfoLevel.String()
	newconf.LogFile = "off"
	expectedEvents := map[Event]bool{
		EventConfigPidFile:         false,
		EventConfigLogFile:         false,
		EventConfigLogLevel:        false,
		EventConfigAllowedHosts:    false,
		EventConfigServerNew:       false, // 127.0.0.1:4654 will be added
		EventConfigServerRemove:    false, // 127.0.0.1:9999 server removed
		EventConfigServerStop:      false, // 127.0.0.1:3333: server (disabled)
		EventConfigServerLogFile:   false, // 127.0.0.1:2526
		EventConfigServerLogReopen: false, // 127.0.0.1:2527
		EventConfigServerTimeout:   false, // 127.0.0.1:2526 timeout
		//"server_change:tls_config":    false, // 127.0.0.1:2526
		EventConfigServerMaxClients: false, // 127.0.0.1:2526
		EventConfigServerTLSConfig:  false, // 127.0.0.1:2527 timestamp changed on certificates
	}
	toUnsubscribe := map[Event]func(c *AppConfig){}
	toUnsubscribeSrv := map[Event]func(c *ServerConfig){}

	for event := range expectedEvents {
		// Put in anon func since range is overwriting event
		func(e Event) {
			if strings.Contains(e.String(), "config_change") {
				f := func(c *AppConfig) {
					expectedEvents[e] = true
				}
				_ = app.Subscribe(event, f)
				toUnsubscribe[event] = f
			} else {
				// must be a server config change then
				f := func(c *ServerConfig) {
					expectedEvents[e] = true
				}
				_ = app.Subscribe(event, f)
				toUnsubscribeSrv[event] = f
			}

		}(event)
	}

	// emit events
	newconf.EmitChangeEvents(confA, app)
	// unsubscribe
	for unevent, unfun := range toUnsubscribe {
		_ = app.Unsubscribe(unevent, unfun)
	}
	for unevent, unfun := range toUnsubscribeSrv {
		_ = app.Unsubscribe(unevent, unfun)
	}
	for event, val := range expectedEvents {
		if val == false {
			t.Error("Did not fire config change event:", event)
			t.FailNow()
		}
	}

	// don't forget to reset
	if err := os.Truncate(confA.LogFile, 0); err != nil {
		t.Error(err)
	}
}

// xclient_authorized_hosts takes IP addresses and CIDR networks; anything else
// must be rejected when the config is loaded, not when the first XCLIENT arrives.
func TestXClientAuthorizedHostsConfig(t *testing.T) {
	load := func(hosts string) (*AppConfig, error) {
		ac := &AppConfig{}
		err := ac.Load([]byte(`{
			"log_file": "./tests/testlog",
			"servers": [{
				"is_enabled": true,
				"listen_interface": "127.0.0.1:2526",
				"xclient_on": true,
				"xclient_authorized_hosts": ` + hosts + `
			}]
		}`))
		return ac, err
	}

	ac, err := load(`["10.0.0.5", "192.0.2.0/24", "2001:db8::/32"]`)
	if err != nil {
		t.Fatal("valid xclient_authorized_hosts rejected:", err)
	}
	if got := strings.Join(ac.Servers[0].XClientAuthorizedHosts, ","); got != "10.0.0.5,192.0.2.0/24,2001:db8::/32" {
		t.Error("xclient_authorized_hosts not loaded, got:", got)
	}

	for _, hosts := range []string{
		`["10.0.0.5", "proxy.example.net"]`,
		`["10.0.0.0/33"]`,
		`["fe80::1%eth0/64"]`,
		`[""]`,
	} {
		if _, err := load(hosts); err == nil {
			t.Errorf("expected %s to be rejected", hosts)
		} else if !strings.Contains(err.Error(), "xclient_authorized_hosts") {
			t.Errorf("error for %s should name xclient_authorized_hosts, got: %v", hosts, err)
		}
	}
}

// proxy_authorized_hosts takes IP addresses and CIDR networks, like
// xclient_authorized_hosts; anything else must be rejected when the config is
// loaded, not when the first connection arrives.
func TestProxyAuthorizedHostsConfig(t *testing.T) {
	load := func(hosts string) (*AppConfig, error) {
		ac := &AppConfig{}
		err := ac.Load([]byte(`{
			"log_file": "./tests/testlog",
			"servers": [{
				"is_enabled": true,
				"listen_interface": "127.0.0.1:2526",
				"proxyon": true,
				"proxy_authorized_hosts": ` + hosts + `
			}]
		}`))
		return ac, err
	}

	ac, err := load(`["10.0.0.5", "192.0.2.0/24", "2001:db8::/32"]`)
	if err != nil {
		t.Fatal("valid proxy_authorized_hosts rejected:", err)
	}
	if got := strings.Join(ac.Servers[0].ProxyAuthorizedHosts, ","); got != "10.0.0.5,192.0.2.0/24,2001:db8::/32" {
		t.Error("proxy_authorized_hosts not loaded, got:", got)
	}

	for _, hosts := range []string{
		`["10.0.0.5", "lb.example.net"]`,
		`["10.0.0.0/33"]`,
		`["fe80::1%eth0/64"]`,
		`[""]`,
	} {
		if _, err := load(hosts); err == nil {
			t.Errorf("expected %s to be rejected", hosts)
		} else if !strings.Contains(err.Error(), "proxy_authorized_hosts") {
			t.Errorf("error for %s should name proxy_authorized_hosts, got: %v", hosts, err)
		}
	}

	// a changed list is a config change, the servers have to pick it up on reload
	oldConf, err := load(`["10.0.0.5"]`)
	if err != nil {
		t.Fatal(err)
	}
	newConf, err := load(`["10.0.0.5", "10.0.0.6"]`)
	if err != nil {
		t.Fatal(err)
	}
	if changes := getChanges(oldConf.Servers[0], newConf.Servers[0]); len(changes) == 0 {
		t.Error("a changed proxy_authorized_hosts was not detected as a config change")
	} else if _, ok := changes["ProxyAuthorizedHosts"]; !ok {
		t.Error("expected ProxyAuthorizedHosts among the changes, got:", changes)
	}
}
