package backends

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/phires/go-guerrilla/mail"
)

func TestStreamHeadersAvailableDuringWrite(t *testing.T) {
	ctx := context.WithValue(context.Background(), streamHeadersKey{}, new(streamHeadersSlot))
	var dst bytes.Buffer
	p, err := StreamHeadersParser(ctx, MessageMetadata{}, &dst)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "Subject: folded\r\n\tvalue\r\nX-Test: one\r\nX-Test: two\r\n\r"
	const rest = "\n\x00body\nSubject: fake\n\n"
	if _, err := p.Write([]byte(prefix)); err != nil {
		t.Fatal(err)
	}
	if _, ok := StreamHeadersFromContext(ctx); ok {
		t.Fatal("published incomplete header")
	}
	if _, err := p.Write([]byte(rest)); err != nil {
		t.Fatal(err)
	}
	h, ok := StreamHeadersFromContext(ctx)
	if !ok || h.Err != nil || h.Subject != "folded value" || strings.Join(h.Header["X-Test"], ",") != "one,two" {
		t.Fatalf("unexpected headers before Commit: %+v", h)
	}
	h.Header["X-Test"][0] = "changed"
	if h, _ := StreamHeadersFromContext(ctx); h.Header.Get("X-Test") != "one" {
		t.Fatal("shared mutable header values")
	}
	if err := p.Commit(); err != nil || dst.String() != prefix+rest {
		t.Fatalf("expected unchanged output: %v", err)
	}
}

func TestStreamHeadersFailureStillForwards(t *testing.T) {
	for _, raw := range []string{"Bad header\n\nbody", strings.Repeat("X: test\n", 1001) + "\nbody"} {
		ctx := context.WithValue(context.Background(), streamHeadersKey{}, new(streamHeadersSlot))
		var dst bytes.Buffer
		p, err := StreamHeadersParser(ctx, MessageMetadata{}, &dst)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := p.Write([]byte(raw)); n != len(raw) || err != nil {
			t.Fatalf("forwarding failed: %d bytes, %v", n, err)
		}
		if err := p.Commit(); err != nil || dst.String() != raw {
			t.Fatalf("expected unchanged output: %v", err)
		}
		h, ok := StreamHeadersFromContext(ctx)
		if !ok || h.Err == nil || strings.HasPrefix(raw, "X:") && !errors.Is(h.Err, mail.ErrTooManyHeaderFields) {
			t.Fatalf("expected header error, got %+v", h)
		}
	}
}
