package backends

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"time"
)

func init() {
	Svc.AddStreamProcessor("StreamChecksum", StreamChecksum)
	Svc.AddStreamProcessor("StreamMetrics", StreamMetrics)
}

type streamObserver struct {
	io.Writer
	commit func()
}

func (s *streamObserver) Abort() {}
func (s *streamObserver) Commit() error {
	s.commit()
	return nil
}

// StreamChecksum logs the SHA-256 of the bytes received by this processor.
// It does not change the delivery IDs produced by the classic Hasher.
func StreamChecksum(_ context.Context, meta MessageMetadata, next io.Writer) (StreamProcessor, error) {
	h := sha256.New()
	return &streamObserver{
		Writer: io.MultiWriter(h, next),
		commit: func() {
			Log().WithField("stream_id", meta.StreamID).WithField("queue_id", meta.QueueID).
				WithField("sha256", fmt.Sprintf("%x", h.Sum(nil))).Info("stream checksum")
		},
	}, nil
}

type streamCounter struct{ bytes int64 }

func (c *streamCounter) Write(b []byte) (int, error) {
	c.bytes += int64(len(b))
	return len(b), nil
}

// StreamMetrics logs the observed byte count and elapsed time per message.
func StreamMetrics(_ context.Context, meta MessageMetadata, next io.Writer) (StreamProcessor, error) {
	start := time.Now()
	c := &streamCounter{}
	return &streamObserver{
		Writer: io.MultiWriter(c, next),
		commit: func() {
			Log().WithField("stream_id", meta.StreamID).WithField("queue_id", meta.QueueID).
				WithField("bytes", c.bytes).WithField("elapsed", time.Since(start)).Info("stream metrics")
		},
	}, nil
}
