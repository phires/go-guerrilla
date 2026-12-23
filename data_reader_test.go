package guerrilla

import (
	"bufio"
	"io"
	"math/rand"
	"net/textproto"
	"strings"
	"testing"
	"testing/iotest"
)

// readData reads the mail data from in with a dataReader, the way the server
// does. It returns the data, what is left of the input after it, and the error
// that ended the read (nil if the end of data indicator was found).
func readData(in io.Reader) (data string, rest string, err error) {
	br := bufio.NewReader(in)
	b, err := io.ReadAll(newDataReader(br))
	r, _ := io.ReadAll(br)
	return string(b), string(r), err
}

func TestDataReader(t *testing.T) {
	cases := []struct {
		name string
		in   string
		data string
		rest string
		err  error
	}{
		{"standard message",
			"Subject: x\r\n\r\nbody\r\n.\r\nQUIT\r\n", "Subject: x\n\nbody\n", "QUIT\r\n", nil},
		{"empty message",
			".\r\nQUIT\r\n", "", "QUIT\r\n", nil},
		{"dot-stuffed lines lose one dot",
			"..one\r\n...two\r\n.. \r\n....\r\n.\r\n", ".one\n..two\n. \n...\n", "", nil},
		{"a dot in the middle of a line is data",
			"a.b\r\na .\r\n.\r\n", "a.b\na .\n", "", nil},
		{"lines terminated by bare LF are still lines",
			"one\ntwo\n\n..three\n\r\n.\r\n", "one\ntwo\n\n.three\n\n", "", nil},
		{"a CR that is not followed by LF is data",
			"a\rb\r\rc\r\n\r \r\n.\r\n", "a\rb\r\rc\n\r \n", "", nil},
		{"CR CR LF is a CR followed by a line end",
			"a\r\r\nb\r\n.\r\n", "a\r\nb\n", "", nil},
		{"a dot-stuffed line may start with a CR",
			"a\r\n.\rb\r\n.\r\n", "a\n\rb\n", "", nil},

		// The three sequences that net/textproto's DotReader takes for the end of
		// the data. None of them is, the lone dot is dropped and the data goes on
		// until the real <CRLF>.<CRLF>.
		{"<LF>.<LF> does not end the data",
			"body\n.\nMAIL FROM:<x@y.example>\r\n.\r\n", "body\nMAIL FROM:<x@y.example>\n", "", nil},
		{"<CRLF>.<LF> does not end the data",
			"body\r\n.\nMAIL FROM:<x@y.example>\r\n.\r\n", "body\nMAIL FROM:<x@y.example>\n", "", nil},
		{"<LF>.<CRLF> does not end the data",
			"body\n.\r\nMAIL FROM:<x@y.example>\r\n.\r\n", "body\nMAIL FROM:<x@y.example>\n", "", nil},
		{"<LF>.<CRLF> at the end of the input is not the end of the data",
			"body\n.\r\n", "body\n", "", io.ErrUnexpectedEOF},
		{"an empty line terminated by bare LF before the dot",
			"body\r\n\n.\r\nmore\r\n.\r\n", "body\n\nmore\n", "", nil},
		{"lone dots with a bare LF in a row are all dropped",
			"a\r\n.\n.\n.\nb\r\n.\r\n", "a\nb\n", "", nil},
		// the dropped dot was terminated by <CRLF>, so a dot that follows it is
		// preceded by a <CRLF>: that is the standard end of data for everybody
		{"a dot after a dropped dot that ended with <CRLF>",
			"a\n.\r\n.\r\nQUIT\r\n", "a\n", "QUIT\r\n", nil},
		{"<CR>.<CR> is data",
			"a\r.\rb\r\n.\r\n", "a\r.\rb\n", "", nil},
		{"<CRLF>.<CR> is a dot-stuffed line",
			"a\r\n.\rMAIL\r\n.\r\n", "a\n\rMAIL\n", "", nil},

		{"input ends before the end of the data",
			"Subject: x\r\n\r\nbody\r\n", "Subject: x\n\nbody\n", "", io.ErrUnexpectedEOF},
		{"input ends in the middle of a line",
			"abc", "abc", "", io.ErrUnexpectedEOF},
		{"input ends after the dot",
			"abc\r\n.", "abc\n", "", io.ErrUnexpectedEOF},
		{"input ends after the dot and a CR",
			"abc\r\n.\r", "abc\n", "", io.ErrUnexpectedEOF},
		{"no input at all",
			"", "", "", io.ErrUnexpectedEOF},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			data, rest, err := readData(strings.NewReader(c.in))
			if err != c.err {
				t.Errorf("expected error %v, got %v", c.err, err)
			}
			if data != c.data {
				t.Errorf("expected data %q, got %q", c.data, data)
			}
			if rest != c.rest {
				t.Errorf("expected %q to be left of the input, got %q", c.rest, rest)
			}

			// the result must not depend on how the input arrives, or on the size
			// of the buffer it is read into
			br := bufio.NewReader(iotest.OneByteReader(strings.NewReader(c.in)))
			b, err := io.ReadAll(iotest.OneByteReader(newDataReader(br)))
			if err != c.err || string(b) != c.data {
				t.Errorf("byte by byte: expected %q, %v, got %q, %v", c.data, c.err, b, err)
			}
			if r, _ := io.ReadAll(br); string(r) != c.rest {
				t.Errorf("byte by byte: expected %q to be left of the input, got %q", c.rest, r)
			}
		})
	}
}

// For input that follows the standard - every line terminated by <CRLF> - the
// dataReader has to give exactly what the net/textproto DotReader gave, which it
// replaced. They differ only in what they make of bare LFs around a lone dot.
func TestDataReaderMatchesDotReaderOnStandardInput(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	pieces := []string{"a", "bc", ".", "..", " ", "\t", "\r\n", "\r\n", "\r\n.", "\r\n..", "x.y", "Subject: z"}
	for i := 0; i < 2000; i++ {
		var sb strings.Builder
		for n := rnd.Intn(30); n > 0; n-- {
			sb.WriteString(pieces[rnd.Intn(len(pieces))])
		}
		// the end of the data, and something after it
		sb.WriteString("\r\n.\r\nNOOP\r\n")
		in := sb.String()

		data, rest, err := readData(strings.NewReader(in))

		br := bufio.NewReader(strings.NewReader(in))
		want, wantErr := io.ReadAll(textproto.NewReader(br).DotReader())
		wantRest, _ := io.ReadAll(br)

		if err != wantErr || data != string(want) || rest != string(wantRest) {
			t.Fatalf("input %q:\n got %q, rest %q, %v\nwant %q, rest %q, %v",
				in, data, rest, err, want, wantRest, wantErr)
		}
	}
}

// An error of the underlying reader is passed on as it is: the server tells the
// read limit and a timeout apart by it.
func TestDataReaderPassesErrorsOn(t *testing.T) {
	alr := newAdjustableLimitedReader(strings.NewReader("Subject: x\r\n\r\n"+strings.Repeat("x", 100)+"\r\n.\r\n"), 50)
	b, err := io.ReadAll(newDataReader(bufio.NewReader(alr)))
	if err != ErrLineLimitExceeded {
		t.Errorf("expected ErrLineLimitExceeded, got %v", err)
	}
	if len(b) > 50 {
		t.Errorf("read %d bytes, more than the limit of 50", len(b))
	}
}
