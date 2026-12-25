package mail

import (
	"bytes"
	"net/textproto"
)

// HeaderParser collects only the header of one message across arbitrary input
// boundaries. Its zero value is ready to use.
type HeaderParser struct {
	raw       []byte
	lineStart int
	fields    headerFields
	complete  bool
	err       error
}

// Feed returns true once the empty separator line or a limit is reached.
// Scan each new byte once, even for long lines split across many chunks.
func (p *HeaderParser) Feed(chunk []byte) bool {
	if p.complete || p.err != nil {
		return true
	}
	chunk = chunk[:min(len(chunk), maxHeaderChunk-len(p.raw))]
	for len(chunk) > 0 {
		n := bytes.IndexByte(chunk, '\n')
		if n < 0 {
			p.raw = append(p.raw, chunk...)
			break
		}
		p.raw = append(p.raw, chunk[:n+1]...)
		chunk = chunk[n+1:]
		p.complete, p.err = p.fields.end(p.raw[p.lineStart : len(p.raw)-1])
		if p.complete || p.err != nil {
			return true
		}
		p.lineStart = len(p.raw)
	}
	if len(p.raw) == maxHeaderChunk {
		p.err = errHeaderNotFound
		return true
	}
	return false
}

// Parse returns the MIME fields and decoded subject using the same rules as
// Envelope.ParseHeaders. Call after Feed returns true or at EOF.
func (p *HeaderParser) Parse() (textproto.MIMEHeader, string, error) {
	if p.err != nil {
		return nil, "", p.err
	}
	if !p.complete {
		return nil, "", errHeaderNotFound
	}
	var e Envelope
	err := e.decodeHeader(p.raw)
	return e.Header, e.Subject, err
}
