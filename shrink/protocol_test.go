package shrink

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/NickBevers/iglo-remote/remoteproto"
)

func leaseQueue(t *testing.T, profiles ...string) (*Service, string) {
	t.Helper()
	s, small := fixture(t)
	cleanupLease(t, s)
	pairing, err := s.StartPairing()
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.Pair(pairing.Code, "Test PC")
	if err != nil {
		t.Fatal(err)
	}
	const large = "series/Show/episode.mkv"
	writeSource(t, s.Root, large)
	s.state.Cache = map[string]cached{}
	s.Inspect = func(_ context.Context, file *os.File) (Probe, error) {
		if file.Name() == small {
			return shortSource(), nil
		}
		return uhd(sourceProbe()), nil
	}
	if err := s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, profile := range profiles {
		path := large
		if profile == Upscale {
			path = small
		}
		jobs, err := s.Submit(Input{Paths: []string{path}, Profile: profile, Confirm: "replace-originals"})
		if err != nil || len(jobs) != 1 || jobs[0].Encoder != "remote" {
			t.Fatalf("queue %s: %v %v", profile, jobs, err)
		}
	}
	if err := s.Settings(false); err != nil {
		t.Fatal(err)
	}
	return s, token
}

func requestLease(s *Service, token, protocol, profiles string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", remoteproto.LeasePath, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	if protocol != "" {
		req.Header.Set(remoteproto.HeaderProtocol, protocol)
		req.Header.Set(remoteproto.HeaderVersion, "v1.2.3")
		req.Header.Set(remoteproto.HeaderProfiles, profiles)
	}
	w := httptest.NewRecorder()
	s.RemoteHandler().ServeHTTP(w, req)
	return w
}

func TestLegacyLeaseProfiles(t *testing.T) {
	for _, profile := range []string{"standard", "high", "upscale"} {
		t.Run(profile, func(t *testing.T) {
			s, token := leaseQueue(t, profile)
			w := requestLease(s, token, "", "")
			var job RemoteJob
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &job) != nil || job.Profile != profile {
				t.Fatalf("lease: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestLeaseSkipsUnadvertisedProfile(t *testing.T) {
	s, token := leaseQueue(t, Upscale, "high")
	w := requestLease(s, token, "1", "standard, high")
	var job RemoteJob
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &job) != nil || job.Profile != "high" {
		t.Fatalf("lease: %d %s", w.Code, w.Body)
	}
	if jobs := s.Status().Jobs; jobs[0].State != "queued" || jobs[1].ID != job.ID {
		t.Fatalf("queue: %+v", jobs)
	}
}

func TestLeaseRecordsVersionWithoutTakingUpscale(t *testing.T) {
	s, token := leaseQueue(t, Upscale)
	if w := requestLease(s, token, "1", "standard,high"); w.Code != 204 || s.Status().Jobs[0].State != "queued" {
		t.Fatalf("lease: %d %s", w.Code, w.Body)
	}
	restarted, err := New(s.Dir, s.Root)
	if err != nil {
		t.Fatal(err)
	}
	if e := restarted.state.Encoder; e == nil || e.Protocol != 1 || e.Version != "v1.2.3" {
		t.Fatal("missing encoder protocol or build after restart")
	}
	s.saveFault = func() error { return errors.New("unchanged lease wrote the queue") }
	if w := requestLease(s, token, "1", "standard,high"); w.Code != 204 {
		t.Fatalf("idle lease: %d %s", w.Code, w.Body)
	}
	s.saveFault = nil
	if w := requestLease(s, token, "1", "upscale"); w.Code != 200 {
		t.Fatalf("later lease: %d %s", w.Code, w.Body)
	}
}

func TestLeaseRejectsNewerProtocol(t *testing.T) {
	s, token := leaseQueue(t, "standard")
	w := requestLease(s, token, "2", "standard")
	if w.Code != 400 || !strings.Contains(w.Body.String(), "encoder protocol 2") || !strings.Contains(w.Body.String(), "maximum 1") {
		t.Fatalf("lease: %d %s", w.Code, w.Body)
	}
	if s.Status().Jobs[0].State != "queued" {
		t.Fatal("rejected lease took a job")
	}
}

func TestLeaseRejectsUnknownProfiles(t *testing.T) {
	s, token := leaseQueue(t, "standard")
	w := requestLease(s, token, "1", "future")
	if w.Code != 400 || strings.TrimSpace(w.Body.String()) != "give at least one known encoder profile" {
		t.Fatalf("lease: %d %s", w.Code, w.Body)
	}
	if s.Status().Jobs[0].State != "queued" {
		t.Fatal("rejected lease took a job")
	}
}

func TestRemoteResponseFixtures(t *testing.T) {
	check := func(name string, got []byte) {
		t.Helper()
		want, err := os.ReadFile("../remoteproto/testdata/" + name + "-response.json")
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s response differs from the protocol fixture", name)
		}
	}

	s, _ := fixture(t)
	cleanupLease(t, s)
	pairing, err := s.StartPairing()
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(remoteproto.PairRequest{Code: pairing.Code, Name: "Test PC"})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.RemoteHandler().ServeHTTP(w, httptest.NewRequest("POST", "/remote/pair", bytes.NewReader(body)))
	var pair remoteproto.PairResponse
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &pair) != nil || pair.Token == "" {
		t.Fatalf("invalid pairing response with status %d", w.Code)
	}
	// Only the random token changes. Compare the rest of the response as sent.
	check("pair", bytes.Replace(w.Body.Bytes(), []byte(pair.Token), []byte("example-token"), 1))

	job := Job{
		ID: "0123456789abcdef0123456789abcdef", Path: "anime/Show/episode.mkv",
		Profile: "high", Encoder: "remote", State: "queued",
		SourceBytes: 8000000000, Modified: time.Now().Add(-time.Hour),
	}
	file := writeSource(t, s.Root, job.Path)
	if err := os.Truncate(file, job.SourceBytes); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, job.Modified, job.Modified); err != nil {
		t.Fatal(err)
	}
	s.state.Jobs = []Job{job}
	if err := s.Settings(false); err != nil {
		t.Fatal(err)
	}
	w = requestLease(s, pair.Token, "1", "high")
	if w.Code != 200 {
		t.Fatalf("lease: %d %s", w.Code, w.Body)
	}
	check("lease", w.Body.Bytes())
}
