package backends

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/phires/go-guerrilla/log"
	"github.com/phires/go-guerrilla/mail"
)

func startObjectBackend(t *testing.T, cfg BackendConfig) Backend {
	t.Helper()
	logger, _ := log.GetLogger(log.OutputOff.String(), log.InfoLevel.String())
	g, err := New(cfg, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := g.Shutdown(); err != nil {
			t.Error(err)
		}
	})
	return g
}

func testObjectTimeout(t *testing.T, config func(*httptest.Server) BackendConfig) {
	t.Helper()
	cancelled := make(chan struct{})
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
			close(cancelled)
		case <-time.After(3 * time.Second):
			t.Error("upload was not cancelled")
		}
	}))
	t.Cleanup(store.Close)
	cfg := config(store)
	cfg["gw_save_timeout"] = "300ms"
	g := startObjectBackend(t, cfg)
	e := testEnvelope()
	if res := g.Process(e, TaskSaveMail); res.Code() != 451 {
		t.Fatal("expected a temporary failure, got", res)
	}
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not cancel its upload on timeout")
	}
	e.ResetTransaction()
	if !e.DeliveryDeadline.IsZero() {
		t.Fatal("save deadline carried over to the next transaction")
	}
}

type objectUpload struct{ path, body string }

func captureObjectUpload(t *testing.T, r *http.Request, uploads chan<- objectUpload) {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Error(err)
	}
	select {
	case uploads <- objectUpload{r.URL.Path, string(body)}:
	default:
		t.Error("multiple uploads of one message")
	}
}

func checkObjectMessage(t *testing.T, g Backend, uploads <-chan objectUpload, prefix string) {
	t.Helper()
	const message = "Subject: test\nContent-Type: application/octet-stream\n\n\x00\xff\n"
	e := mail.NewEnvelope("192.0.2.1", 1)
	e.PushRcpt(mail.Address{User: "first", Host: "example.org"})
	e.PushRcpt(mail.Address{User: "second", Host: "example.org"})
	e.Data.WriteString(message)
	res := g.Process(e, TaskSaveMail)
	if res.Code() != 250 || len(e.Hashes) != 2 || e.QueuedId != e.Hashes[0] || !strings.HasSuffix(res.String(), " "+e.QueuedId) {
		t.Fatalf("unexpected result %q for hashes %v", res, e.Hashes)
	}
	if e.DeliveryHeader == "" || e.Data.String() != message {
		t.Fatal("expected a delivery header and intact message data")
	}
	select {
	case got := <-uploads:
		if got.path != prefix+e.QueuedId || got.body != e.DeliveryHeader+message {
			t.Fatalf("unexpected object %q with contents %q", got.path, got.body)
		}
	default:
		t.Fatal("mail accepted without an upload")
	}
}
