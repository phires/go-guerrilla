package backends

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"io"
	"testing"
)

func TestStreamCompressorRoundTrip(t *testing.T) {
	data := bytes.Repeat([]byte("Subject: test\r\n\r\n\x00\xff\r\n.\r\n"), 8192)
	for _, input := range [][]byte{nil, data, []byte("another message")} {
		var dst bytes.Buffer
		p, err := StreamCompressor(context.Background(), MessageMetadata{}, &dst)
		if err != nil {
			t.Fatal(err)
		}
		for off := 0; off < len(input); {
			block := input[off:min(off+701, len(input))]
			n, err := p.Write(block)
			if n != len(block) || err != nil {
				t.Fatalf("write: %d, %v", n, err)
			}
			off += n
		}
		if len(input) > 65536 && dst.Len() <= 2 {
			t.Fatal("expected compressed blocks before Commit")
		}
		if err := p.Commit(); err != nil {
			t.Fatal(err)
		}
		reader, err := zlib.NewReader(&dst)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(reader)
		if err != nil || !bytes.Equal(got, input) {
			t.Fatalf("unexpected decompressed message of length %d, %v", len(got), err)
		}
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStreamCompressorAbortAndErrors(t *testing.T) {
	var dst bytes.Buffer
	p, err := StreamCompressor(context.Background(), MessageMetadata{}, &dst)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Write([]byte("partial")); err != nil {
		t.Fatal(err)
	}
	before := dst.Len()
	p.Abort()
	if dst.Len() != before {
		t.Fatal("Abort flushed a partial message")
	}
	p, err = StreamCompressor(context.Background(), MessageMetadata{}, shortStreamWriter{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Write([]byte("fail")); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("expected a short write error, got %v", err)
	}
	p.Abort()

	// Accept the zlib header, then fail when Commit flushes the payload.
	p, err = StreamCompressor(context.Background(), MessageMetadata{}, &failAfterHeader{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Write([]byte("small")); err != nil {
		t.Fatal(err)
	}
	if err := p.Commit(); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("expected close error, got %v", err)
	}
	p.Abort()
}

type failAfterHeader struct{ written bool }

func (w *failAfterHeader) Write(b []byte) (int, error) {
	if w.written {
		return 0, io.ErrClosedPipe
	}
	w.written = true
	return len(b), nil
}
