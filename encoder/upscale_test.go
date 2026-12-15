package encoder

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// A refused size is final: retrying would make the same result again.
func TestRefusedResultSizeIsFinal(t *testing.T) {
	resp := &http.Response{StatusCode: 413, Status: "413 Request Entity Too Large", Body: io.NopCloser(strings.NewReader("result is more than twice the source size"))}
	if err := status(resp); !errors.Is(err, ErrTooLarge) || isTransfer(err) {
		t.Fatalf("413: %v", err)
	}
}
