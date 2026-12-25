package mail

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestHeaderParserMatchesEnvelopeAtEverySplit(t *testing.T) {
	for _, raw := range []string{
		"Subject: =?UTF-8?Q?Gr=C3=BC=C3=9Fe?=\r\nX-Test: one\r\n\ttwo\r\nX-Test: three\r\n\r\n\x00body",
		"Received: one\nReceived: two\nSubject: folded\n subject\n\nSubject: body\n\n",
		"Subject: mixed\n\r\nbody",
		"\r\n\x00\n", "\nbody", "", "Subject: no separator\r\n", "bad line\n\n",
	} {
		var classic Envelope
		classic.Data.WriteString(raw)
		want := classic.ParseHeaders()
		for i := 0; i <= len(raw); i++ {
			var parser HeaderParser
			parser.Feed([]byte(raw[:i]))
			parser.Feed([]byte(raw[i:]))
			header, subject, err := parser.Parse()
			if (err == nil) != (want == nil) || err != nil && err.Error() != want.Error() ||
				!reflect.DeepEqual(header, classic.Header) || subject != classic.Subject {
				t.Fatalf("split %d of %q: got %v, %q, %v, want %v, %q, %v",
					i, raw, header, subject, err, classic.Header, classic.Subject, want)
			}
		}
	}
}

func TestHeaderParserStopsAtSeparatorAndLimits(t *testing.T) {
	var parser HeaderParser
	const header = "Subject: test\r\n\r\n"
	if !parser.Feed(append([]byte(header), make([]byte, 1<<20)...)) || string(parser.raw) != header {
		t.Fatal("buffered body bytes or missed the separator")
	}

	parser = HeaderParser{}
	fields := strings.Repeat("X: value\n\tfolded\n", maxHeaderFields)
	for _, b := range []byte(fields) {
		if parser.Feed([]byte{b}) {
			t.Fatal("counted continuation lines as fields")
		}
	}
	if !parser.Feed([]byte("X: extra\n")) {
		t.Fatal("did not stop at the field limit")
	}
	if _, _, err := parser.Parse(); !errors.Is(err, ErrTooManyHeaderFields) {
		t.Fatalf("expected field limit error, got %v", err)
	}

	// A separator ending on the last allowed byte still belongs to the header.
	for _, extra := range []int{0, 1} {
		parser = HeaderParser{}
		long := bytes.Repeat([]byte{'a'}, maxHeaderChunk-2+extra)
		if parser.Feed(long) || !parser.Feed([]byte("\n\n")) || len(parser.raw) != maxHeaderChunk {
			t.Fatal("failed to enforce the header byte limit")
		}
		if parser.complete != (extra == 0) || errors.Is(parser.err, errHeaderNotFound) != (extra == 1) {
			t.Fatalf("wrong result at limit+%d: %v", extra, parser.err)
		}
	}
}
