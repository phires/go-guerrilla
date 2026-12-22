package backends

import (
	"context"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/phires/go-guerrilla/log"
	"github.com/phires/go-guerrilla/mail"
)

// fakeSPFResolver answers the DNS lookups of an SPF check from tables, so that
// the tests don't depend on the records that some domain publishes today, or on
// a network at all.
type fakeSPFResolver struct {
	// the SPF record of a domain
	txt map[string]string
	// names that resolve to an address
	addrs map[string]bool
	// domains whose lookups fail with a temporary error
	flaky map[string]bool
	// domains whose lookups don't return before the context is done or release
	// is closed, like those of a name server that doesn't answer
	hang    map[string]bool
	release chan struct{}
}

func (f *fakeSPFResolver) notFound(name string) error {
	return &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
}

func (f *fakeSPFResolver) LookupTXT(ctx context.Context, name string) ([]string, error) {
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	if f.hang[name] {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-f.release:
			return nil, f.notFound(name)
		}
	}
	if f.flaky[name] {
		return nil, &net.DNSError{Err: "server misbehaving", Name: name, IsTemporary: true}
	}
	if record, ok := f.txt[name]; ok {
		return []string{record}, nil
	}
	return nil, f.notFound(name)
}

func (f *fakeSPFResolver) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if f.addrs[host] {
		return []net.IPAddr{{IP: net.ParseIP("192.0.2.1")}}, nil
	}
	return nil, f.notFound(host)
}

func (f *fakeSPFResolver) LookupMX(ctx context.Context, name string) ([]*net.MX, error) {
	return nil, f.notFound(name)
}

func (f *fakeSPFResolver) LookupAddr(ctx context.Context, addr string) ([]string, error) {
	return nil, f.notFound(addr)
}

// useSPFResolver makes the SPF processor use resolver, and a timeout, until the
// test is over
func useSPFResolver(t *testing.T, resolver *fakeSPFResolver, timeout time.Duration) {
	t.Helper()
	origResolver, origTimeout := spfResolver, spfTimeout
	spfResolver, spfTimeout = resolver, timeout
	if resolver.release == nil {
		resolver.release = make(chan struct{})
	}
	t.Cleanup(func() {
		// let go of any lookup that is still waiting
		close(resolver.release)
		spfResolver, spfTimeout = origResolver, origTimeout
	})
}

func TestSpf(t *testing.T) {
	useSPFResolver(t, &fakeSPFResolver{
		txt: map[string]string{"guerrillamail.com": "v=spf1 ip4:168.119.142.36 -all"},
	}, 5*time.Second)

	e := mail.NewEnvelope("168.119.142.36", 1) //DNS spf ip record
	e.MailFrom = mail.Address{User: "test", Host: "guerrillamail.com"}
	e.Data.WriteString("Subject: Test\n\nThis is a test nbnb nbnb hgghgh nnnbnb nbnbnb nbnbn.")

	l, _ := log.GetLogger("./test_spf.log", "debug")
	g, err := New(BackendConfig{
		"save_process": "SPF",
	}, l)
	if err != nil {
		t.Error(err)
		return
	}
	err = g.Start()
	if err != nil {
		t.Error(err)
		return
	}
	defer func() {
		err := g.Shutdown()
		if err != nil {
			t.Error(err)
		}
	}()
	if gateway, ok := g.(*BackendGateway); ok {
		r := gateway.Process(e, TaskSaveMail)
		if !strings.Contains(r.String(), "250 2.0.0 OK") {
			t.Error("spf processor didn't result with expected result, it said", r)
		}
	}
	// check the log
	if _, err := os.Stat("./test_spf.log"); err != nil {
		t.Error(err)
		return
	}
	if b, err := os.ReadFile("./test_spf.log"); err != nil {
		t.Error(err)
		return
	} else if !strings.Contains(string(b), "SPF pass") {
		t.Error("Log did not contain 'successfully uploaded', the log was: ", string(b))
		return
	}
}

// What the SPF processor makes of a sender. It used to refuse an email only on
// an outright "fail" for the domain in MAIL FROM, and to let everything else
// through - including every bounce, and every check that could not be done.
func TestSpfResults(t *testing.T) {
	const (
		accepted    = "250 2.0.0 OK"
		refused     = "556 5.7.0"
		tryAgain    = "451 4.4.3"
		authorized  = "192.0.2.10"
		someoneElse = "198.51.100.1"
	)
	useSPFResolver(t, &fakeSPFResolver{
		txt: map[string]string{
			"strict.example": "v=spf1 ip4:192.0.2.10 -all",
			"soft.example":   "v=spf1 ip4:192.0.2.10 ~all",
			// the HELO name of a mail server
			"mta.strict.example": "v=spf1 ip4:192.0.2.10 -all",
			// lets a client send that says HELO with a name the domain knows
			"helo-bound.example": "v=spf1 exists:%{h}.known.helo-bound.example -all",
		},
		addrs: map[string]bool{"mta.client.example.known.helo-bound.example": true},
		flaky: map[string]bool{"flaky.example": true},
		hang:  map[string]bool{"silent.example": true},
	}, 200*time.Millisecond)

	l, _ := log.GetLogger(log.OutputOff.String(), "info")
	g, err := New(BackendConfig{
		"save_process": "SPF",
		// far beyond the SPF timeout: if the SPF check doesn't give up by
		// itself, the gateway does, with a different answer
		"gw_save_timeout": "5s",
	}, l)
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

	bounce := mail.Address{NullPath: true}
	from := func(host string) mail.Address { return mail.Address{User: "user", Host: host} }
	cases := []struct {
		name     string
		remoteIP string
		helo     string
		from     mail.Address
		expect   string
	}{
		{"a client that the domain lists", authorized, "mta.client.example", from("strict.example"), accepted},
		{"a client that the domain does not list", someoneElse, "mta.client.example", from("strict.example"), refused},
		{"softfail is not a reason to refuse", someoneElse, "mta.client.example", from("soft.example"), accepted},
		{"a domain without an SPF record", someoneElse, "mta.client.example", from("no-record.example"), accepted},

		// a check that could not be done is not a pass
		{"the lookup fails temporarily", authorized, "mta.client.example", from("flaky.example"), tryAgain},
		{"the name server does not answer", authorized, "mta.client.example", from("silent.example"), tryAgain},
		{"the client's address is unknown", "", "mta.client.example", from("strict.example"), tryAgain},
		{"the client's address is not an IP address", "pipe", "mta.client.example", from("strict.example"), tryAgain},

		// a bounce has no sender, the HELO name stands in for it (RFC 7208 2.4)
		{"a bounce from a client that its HELO domain does not list", someoneElse, "mta.strict.example", bounce, refused},
		{"a bounce from a client that its HELO domain lists", authorized, "mta.strict.example", bounce, accepted},
		{"a bounce, the HELO domain has no SPF record", someoneElse, "mta.client.example", bounce, accepted},
		{"a bounce without a HELO name", someoneElse, "", bounce, accepted},
		{"a bounce, HELO was an address literal", someoneElse, "198.51.100.1", bounce, accepted},

		// the HELO name is passed on as what it is, not replaced by the sender's domain
		{"a record that asks for the HELO name, which fits", someoneElse, "mta.client.example", from("helo-bound.example"), accepted},
		{"a record that asks for the HELO name, which does not fit", someoneElse, "mta.other.example", from("helo-bound.example"), refused},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := mail.NewEnvelope(c.remoteIP, 1)
			e.Helo = c.helo
			e.MailFrom = c.from
			e.PushRcpt(mail.Address{User: "test", Host: "example.com"})
			e.Data.WriteString("Subject: Test\n\nThis is a test.\n")

			start := time.Now()
			result := g.Process(e, TaskSaveMail).String()
			if !strings.HasPrefix(result, c.expect) {
				t.Errorf("expected a reply starting with %q, got %q", c.expect, result)
			}
			if took := time.Since(start); took > 2*time.Second {
				t.Errorf("the check took %v, it has to give up after the SPF timeout", took)
			}
		})
	}
}
