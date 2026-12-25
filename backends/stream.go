package backends

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/phires/go-guerrilla/mail"
	"github.com/phires/go-guerrilla/response"
)

// StreamingBackend is an optional extension to Backend. OpenStream returns nil
// for buffered delivery without an observer. It must not retain the envelope.
type StreamingBackend interface {
	Backend
	OpenStream(*mail.Envelope) *Observation
}

// MessageMetadata is a snapshot taken before the first message byte. StreamID
// is unique within this process. QueueID is the object ID in stream mode.
// In hybrid mode it may repeat or change during the classic save.
type MessageMetadata struct {
	StreamID                          uint64
	QueueID, RemoteIP, Helo, MailFrom string
	RcptTo                            []string
	BinaryMIME, ESMTP, TLS            bool
}

// StreamProcessor processes one message. Forward writes to the next writer.
// Commit finishes a complete input stream. Only the last stage may publish it.
// Abort releases resources on incomplete input or failure, including a failed
// Commit. Calls are serialized per message. Honor context cancellation and
// never retain the Write buffer or use the next writer after Commit or Abort.
type StreamProcessor interface {
	io.Writer
	Commit() error
	Abort()
}

// StreamProcessorConstructor opens a fresh processor per message. Constructors
// can run concurrently for different messages. The final destination is
// io.Discard in hybrid mode and the configured object store in stream mode.
type StreamProcessorConstructor func(context.Context, MessageMetadata, io.Writer) (StreamProcessor, error)

var streamProcessors sync.Map // lower-case name -> StreamProcessorConstructor
var nextStreamID atomic.Uint64

// AddStreamProcessor registers a stream decorator independently of save_process.
func (s *service) AddStreamProcessor(name string, pc StreamProcessorConstructor) {
	streamProcessors.Store(strings.ToLower(strings.TrimSpace(name)), pc)
}

type streamConfig struct {
	chain        []StreamProcessorConstructor
	timeout      time.Duration
	parseHeaders bool
	store        streamObjectStore
	limit        int
	saveTimeout  time.Duration
}

func parseStreamConfig(cfg BackendConfig) (*streamConfig, error) {
	for _, key := range []string{"processing_mode", "stream_process", "stream_error_policy", "stream_timeout"} {
		if v, present := cfg[key]; present {
			if _, ok := v.(string); !ok {
				return nil, fmt.Errorf("%s must be a string", key)
			}
		}
	}
	mode, _ := cfg["processing_mode"].(string)
	list, _ := cfg["stream_process"].(string)
	policy, _ := cfg["stream_error_policy"].(string)
	timeout, _ := cfg["stream_timeout"].(string)
	if mode == "stream" {
		if policy != "" && policy != "required" {
			return nil, errors.New("processing_mode stream requires stream_error_policy required")
		}
		if save, ok := cfg["save_process"]; ok && save != "" {
			return nil, errors.New("remove save_process when using processing_mode stream")
		}
	} else if policy != "" && policy != "observe" {
		return nil, fmt.Errorf("unsupported stream_error_policy %q, expected observe", policy)
	}
	switch mode {
	case "", "legacy":
		if strings.TrimSpace(list) != "" {
			return nil, errors.New("stream_process requires processing_mode hybrid or stream")
		}
		return nil, nil
	case "hybrid", "stream":
		if strings.TrimSpace(list) == "" {
			return nil, fmt.Errorf("processing_mode %s requires stream_process", mode)
		}
	default:
		return nil, fmt.Errorf("unsupported processing_mode %q, expected legacy, hybrid or stream", mode)
	}

	sc := &streamConfig{timeout: 3 * time.Minute, limit: maxObservations}
	if timeout != "" {
		d, err := time.ParseDuration(timeout)
		if err != nil || d <= 0 {
			return nil, errors.New("stream_timeout must be a positive duration")
		}
		sc.timeout = d
	}
	compressed := false
	for name := range strings.SplitSeq(list, "|") {
		if sc.store != nil {
			return nil, errors.New("the stream storage processor must be last")
		}
		name = strings.TrimSpace(name)
		key := strings.ToLower(name)
		switch key {
		case "streams3", "streamazureblob":
			if mode != "stream" {
				return nil, errors.New("stream storage requires processing_mode stream")
			}
			if key == "streams3" {
				sc.store = &S3Processor{}
			} else {
				sc.store = &AzureBlobProcessor{}
			}
			sc.chain = append(sc.chain, streamStorage(sc.store, compressed))
			continue
		case "streamcompressor":
			compressed = true
		case "streamheadersparser":
			if sc.parseHeaders || compressed {
				return nil, errors.New("use StreamHeadersParser only once and before StreamCompressor")
			}
			sc.parseHeaders = true
		}
		value, _ := streamProcessors.Load(key)
		pc, _ := value.(StreamProcessorConstructor)
		if name == "" || pc == nil {
			return nil, fmt.Errorf("stream processor [%s] not found", name)
		}
		sc.chain = append(sc.chain, pc)
	}
	if mode == "stream" && sc.store == nil {
		return nil, errors.New("processing_mode stream requires StreamS3 or StreamAzureBlob as the last processor")
	}
	return sc, nil
}

// Bound both concurrent observations and queued bytes per message. A slow
// observer loses the entire observation instead of receiving a successful
// Commit for a truncated message. The wait budget covers the whole message,
// never each block, so brief scheduling delays need not cause a drop.
const (
	maxObservations  = 64
	streamQueueSize  = 8
	streamBlockSize  = 32 << 10
	streamWaitBudget = 10 * time.Millisecond
)

type streamPool struct {
	*streamConfig
	ctx    context.Context
	cancel context.CancelFunc
	wg     *sync.WaitGroup
	mu     sync.Mutex
	active int
}

func (sc *streamConfig) start(wg *sync.WaitGroup) *streamPool {
	ctx, cancel := context.WithCancel(context.Background())
	return &streamPool{streamConfig: sc, ctx: ctx, cancel: cancel, wg: wg}
}

// Stop admission before the gateway's last save worker can exit. This keeps
// Add and Wait ordered even if a session loaded the old pool during reload.
func (p *streamPool) shutdown() {
	p.mu.Lock()
	p.cancel()
	p.mu.Unlock()
}

// Observation is the SMTP side of an asynchronous stream. The receiving
// goroutine calls Finish followed by DeliveryResult, or Abort on incomplete input.
type Observation struct {
	id       uint64
	ctx      context.Context
	cancel   context.CancelFunc
	blocks   chan []byte
	wait     time.Duration
	delivery *streamDelivery
}

type streamDelivery struct {
	id      string
	timeout time.Duration
	saved   atomic.Bool
}

// A required stream must never fall back to buffering or to a no-op save
// when admission fails. Keep consuming the SMTP frame before reporting 451.
func refusedDelivery() *Observation {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return &Observation{ctx: ctx, cancel: cancel, blocks: make(chan []byte), delivery: &streamDelivery{}}
}

// OpenStream starts a stream without occupying a validation worker.
func (gw *BackendGateway) OpenStream(e *mail.Envelope) *Observation {
	p := gw.streams.Load()
	if p == nil || gw.GetState() != BackendStateRunning {
		if gw.streamOnly.Load() {
			return refusedDelivery()
		}
		return nil
	}
	p.mu.Lock()
	if p.ctx.Err() != nil || p.active >= p.limit {
		p.mu.Unlock()
		if p.store != nil {
			return refusedDelivery()
		}
		Log().Warn("stream observation skipped: no worker available")
		return nil
	}
	p.active++
	p.wg.Add(1)
	p.mu.Unlock()

	meta := MessageMetadata{
		StreamID:   nextStreamID.Add(1),
		QueueID:    e.QueuedId,
		RemoteIP:   e.RemoteIP,
		Helo:       e.Helo,
		MailFrom:   e.MailFrom.String(),
		BinaryMIME: e.BinaryMIME,
		ESMTP:      e.ESMTP,
		TLS:        e.TLS,
	}
	for i := range e.RcptTo {
		meta.RcptTo = append(meta.RcptTo, e.RcptTo[i].String())
	}
	ctx, cancel := context.WithTimeout(p.ctx, p.timeout)
	if p.parseHeaders {
		ctx = context.WithValue(ctx, streamHeadersKey{}, new(streamHeadersSlot))
	}
	o := &Observation{
		id: meta.StreamID, ctx: ctx, cancel: cancel,
		blocks: make(chan []byte, streamQueueSize), wait: streamWaitBudget,
	}
	if p.store != nil {
		meta.QueueID = rand.Text()
		o.delivery = &streamDelivery{id: meta.QueueID, timeout: p.saveTimeout}
	}
	go func() {
		defer p.wg.Done()
		defer o.cancel()
		defer func() {
			p.mu.Lock()
			p.active--
			p.mu.Unlock()
			if v := recover(); v != nil {
				Log().WithField("stream_id", meta.StreamID).Errorf("stream processor panic: %v", v)
			}
		}()
		if err := o.run(p.chain, meta); err != nil {
			if !errors.Is(err, context.Canceled) {
				Log().WithField("stream_id", meta.StreamID).WithError(err).Warn("message stream failed")
			}
		} else if o.delivery != nil {
			o.delivery.saved.Store(true)
		}
	}()
	return o
}

// Write never reports a failure to the SMTP reader. No reference to a network
// buffer or a pooled envelope crosses into the processor goroutine.
func (o *Observation) Write(b []byte) (int, error) {
	n := len(b)
	for len(b) > 0 && o.ctx.Err() == nil {
		size := min(len(b), streamBlockSize)
		if !o.enqueue(bytes.Clone(b[:size])) {
			o.cancel()
			Log().WithField("stream_id", o.id).Warn("stream observation aborted: queue full")
			break
		}
		b = b[size:]
	}
	return n, nil
}

func (o *Observation) enqueue(block []byte) bool {
	if o.delivery != nil {
		// Apply backpressure instead of dropping a block or growing the queue.
		select {
		case o.blocks <- block:
		case <-o.ctx.Done():
		}
		return true
	}
	select {
	case o.blocks <- block:
		return true
	default:
	}
	if o.wait <= 0 {
		return false
	}
	start := time.Now()
	select {
	case o.blocks <- block:
		o.wait -= time.Since(start)
		return true
	case <-o.ctx.Done():
		return true
	case <-time.After(o.wait):
		return false
	}
}

// Required reports whether this stream owns delivery instead of save_process.
func (o *Observation) Required() bool { return o.delivery != nil }

// Failed reports a failure already known between BDAT chunks.
func (o *Observation) Failed() bool {
	return o.Required() && o.ctx.Err() != nil && !o.delivery.saved.Load()
}

// Finish signals complete input. Only DeliveryResult can wait for storage.
func (o *Observation) Finish() { close(o.blocks) }

// DeliveryResult returns nil for hybrid observations. For stream delivery the
// whole-message deadline remains in effect while the save deadline also runs.
func (o *Observation) DeliveryResult() Result {
	d := o.delivery
	if d == nil {
		return nil
	}
	timer := time.AfterFunc(d.timeout, o.cancel)
	defer timer.Stop()
	<-o.ctx.Done()
	if d.saved.Load() {
		return NewResult(response.Canned.SuccessMessageQueued, response.SP, d.id)
	}
	return NewResult(response.Canned.FailBackendTransaction, " could not save email")
}

// Abort cancels an incomplete stream, including any queued blocks.
func (o *Observation) Abort() { o.cancel() }

func (o *Observation) run(chain []StreamProcessorConstructor, meta MessageMetadata) error {
	// Open from the sink backwards. Commit from the source forwards so that
	// each processor can flush its remaining output into the next one.
	opened := make([]StreamProcessor, len(chain))
	defer func() {
		for _, p := range opened {
			if p != nil {
				o.cancel()
				abortProcessor(p)
			}
		}
	}()
	next := io.Discard
	for i := len(chain) - 1; i >= 0; i-- {
		if err := o.ctx.Err(); err != nil {
			return err
		}
		m := meta
		m.RcptTo = slices.Clone(meta.RcptTo)
		p, err := chain[i](o.ctx, m, next)
		if err != nil {
			return err
		}
		if p == nil {
			return errors.New("nil stream processor")
		}
		opened[i], next = p, p
	}
	if err := o.copyTo(next); err != nil {
		return err
	}
	for i, p := range opened {
		if err := o.ctx.Err(); err != nil {
			return err
		}
		if err := p.Commit(); err != nil {
			return err
		}
		opened[i] = nil
	}
	return nil
}

func (o *Observation) copyTo(dst io.Writer) error {
	for {
		select {
		case <-o.ctx.Done():
			return o.ctx.Err()
		case b, ok := <-o.blocks:
			if !ok {
				return nil
			}
			if err := o.ctx.Err(); err != nil {
				return err
			}
			if n, err := dst.Write(b); err != nil {
				return err
			} else if n != len(b) {
				return io.ErrShortWrite
			}
		}
	}
}

func abortProcessor(p StreamProcessor) {
	defer func() {
		if v := recover(); v != nil {
			Log().Errorf("stream processor panic during abort: %v", v)
		}
	}()
	p.Abort()
}
