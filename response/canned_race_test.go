package response

import (
	"sync"
	"testing"
)

// TestCannedResponsesStringIsSafeToShare checks that one canned response can be
// read by more than one client goroutine at a time. String() caches its result
// on the value, and every session shares these responses, so a concurrent first
// call writes the same field from two goroutines.
func TestCannedResponsesStringIsSafeToShare(t *testing.T) {
	canned := []*Response{
		Canned.FailNestedMailCmd,
		Canned.SuccessMailCmd,
		Canned.FailRcptCmd,
		Canned.FailLineTooLong,
	}

	want := make([]string, len(canned))
	for i, single := range canned {
		private := *single // a copy, so reading it does not touch the shared value
		want[i] = private.String()
	}

	const readers = 16
	var wg sync.WaitGroup
	mismatches := make(chan string, readers*len(canned))
	wg.Add(readers)
	for n := 0; n < readers; n++ {
		go func() {
			defer wg.Done()
			for i, single := range canned {
				if got := single.String(); got != want[i] {
					mismatches <- got
				}
			}
		}()
	}
	wg.Wait()
	close(mismatches)
	for got := range mismatches {
		t.Errorf("String() returned %q while another goroutine held the same response", got)
	}
}
