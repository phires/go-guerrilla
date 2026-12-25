package backends

import (
	"context"
	"io"
)

// A gateway shares its configured SDK client. The upload, block buffer and
// list of staged parts belong to a single SMTP transaction.
type streamObjectStore interface {
	processorInitializer
	openUpload(context.Context, string, string) (StreamProcessor, error)
}

func streamStorage(store streamObjectStore, compressed bool) StreamProcessorConstructor {
	contentType := mailContentType
	if compressed {
		contentType = "application/zlib"
	}
	return func(ctx context.Context, meta MessageMetadata, _ io.Writer) (StreamProcessor, error) {
		return store.openUpload(ctx, meta.QueueID, contentType)
	}
}

// A full block may be staged during receipt. Only Commit may publish an
// object. Small messages (including zero bytes) need only a single PUT.
type blockUpload interface {
	stage([]byte) error
	put([]byte) error
	complete() error
	abort()
}

type streamObject struct {
	upload    blockUpload
	blockSize int
	buf       []byte
	staged    bool
}

func (s *streamObject) Write(data []byte) (int, error) {
	n := 0
	for len(data) > 0 {
		take := min(len(data), s.blockSize-len(s.buf))
		// Avoid reserving an entire multipart buffer for every small mail.
		if need := len(s.buf) + take; need > cap(s.buf) {
			buf := make([]byte, len(s.buf), min(s.blockSize, max(need, 2*cap(s.buf))))
			copy(buf, s.buf)
			s.buf = buf
		}
		s.buf = append(s.buf, data[:take]...)
		data = data[take:]
		n += take
		if len(s.buf) == s.blockSize {
			if err := s.upload.stage(s.buf); err != nil {
				return n, err
			}
			s.staged = true
			s.buf = s.buf[:0]
		}
	}
	return n, nil
}

func (s *streamObject) Commit() error {
	if !s.staged {
		return s.upload.put(s.buf)
	}
	if len(s.buf) > 0 {
		if err := s.upload.stage(s.buf); err != nil {
			return err
		}
	}
	return s.upload.complete()
}

func (s *streamObject) Abort() {
	s.buf = nil
	s.upload.abort()
}
