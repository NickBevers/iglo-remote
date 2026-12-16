package encoder

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestLeaseHeadersAndProtocolError(t *testing.T) {
	for _, message := range []string{
		"encoder protocol 2 is too new for this worker (maximum 1). Update Video tools",
		"give at least one known encoder profile",
	} {
		t.Run(message, func(t *testing.T) { checkLeaseError(t, message) })
	}
}

func checkLeaseError(t *testing.T, message string) {
	t.Helper()
	client := NewClient("https://worker", "", "")
	client.Version = "v1.2.3"
	client.HTTP.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.Path != "/remote/lease" || r.Body != nil {
			t.Fatalf("unexpected lease request %s %s with body %v", r.Method, r.URL.Path, r.Body)
		}
		for name, want := range map[string]string{
			"Iglo-Encoder-Protocol": "1",
			"Iglo-Encoder-Version":  "v1.2.3",
			"Iglo-Encoder-Profiles": "standard,high,ultra,upscale",
		} {
			if got := r.Header.Get(name); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
		w := httptest.NewRecorder()
		http.Error(w, message, http.StatusBadRequest)
		return w.Result(), nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var line string
	runner := &Runner{
		Client: client, Work: t.TempDir(), Poll: time.Minute,
		Idle:    func(context.Context) (bool, string) { return true, "" },
		GPUBusy: func(context.Context) (bool, string) { return false, "" },
		Logf: func(format string, args ...any) {
			line = fmt.Sprintf(format, args...)
			cancel()
		},
	}
	runner.Run(ctx)
	if !strings.Contains(line, message) {
		t.Fatalf("missing worker error in %q", line)
	}
}
