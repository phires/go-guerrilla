package guerrilla

import (
	"bytes"
	"io"
	"strconv"
	"strings"

	"github.com/phires/go-guerrilla/response"
)

// BDAT commands and their payloads alternate on the same connection. Between
// chunks the client is back in ClientCmd, even after a zero-length chunk.
type bdatState uint8

const (
	bdatIdle bdatState = iota
	bdatReceiving
	bdatFailed // RFC 3030 section 2 requires RSET before another transaction
)

// parseBDAT takes everything after the verb: SP 1*DIGIT [SP "LAST"].
// Retain the byte count even if the marker is invalid, so we can discard
// the payload. A negative count means there is no reliable chunk boundary.
func parseBDAT(args []byte) (size int64, last, valid bool) {
	if len(args) == 0 || args[0] != ' ' {
		return -1, false, false
	}
	count, marker, found := bytes.Cut(args[1:], []byte(" "))
	n, err := strconv.ParseUint(string(count), 10, 63)
	if err != nil {
		return -1, false, false
	}
	last = len(marker) == 4 && bytes.EqualFold(marker, []byte("LAST"))
	return int64(n), last, !found || last
}

func (c *client) failBDAT() {
	c.abortStream()
	c.bdat = bdatFailed
}

func (s *server) handleBDAT(c *client, args []byte, crlf bool, maxSize int64) {
	r := &response.Canned
	size, last, valid := parseBDAT(args)
	if size < 0 || !crlf {
		// Guessing where the next command starts could turn message bytes
		// into commands. Send the syntax error and end the session.
		c.sendResponse(r.FailBDATSyntax)
		c.kill()
		return
	}

	var reject *response.Response
	switch {
	case s.isShuttingDown():
		reject = r.ErrorShutdown
	case !valid:
		reject = r.FailBDATSyntax
	case c.bdat == bdatFailed || !c.ESMTP || !c.isInTransaction() || len(c.RcptTo) == 0:
		reject = r.FailBDATSequence
	case size > maxSize-c.bdatBytes:
		reject = r.FailMessageSizeExceeded
	}

	// The payload follows the command immediately, even when it is refused.
	// setLimit replaces the command read limit below the buffer. CopyN also
	// counts bytes already buffered, leaving any pipelined commands intact.
	dst := io.Discard
	if reject != nil {
		c.failBDAT()
	} else {
		dst = c.messageWriter(s.backend())
	}
	if size > 0 {
		c.bufin.setLimit(size)
		if _, err := io.CopyN(dst, c.bufin.Reader, size); err != nil {
			s.log().WithError(err).Warn("Incomplete BDAT chunk")
			c.kill()
			return
		}
	}

	if reject != nil {
		if reject == r.FailMessageSizeExceeded {
			c.sendSizeExceeded(maxSize)
		} else {
			c.sendResponse(reject)
		}
		if reject == r.ErrorShutdown {
			c.kill()
		}
		return
	}
	if !last {
		if c.stream != nil && c.stream.Failed() {
			c.failBDAT()
			c.sendResponse(r.FailBackendTransaction, " could not save email")
			return
		}
		// Count input octets independently of buffering or compression.
		c.bdatBytes += size
		c.bdat = bdatReceiving
		if size == 0 {
			c.countJunk()
		}
		c.sendResponse(r.SuccessBDATCmd)
		return
	}
	if !s.finishMessage(c) {
		c.failBDAT()
	}
}

// A single BODY parameter selects the transfer mode for this transaction
// (RFC 6152 section 3 and RFC 3030 section 3). Validate it before accepting
// the sender, including the null reverse path used by bounces.
func mailBody(params [][]string, binaryAvailable bool) (binary bool, failure *response.Response) {
	seen := false
	for _, p := range params {
		if !strings.EqualFold(p[0], "BODY") {
			continue
		}
		if seen || p[1] == "" {
			return false, response.Canned.FailBodySyntax
		}
		seen = true
		switch {
		case strings.EqualFold(p[1], "7BIT"), strings.EqualFold(p[1], "8BITMIME"):
			// Both DATA and BDAT are available.
		case strings.EqualFold(p[1], "BINARYMIME") && binaryAvailable:
			binary = true
		default:
			return false, response.Canned.FailBodyUnsupported
		}
	}
	return binary, nil
}
