package backends

import (
	"context"
	"crypto/rand"
	"io"
	"time"

	"github.com/phires/go-guerrilla/mail"
	"github.com/phires/go-guerrilla/response"
)

const mailContentType = "message/rfc822"

// Each worker owns a store. A put must create a new object without overwriting
// an earlier delivery and finish reading the message before returning.
type mailObjectStore interface {
	processorInitializer
	put(ctx context.Context, id string, body io.Reader, size int64) error
}

func objectStorage(store mailObjectStore) Decorator {
	Svc.AddInitializer(store)
	if shutdown, ok := store.(processorShutdowner); ok {
		Svc.AddShutdowner(shutdown)
	}
	return func(next Processor) Processor {
		return ProcessWith(func(e *mail.Envelope, task SelectTask) (Result, error) {
			if task == TaskSaveMail {
				if err := saveMailObject(store, e); err != nil {
					// The gateway logs err. Keep storage details out of the SMTP reply.
					return NewResult(response.Canned.FailBackendTransaction, " could not save email"), err
				}
			}
			return next.Process(e, task)
		})
	}
}

func saveMailObject(store mailObjectStore, e *mail.Envelope) error {
	// QueuedId can be reused across transactions on one SMTP connection.
	// Use the first recipient's hash or generate an ID for this message.
	var id string
	if len(e.Hashes) > 0 {
		id = e.Hashes[0]
	}
	if id == "" {
		id = rand.Text()
	}

	deadline := e.DeliveryDeadline
	if deadline.IsZero() {
		deadline = time.Now().Add(saveTimeout)
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := store.put(ctx, id, e.NewReader(), int64(e.Len())); err != nil {
		return err
	}
	e.QueuedId = id
	return nil
}
