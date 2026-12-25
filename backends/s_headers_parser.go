package backends

import (
	"context"
	"io"
	"net/textproto"
	"slices"
	"sync/atomic"

	"github.com/phires/go-guerrilla/mail"
)

func init() {
	Svc.AddStreamProcessor("StreamHeadersParser", StreamHeadersParser)
}

// StreamHeaders holds the decoded subject and original MIME fields for one
// observation. Err reports a missing, malformed or oversized header.
type StreamHeaders struct {
	Header  textproto.MIMEHeader
	Subject string
	Err     error
}

type streamHeadersKey struct{}
type streamHeadersSlot = atomic.Pointer[StreamHeaders]

// StreamHeadersFromContext returns a snapshot once StreamHeadersParser has
// seen the separator, reached a limit or finished the message. Call from
// Write or Commit with the context passed to the processor constructor.
func StreamHeadersFromContext(ctx context.Context) (StreamHeaders, bool) {
	slot, _ := ctx.Value(streamHeadersKey{}).(*streamHeadersSlot)
	if slot == nil {
		return StreamHeaders{}, false
	}
	h := slot.Load()
	if h == nil {
		return StreamHeaders{}, false
	}
	result := *h
	if h.Header != nil {
		result.Header = make(textproto.MIMEHeader, len(h.Header))
		for name, values := range h.Header {
			result.Header[name] = slices.Clone(values)
		}
	}
	return result, true
}

type streamHeadersParser struct {
	next   io.Writer
	parser *mail.HeaderParser
	slot   *streamHeadersSlot
	result *StreamHeaders
	id     uint64
}

// StreamHeadersParser observes the header without changing any bytes.
// As in HeadersParser, a parse failure does not interrupt later processors.
func StreamHeadersParser(ctx context.Context, meta MessageMetadata, next io.Writer) (StreamProcessor, error) {
	slot, _ := ctx.Value(streamHeadersKey{}).(*streamHeadersSlot)
	return &streamHeadersParser{next: next, parser: new(mail.HeaderParser), slot: slot, id: meta.StreamID}, nil
}

func (p *streamHeadersParser) Write(b []byte) (int, error) {
	if p.parser != nil && p.parser.Feed(b) {
		p.publish()
	}
	return p.next.Write(b)
}

func (p *streamHeadersParser) publish() {
	header, subject, err := p.parser.Parse()
	p.parser = nil
	p.result = &StreamHeaders{Header: header, Subject: subject, Err: err}
	if p.slot != nil {
		p.slot.Store(p.result)
	}
}

func (p *streamHeadersParser) Commit() error {
	if p.parser != nil {
		p.publish()
	}
	// Parser errors can include the offending line. Keep header contents
	// and the subject out of the observation log.
	entry := Log().WithField("stream_id", p.id)
	if p.result.Err != nil {
		entry.Warn("stream headers missing or invalid")
	} else {
		entry.WithField("header_names", len(p.result.Header)).Info("stream headers")
	}
	return nil
}

func (p *streamHeadersParser) Abort() {
	p.parser = nil
}
