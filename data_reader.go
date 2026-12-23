package guerrilla

import (
	"bufio"
	"io"
)

// dataReader reads the mail data that follows a DATA command, up to and without
// the end of data indicator. Like the net/textproto DotReader that it replaces,
// it removes the dot-stuffing and hands out the lines terminated by a single LF.
//
// What it does differently is to end the data on nothing but <CRLF>.<CRLF>.
// DotReader takes a lone dot as the end of the data however its line and the line
// before it are terminated, which makes <LF>.<LF>, <CRLF>.<LF> and <LF>.<CRLF> end
// the message as well. That is what SMTP smuggling is built on: a relay which is
// strict about the end of data forwards such a sequence as part of the message
// body, a server which isn't ends the message there and takes the rest of the
// body for the next commands - a second message, with an envelope of the
// attacker's choosing, that arrives from the relay's address. RFC 5321 4.1.1.4
// rules it out: "the sequence <LF>.<LF> (bare line feeds, without carriage
// returns) MUST NOT be treated as equivalent to <CRLF>.<CRLF> as the end of mail
// data indication".
//
// The rules, the same that Postfix applies with smtpd_forbid_bare_newline =
// normalize:
//
//   - A line ends with LF. <CRLF> is the standard terminator, a bare LF is still
//     accepted as one, since plenty of legitimate senders mix the two. Either
//     comes out as a single LF. A CR that isn't followed by LF is data.
//   - A line that starts with a dot and has more to it loses that dot (RFC 5321
//     4.5.2).
//   - A line that is a lone dot ends the data only if it is terminated by <CRLF>
//     and the line before it was too. The first line of the data counts as
//     following a <CRLF>, the one of the DATA command.
//   - Any other lone dot is dropped. It can't be the end of the data, and it must
//     not get stored either, where it would be waiting for the next software that
//     is lenient about line endings.
type dataReader struct {
	r     *bufio.Reader
	state dataReaderState
	// crlf is true if the line before the current one was terminated by <CRLF>
	crlf bool
}

type dataReaderState int

const (
	dataBeginLine dataReaderState = iota // at the beginning of a line
	dataDot                              // read a dot at the beginning of a line
	dataDotCR                            // read a dot and a CR at the beginning of a line
	dataCR                               // read a CR, it may be the first half of a <CRLF>
	dataInLine                           // in the middle of a line
	dataEnd                              // read the end of data indicator
)

// newDataReader returns a dataReader that reads the mail data from r. It reads
// exactly up to the end of the data, whatever follows stays in r.
func newDataReader(r *bufio.Reader) *dataReader {
	return &dataReader{r: r, crlf: true}
}

// Read implements io.Reader. It returns io.EOF once the end of data indicator was
// read, and io.ErrUnexpectedEOF if the input ends before that.
func (d *dataReader) Read(b []byte) (n int, err error) {
	for n < len(b) && d.state != dataEnd {
		var c byte
		c, err = d.r.ReadByte()
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			break
		}
		switch d.state {
		case dataBeginLine:
			switch c {
			case '.':
				d.state = dataDot
				continue
			case '\r':
				d.state = dataCR
				continue
			case '\n':
				// an empty line, terminated by a bare LF
				d.crlf = false
			default:
				d.state = dataInLine
			}

		case dataDot:
			switch c {
			case '\r':
				d.state = dataDotCR
				continue
			case '\n':
				// a lone dot terminated by a bare LF: not the end of data, drop it
				d.crlf = false
				d.state = dataBeginLine
				continue
			default:
				// a dot-stuffed line, the dot is gone and c is its first character
				d.state = dataInLine
			}

		case dataDotCR:
			if c == '\n' {
				// A lone dot terminated by <CRLF>. It is the end of the data if the
				// line before it was terminated the same way, otherwise it's dropped.
				if d.crlf {
					d.state = dataEnd
				} else {
					d.state = dataBeginLine
				}
				d.crlf = true
				continue
			}
			// A dot-stuffed line that starts with a CR which isn't part of a <CRLF>.
			// Hand out the CR, c gets its turn in the next round.
			_ = d.r.UnreadByte()
			c = '\r'
			d.state = dataInLine

		case dataCR:
			if c == '\n' {
				d.crlf = true
				d.state = dataBeginLine
				break
			}
			// The CR wasn't part of a <CRLF>, so it is data. Hand it out, c gets
			// its turn in the next round.
			_ = d.r.UnreadByte()
			c = '\r'
			d.state = dataInLine

		case dataInLine:
			switch c {
			case '\r':
				d.state = dataCR
				continue
			case '\n':
				// a line terminated by a bare LF
				d.crlf = false
				d.state = dataBeginLine
			}
		}
		b[n] = c
		n++
	}
	if err == nil && d.state == dataEnd {
		err = io.EOF
	}
	return n, err
}
