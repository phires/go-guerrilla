package backends

import (
	"context"
	"fmt"
	"net"
	"time"

	"blitiri.com.ar/go/spf"
	"github.com/phires/go-guerrilla/mail"
)

// ----------------------------------------------------------------------------------
// Processor Name: spf
// ----------------------------------------------------------------------------------
// Description   : Checks the sender against the SPF record of its domain (RFC 7208)
// ----------------------------------------------------------------------------------
// Config Options: none
// --------------:-------------------------------------------------------------------
// Input         : e.RemoteIP, e.MailFrom, e.Helo
// ----------------------------------------------------------------------------------
// Output        : none
// ----------------------------------------------------------------------------------
//
// The email is refused if the client at e.RemoteIP is not allowed to send for
// the domain of e.MailFrom. For the null sender (a bounce) the HELO name is
// checked instead, as postmaster@<e.Helo>.
//
// A "fail" is answered with a 5xx. A check that could not be completed - DNS
// trouble, a timeout, no client address - is answered with a 4xx, so that the
// sender tries again. Every other result lets the email through.
//
// The check runs when the email is saved, that is after its data was received.
// There is no hook yet to run it at MAIL FROM time.
func init() {
	processors["spf"] = func() Decorator {
		return SPF()
	}
}

// spfTimeout is the time that the DNS lookups of one SPF check may take
// altogether. RFC 7208 4.6.4 asks for a limit, of at least 20 seconds, and for
// the result to be "temperror" when it is exceeded. Without a limit, the lookups -
// up to ten of them, against name servers that the sender picks - keep a worker
// for as long as those servers care to take.
var spfTimeout = 20 * time.Second

// spfResolver does the DNS lookups of the SPF check, nil stands for the resolver
// of the net package. The tests replace it.
var spfResolver spf.DNSResolver

// spfCheck evaluates SPF for the email in e: is the client at e.RemoteIP allowed
// to send mail for the sender's domain?
//
// The identity that gets checked is the sender, e.MailFrom. A bounce has none,
// for that RFC 7208 2.4 defines the identity to be postmaster@<HELO name>.
// Skipping the check instead would let every client around SPF by simply sending
// MAIL FROM:<>.
func spfCheck(e *mail.Envelope) (spf.Result, error) {
	ip := net.ParseIP(e.RemoteIP)
	if ip == nil {
		// Without the client's address there is nothing to check the record
		// against. That is not a reason to let the email through: the address is
		// missing because of how we were reached (a PROXY header saying UNKNOWN, a
		// connection that isn't TCP), not because of who is sending.
		return spf.TempError, fmt.Errorf("the client address %q is not an IP address", e.RemoteIP)
	}
	sender := e.MailFrom.String()
	if e.MailFrom.IsEmpty() {
		if e.Helo == "" || net.ParseIP(e.Helo) != nil {
			// no HELO name, or an address literal: there is no domain to ask (RFC 7208 2.3)
			return spf.None, nil
		}
		sender = "postmaster@" + e.Helo
	}
	ctx, cancel := context.WithTimeout(context.Background(), spfTimeout)
	defer cancel()
	opts := []spf.Option{spf.WithContext(ctx)}
	if spfResolver != nil {
		opts = append(opts, spf.WithResolver(spfResolver))
	}
	res, err := spf.CheckHostWithSender(ip, e.Helo, sender, opts...)
	if ctxErr := ctx.Err(); ctxErr != nil {
		// we ran out of time, whatever the library made of the interrupted lookup
		return spf.TempError, fmt.Errorf("the SPF check took longer than %s: %w", spfTimeout, ctxErr)
	}
	return res, err
}

func SPF() Decorator {
	return func(p Processor) Processor {
		return ProcessWith(func(e *mail.Envelope, task SelectTask) (Result, error) {
			switch task {
			case TaskSaveMail, TaskTest:
				res, err := spfCheck(e)
				if err != nil {
					Log().WithError(err).Error("SPF error: ", err)
				}
				switch res {
				case spf.Fail:
					Log().Debugln("SPF fail result:", res)
					return NewResult("556 5.7.0 Unauthorized sender. Email blocked due to policy reasons."), SpfError
				case spf.TempError:
					// We don't know whether the client may send for this domain. Neither
					// accept the email on that basis nor refuse it for good: the sender
					// is to try again (RFC 7208 8.6).
					Log().Debugln("SPF temperror result:", res)
					return NewResult("451 4.4.3 SPF check could not be completed, please try again later."), SpfError
				}
				Log().Debugln("SPF pass result:", res)
			}
			// next processor
			return p.Process(e, task)
		})
	}
}
