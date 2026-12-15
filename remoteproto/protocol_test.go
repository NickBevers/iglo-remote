package remoteproto

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

// Source and result carry video bytes. Lease and release have no request body.
func TestJSONBodies(t *testing.T) {
	for name, body := range map[string]any{
		"pair-request":     &PairRequest{},
		"pair-response":    &PairResponse{},
		"lease-response":   &RemoteJob{},
		"progress-request": &ProgressRequest{},
		"fail-request":     &FailRequest{},
		"fail-not-smaller": &FailRequest{},
	} {
		t.Run(name, func(t *testing.T) {
			want, err := os.ReadFile("testdata/" + name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(want, body); err != nil {
				t.Fatal(err)
			}
			var got bytes.Buffer
			if err := json.NewEncoder(&got).Encode(body); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Bytes(), want) {
				t.Fatalf("got %s, want %s", got.Bytes(), want)
			}
		})
	}
}
