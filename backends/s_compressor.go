package backends

import (
	"compress/zlib"
	"context"
	"io"
	"sync"
)

func init() {
	Svc.AddStreamProcessor("StreamCompressor", StreamCompressor)
}

var streamCompressors sync.Pool

type streamCompressor struct {
	writer *zlib.Writer
}

// StreamCompressor sends a single zlib stream to the next processor. Its input
// is the stream at this point in the chain, before any classic delivery headers.
func StreamCompressor(_ context.Context, _ MessageMetadata, next io.Writer) (StreamProcessor, error) {
	// zlib expects the destination to report short writes as errors.
	dst := io.MultiWriter(next)
	w, _ := streamCompressors.Get().(*zlib.Writer)
	if w != nil {
		w.Reset(dst)
	} else {
		var err error
		w, err = zlib.NewWriterLevel(dst, zlib.BestSpeed)
		if err != nil {
			return nil, err
		}
	}
	return &streamCompressor{writer: w}, nil
}

func (c *streamCompressor) Write(p []byte) (int, error) {
	return c.writer.Write(p)
}

func (c *streamCompressor) Commit() error {
	// Close flushes the last compressed block and checksum, leaving next open.
	if err := c.writer.Close(); err != nil {
		return err
	}
	// The pool must never keep another processor or message alive.
	c.writer.Reset(io.Discard)
	streamCompressors.Put(c.writer)
	c.writer = nil
	return nil
}

func (c *streamCompressor) Abort() {
	// Closing here would turn a partial message into a valid zlib stream.
	c.writer = nil
}
