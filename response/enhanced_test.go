package response

import (
	"reflect"
	"testing"
)

func TestGetBasicStatusCode(t *testing.T) {
	// Known status code
	a := getBasicStatusCode(EnhancedStatusCode{2, OtherOrUndefinedProtocolStatus})
	if a != 250 {
		t.Errorf("getBasicStatusCode. Int \"%d\" not expected.", a)
	}

	// Unknown status code
	b := getBasicStatusCode(EnhancedStatusCode{2, OtherStatus})
	if b != 200 {
		t.Errorf("getBasicStatusCode. Int \"%d\" not expected.", b)
	}
}

// TestString for the String function
func TestCustomString(t *testing.T) {
	// Basic testing
	resp := &Response{
		EnhancedCode: OtherStatus,
		BasicCode:    200,
		Class:        ClassSuccess,
		Comment:      "Test",
	}

	if resp.String() != "200 2.0.0 Test" {
		t.Errorf("CustomString failed. String \"%s\" not expected.", resp)
	}

	// Default String
	resp2 := &Response{
		EnhancedCode: OtherStatus,
		Class:        ClassSuccess,
	}
	if resp2.String() != "200 2.0.0 OK" {
		t.Errorf("String failed. String \"%s\" not expected.", resp2)
	}
}

func TestBuildEnhancedResponseFromDefaultStatus(t *testing.T) {
	//a := buildEnhancedResponseFromDefaultStatus(ClassPermanentFailure, InvalidCommand)
	a := EnhancedStatusCode{ClassPermanentFailure, InvalidCommand}.String()
	if a != "5.5.1" {
		t.Errorf("buildEnhancedResponseFromDefaultStatus failed. String \"%s\" not expected.", a)
	}
}

// Every canned response is shared by all connections, so its text has to be
// rendered before the first connection asks for it: String() must not have to
// write to it.
func TestCannedResponsesArePrerendered(t *testing.T) {
	v := reflect.ValueOf(&Canned).Elem()
	if v.NumField() == 0 {
		t.Fatal("Responses has no fields")
	}
	for i := 0; i < v.NumField(); i++ {
		name := v.Type().Field(i).Name
		resp, ok := v.Field(i).Interface().(*Response)
		if !ok {
			t.Errorf("Canned.%s is not a *Response, prerender() skips it", name)
			continue
		}
		if resp == nil {
			t.Errorf("Canned.%s is nil", name)
			continue
		}
		if resp.cached == "" {
			t.Errorf("Canned.%s was not rendered in init()", name)
		}
		if got, want := resp.String(), resp.render(); got != want {
			t.Errorf("Canned.%s: String() returned %q, expected %q", name, got, want)
		}
	}
}

// String() must not write to the response, otherwise two connections that send
// the same response race on it.
func TestStringDoesNotWriteToTheResponse(t *testing.T) {
	resp := &Response{
		EnhancedCode: InvalidCommand,
		BasicCode:    503,
		Class:        ClassPermanentFailure,
		Comment:      "Error: bad sequence",
	}
	before := *resp
	if got := resp.String(); got != "503 5.5.1 Error: bad sequence" {
		t.Errorf("unexpected response %q", got)
	}
	if *resp != before {
		t.Errorf("String() changed the response from %+v to %+v", before, *resp)
	}
	// the fields are still what the text is built from
	resp.Comment = "Error: changed"
	if got := resp.String(); got != "503 5.5.1 Error: changed" {
		t.Errorf("String() returned a stale text %q", got)
	}
	// a response without an enhanced code is its comment, verbatim
	plain := &Response{BasicCode: 354, Comment: "354 go ahead"}
	if got := plain.String(); got != "354 go ahead" {
		t.Errorf("unexpected response %q", got)
	}
}

// A reply class is a promise to the sender: 4xx means "try again", 5xx means
// "give up". Trouble on our side must not be answered with a 5xx, and what will
// never work must not be answered with a 4xx.
func TestFailureClasses(t *testing.T) {
	cases := []struct {
		name     string
		response *Response
		expect   string
	}{
		// our trouble: the sender keeps the mail and tries again
		{"FailBackendNotRunning", Canned.FailBackendNotRunning, "451 4.3.0 Transaction failed - backend not running"},
		{"FailBackendTransaction", Canned.FailBackendTransaction, "451 4.3.0 Error:"},
		{"FailBackendTimeout", Canned.FailBackendTimeout, "451 4.3.0 Error: transaction timeout"},
		{"FailReadErrorDataCmd", Canned.FailReadErrorDataCmd, "451 4.3.0 Error:"},
		{"ErrorRcptCmd", Canned.ErrorRcptCmd, "451 4.3.0 Error: could not validate the recipient:"},
		{"ErrorMailboxFull", Canned.ErrorMailboxFull, "452 4.2.2 Error: mailbox full:"},
		{"ErrorShutdown", Canned.ErrorShutdown, "421 4.3.0 Server is shutting down. Please try again later. Sayonara!"},
		// will not work the next time either
		{"FailMessageSizeExceeded", Canned.FailMessageSizeExceeded, "552 5.3.4 Error:"},
		{"FailRcptCmd", Canned.FailRcptCmd, "550 5.1.1 User unknown in local recipient table"},
	}
	for _, c := range cases {
		if got := c.response.String(); got != c.expect {
			t.Errorf("Canned.%s: expected %q, got %q", c.name, c.expect, got)
		}
	}
}
