package backends

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/phires/go-guerrilla/log"
	"github.com/phires/go-guerrilla/mail"
	"github.com/sirupsen/logrus"
)

func TestStreamConfiguration(t *testing.T) {
	for _, cfg := range []BackendConfig{nil, {"processing_mode": "legacy"}} {
		if sc, err := parseStreamConfig(cfg); err != nil || sc != nil {
			t.Fatalf("expected no stream for %v, got %+v, %v", cfg, sc, err)
		}
	}
	for _, cfg := range []BackendConfig{
		{"processing_mode": "stream"},
		{"processing_mode": "stream", "stream_process": "StreamMetrics"},
		{"processing_mode": "stream", "stream_process": "StreamS3|StreamChecksum"},
		{"processing_mode": "stream", "stream_process": "StreamAzureBlob|StreamS3"},
		{"processing_mode": "stream", "stream_process": "StreamS3", "save_process": "Debugger"},
		{"processing_mode": "stream", "stream_process": "StreamAzureBlob", "stream_error_policy": "observe"},
		{"processing_mode": "legacy", "stream_error_policy": "required"},
		{"processing_mode": "hybrid", "stream_process": "StreamAzureBlob"},
		{"processing_mode": "hybrid"},
		{"processing_mode": true},
		{"stream_process": "StreamChecksum"},
		{"processing_mode": "hybrid", "stream_process": "StreamChecksum|"},
		{"processing_mode": "hybrid", "stream_process": "Hasher"},
		{"processing_mode": "hybrid", "stream_process": "StreamCompressor|streamheadersparser"},
		{"processing_mode": "hybrid", "stream_process": "StreamHeadersParser|StreamHeadersParser"},
		{"processing_mode": "hybrid", "stream_process": "StreamMetrics", "stream_error_policy": "required"},
		{"processing_mode": "hybrid", "stream_process": "StreamMetrics", "stream_timeout": "0s"},
		{"processing_mode": "hybrid", "stream_process": "StreamMetrics", "stream_timeout": 5},
	} {
		if _, err := parseStreamConfig(cfg); err == nil {
			t.Errorf("parsed invalid stream configuration %v", cfg)
		}
		gw := &BackendGateway{}
		if err := gw.Initialize(cfg); err == nil || gw.GetState() != BackendStateError {
			t.Errorf("accepted invalid stream configuration %v", cfg)
		}
	}
}

func TestStreamDeliveryCapacityAndReload(t *testing.T) {
	var puts atomic.Int32
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body io.Reader = r.Body
		if r.Header.Get("Content-Encoding") == "aws-chunked" {
			body = httputil.NewChunkedReader(body)
		}
		n, err := io.Copy(io.Discard, body)
		if r.Method != http.MethodPut || n != 0 || err != nil {
			t.Errorf("unexpected request: %s (%d bytes, %v)", r.Method, n, err)
		}
		puts.Add(1)
	}))
	t.Cleanup(store.Close)
	cfg := s3TestConfig(store)
	delete(cfg, "save_process")
	cfg["processing_mode"] = "stream"
	cfg["stream_process"] = "streams3"
	cfg["stream_error_policy"] = "required"
	cfg["save_workers_size"] = 1
	gw := startObjectBackend(t, cfg).(*BackendGateway)
	e := mail.NewEnvelope("127.0.0.1", 1)
	first := gw.OpenStream(e)
	if first == nil || !first.Required() || first.Failed() {
		t.Fatal("first delivery was not admitted")
	}
	if err := gw.ValidateRcpt(e); err != nil {
		t.Fatalf("validation failed while receiving mail: %v", err)
	}
	// A buffered transaction from before a reload must never go through
	// the no-op save stack of a stream-only backend.
	if res := gw.Process(e, TaskSaveMail); res.Code() != 451 {
		t.Fatalf("buffered save returned %v", res)
	}
	checkRefused := func(o *Observation) {
		t.Helper()
		if o == nil || !o.Required() || !o.Failed() {
			t.Fatal("expected a failed delivery without buffered fallback")
		}
		if n, err := o.Write([]byte("body")); n != 4 || err != nil {
			t.Fatalf("failed to drain input: %d, %v", n, err)
		}
		o.Finish()
		if res := o.DeliveryResult(); res.Code() != 451 {
			t.Fatalf("failed delivery returned %v", res)
		}
	}
	checkRefused(gw.OpenStream(e))
	if err := gw.Shutdown(); err != nil {
		t.Fatal(err)
	}
	checkRefused(gw.OpenStream(e))
	if err := gw.Reinitialize(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}
	checkRefused(first)
	next := gw.OpenStream(e)
	next.Finish()
	if res := next.DeliveryResult(); res.Code() != 250 || next.Failed() || puts.Load() != 1 {
		t.Fatalf("delivery after restart: %v, %d uploads", res, puts.Load())
	}
}

func streamGateway(t *testing.T, name, timeout string) *BackendGateway {
	t.Helper()
	cfg := BackendConfig{"processing_mode": "hybrid", "stream_process": name, "stream_timeout": timeout}
	logger, _ := log.GetLogger("off", "info")
	b, err := New(cfg, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := b.Shutdown(); err != nil {
			t.Error(err)
		}
	})
	return b.(*BackendGateway)
}

func TestStreamBuiltinResults(t *testing.T) {
	gw := streamGateway(t, "streamchecksum | STREAMMETRICS", "")
	var output bytes.Buffer
	logger := &log.HookedLogger{Logger: logrus.New()}
	logger.Out = &output
	old := Log()
	defer Svc.SetMainlog(old)
	Svc.SetMainlog(logger)

	obs := gw.OpenStream(testEnvelope())
	body := []byte("first\x00\r\n.\r\nlast")
	sum := fmt.Sprintf("%x", sha256.Sum256(body))
	obs.Write(body[:4])
	obs.Write(body[4:])
	clear(body)
	obs.Finish()
	select {
	case <-obs.ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("observer did not finish")
	}
	if err := gw.Shutdown(); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"sha256=" + sum, fmt.Sprintf("bytes=%d", len(body)), "queue_id=abc12345", "elapsed="} {
		if !strings.Contains(output.String(), field) {
			t.Errorf("expected %q in %s", field, output.String())
		}
	}
}

type probeProcessor struct {
	io.Writer
	commit func() error
	abort  func()
}

func (p *probeProcessor) Commit() error { return p.commit() }
func (p *probeProcessor) Abort()        { p.abort() }

type shortStreamWriter struct{}

func (shortStreamWriter) Write([]byte) (int, error) { return 0, nil }

func TestStreamProcessorLifecycle(t *testing.T) {
	for _, tc := range []struct {
		fail string
		want string
	}{
		{"", "open B,open A,commit A,commit B"},
		{"open", "open B,open A,abort B"},
		{"write", "open B,open A,abort A,abort B"},
		{"commit", "open B,open A,commit A,abort A,abort B"},
		{"abort panic", "open B,open A,abort A,abort B"},
	} {
		t.Run(tc.fail, func(t *testing.T) {
			var events []string
			var data bytes.Buffer
			for _, name := range []string{"A", "B"} {
				Svc.AddStreamProcessor("probe"+name, func(_ context.Context, meta MessageMetadata, next io.Writer) (StreamProcessor, error) {
					events = append(events, "open "+name)
					if meta.RcptTo[0] != "test@example.com" {
						t.Error("shared recipient list")
					}
					meta.RcptTo[0] = "changed"
					if name == "A" && tc.fail == "open" {
						return nil, errors.New("open")
					}
					writer := next
					if name == "B" {
						writer = io.MultiWriter(&data, next)
					} else if tc.fail == "write" || tc.fail == "abort panic" {
						writer = shortStreamWriter{}
					}
					return &probeProcessor{Writer: writer, commit: func() error {
						events = append(events, "commit "+name)
						if name == "A" {
							if tc.fail == "commit" {
								return errors.New("commit")
							}
							_, err := next.Write([]byte("!"))
							return err
						}
						return nil
					}, abort: func() {
						events = append(events, "abort "+name)
						if name == "A" && tc.fail == "abort panic" {
							panic("failure during cleanup")
						}
					}}, nil
				})
			}
			gw := streamGateway(t, "probeA|probeB", "")
			e := testEnvelope()
			obs := gw.OpenStream(e)
			e.RcptTo[0].User = "reused"
			if n, err := obs.Write([]byte("message")); n != 7 || err != nil {
				t.Fatalf("observer failure reached the caller: %d %v", n, err)
			}
			obs.Finish()
			select {
			case <-obs.ctx.Done():
			case <-time.After(3 * time.Second):
				t.Fatal("stream did not finish")
			}
			if err := gw.Shutdown(); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(events, ","); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			if tc.fail == "" && data.String() != "message!" {
				t.Errorf("downstream data %q", data.String())
			}
		})
	}
}

func TestStreamCancellation(t *testing.T) {
	for _, reason := range []string{"queue full", "timeout", "shutdown"} {
		t.Run(reason, func(t *testing.T) {
			entered := make(chan struct{})
			aborted := make(chan struct{})
			Svc.AddStreamProcessor("wait", func(ctx context.Context, _ MessageMetadata, _ io.Writer) (StreamProcessor, error) {
				close(entered)
				<-ctx.Done()
				return &probeProcessor{
					Writer: io.Discard,
					commit: func() error { t.Error("partial stream committed"); return nil },
					abort:  func() { close(aborted) },
				}, nil
			})
			timeout := "1m"
			if reason == "timeout" {
				timeout = "100ms"
			}
			gw := streamGateway(t, "wait", timeout)
			obs := gw.OpenStream(testEnvelope())
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("constructor did not start")
			}
			switch reason {
			case "queue full":
				data := make([]byte, streamBlockSize*streamQueueSize+1)
				if n, err := obs.Write(data); n != len(data) || err != nil {
					t.Fatal("overflow affected delivery")
				}
			case "shutdown":
				if err := gw.Shutdown(); err != nil {
					t.Fatal(err)
				}
				if got := gw.OpenStream(testEnvelope()); got != nil {
					t.Fatal("admitted stream after shutdown")
				}
				if err := gw.Reinitialize(); err != nil {
					t.Fatal(err)
				}
				if err := gw.Start(); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-aborted:
			case <-time.After(3 * time.Second):
				t.Fatal("stream failed to abort")
			}
			obs.Finish()
			if res := gw.Process(testEnvelope(), TaskSaveMail); res.Code() != 250 {
				t.Fatalf("classic save failed: %v", res)
			}
		})
	}
}

func TestStreamLimitDoesNotConsumeSaveWorkers(t *testing.T) {
	gw := streamGateway(t, "StreamMetrics", "")
	e := testEnvelope()
	for i := 0; i < maxObservations; i++ {
		if gw.OpenStream(e) == nil {
			t.Fatalf("stream %d refused before the limit", i+1)
		}
	}
	if gw.OpenStream(e) != nil {
		t.Fatal("observation limit exceeded")
	}
	if res := gw.Process(e, TaskSaveMail); res.Code() != 250 {
		t.Fatalf("saturated observation pool blocked delivery: %v", res)
	}
	// The open streams belong to this generation. Shutdown must release
	// them even though their SMTP clients have not sent a final block.
	if err := gw.Shutdown(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Reinitialize(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}
	stream := gw.OpenStream(e)
	if stream == nil {
		t.Fatal("no observation capacity after restart")
	}
	stream.Abort()
}
