package encoder

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NickBevers/iglo-remote/shrink"
)

func probe(codec, pixel string) shrink.Probe {
	p := shrink.Probe{}
	p.Format.Duration = "1440"
	p.Streams = []shrink.Stream{
		{Index: 0, Type: "video", Codec: codec, Pixel: pixel, Width: 3840, Height: 2160, Duration: "1440"},
		{Index: 1, Type: "audio", Codec: "aac", Channels: 2, Tags: map[string]string{"language": "eng"}},
	}
	return p
}

// worker is a real Shrink worker with one 4K file, behind TLS, with a
// paired client.
type worker struct {
	s      *shrink.Service
	root   string
	path   string
	client *Client
}

func newWorker(t *testing.T) *worker {
	t.Helper()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	p := "series/Blue Planet III/Season 01/e01.mkv"
	full := filepath.Join(root, p)
	os.MkdirAll(filepath.Dir(full), 0o700)
	if err := os.WriteFile(full, []byte("original 4K source"), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Truncate(full, 400000000)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(full, old, old)
	s, err := shrink.New(t.TempDir(), root)
	if err != nil {
		t.Fatal(err)
	}
	s.MountOK = func() bool { return true }
	s.Inspect = func(_ context.Context, f *os.File) (shrink.Probe, error) {
		info, _ := f.Stat()
		if info.Size() < 400000000 {
			return probe("hevc", "yuv420p10le"), nil
		}
		return probe("h264", "yuv420p"), nil
	}
	srv := httptest.NewUnstartedServer(s.RemoteHandler())
	srv.StartTLS()
	t.Cleanup(srv.Close)
	sum := sha256.Sum256(srv.Certificate().Raw)
	pairing, err := s.StartPairing()
	if err != nil {
		t.Fatal(err)
	}
	client := NewClient(srv.URL, hex.EncodeToString(sum[:]), "")
	token, err := client.Pair(context.Background(), pairing.Code, "test PC")
	if err != nil {
		t.Fatal(err)
	}
	client.Token = token
	if err := s.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if jobs, err := s.Submit(shrink.Input{Paths: []string{p}, Profile: "high", Confirm: "replace-originals"}); err != nil || len(jobs) != 1 {
		t.Fatalf("submit: %v %v", jobs, err)
	}
	s.Settings(false)
	return &worker{s: s, root: root, path: p, client: client}
}

func (w *worker) waitState(t *testing.T, state string) shrink.Job {
	t.Helper()
	// Each job downloads a 400 MB test source over TLS. On CI under the race
	// detector that took more than 10 seconds on 3 December 2026.
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		status := w.s.Status()
		// The worker can still save its scan after the job changes state.
		// It clears the lease once the last save has finished.
		if j := status.Jobs[0]; j.State == state && (state == "running" || status.Encoder.Job == "") {
			return j
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("job stayed %+v", w.s.Status().Jobs[0])
	return shrink.Job{}
}

func (w *worker) runUntil(t *testing.T, r *Runner, states ...string) shrink.Job {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(ctx)
	}()
	// Join the runner before assertions or TempDir cleanup, even on failure.
	defer func() {
		cancel()
		<-done
	}()
	var job shrink.Job
	for _, state := range states {
		job = w.waitState(t, state)
	}
	return job
}

func testRunner(t *testing.T, w *worker, encode func(context.Context, shrink.RemoteJob, shrink.Probe, string, string, func(float64)) error) *Runner {
	return &Runner{
		Client:  w.client,
		Idle:    func(context.Context) (bool, string) { return true, "test" },
		GPUBusy: func(context.Context) (bool, string) { return false, "test" },
		Probe:   func(context.Context, string) (shrink.Probe, error) { return probe("h264", "yuv420p"), nil },
		Encode:  encode,
		Work:    t.TempDir(),
		Logf:    t.Logf,
		Poll:    10 * time.Millisecond, Check: 10 * time.Millisecond, Report: 10 * time.Millisecond,
		Free: func(string) (uint64, error) { return 1 << 40, nil },
	}
}

func writeResult(out string, size int64) error {
	if err := os.WriteFile(out, []byte("NVENC result"), 0o600); err != nil {
		return err
	}
	return os.Truncate(out, size)
}

func TestRunnerShrinksA4KJob(t *testing.T) {
	w := newWorker(t)
	var sourceHead string
	r := testRunner(t, w, func(_ context.Context, job shrink.RemoteJob, _ shrink.Probe, source, out string, progress func(float64)) error {
		data, _ := os.ReadFile(source)
		sourceHead = string(data[:18])
		if job.Profile != "high" || job.Kind != "series" {
			t.Errorf("job %+v", job)
		}
		progress(0.5)
		return writeResult(out, 50000000)
	})
	done := w.runUntil(t, r, "done")
	if sourceHead != "original 4K source" {
		t.Fatalf("downloaded %q", sourceHead)
	}
	if done.SavedBytes != 350000000 || done.Encoder != "remote" {
		t.Fatalf("job %+v", done)
	}
	data, _ := os.ReadFile(filepath.Join(w.root, w.path))
	if !strings.HasPrefix(string(data), "NVENC result") {
		t.Fatal("original not replaced")
	}
	if entries, _ := os.ReadDir(r.Work); len(entries) != 0 {
		t.Fatalf("work folder not cleaned: %v", entries)
	}
}

func TestRunnerGivesTheJobBackWhenTheUserComesBack(t *testing.T) {
	w := newWorker(t)
	var back atomic.Bool
	r := testRunner(t, w, func(ctx context.Context, _ shrink.RemoteJob, _ shrink.Probe, _, _ string, _ func(float64)) error {
		back.Store(true)
		<-ctx.Done()
		return ctx.Err()
	})
	r.Idle = func(context.Context) (bool, string) { return !back.Load(), "test" }
	w.runUntil(t, r, "running", "queued")
	// The download stays, so the next try resumes it.
	entries, _ := os.ReadDir(r.Work)
	if len(entries) != 1 {
		t.Fatalf("work folder: %v", entries)
	}
	info, err := os.Stat(filepath.Join(r.Work, entries[0].Name(), "source.mkv"))
	if err != nil || info.Size() != 400000000 {
		t.Fatalf("kept download: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(w.root, w.path))
	if !strings.HasPrefix(string(data), "original 4K source") {
		t.Fatal("original changed")
	}
}

func TestRunnerDropsDownloadsOfOtherJobs(t *testing.T) {
	w := newWorker(t)
	id := w.s.Status().Jobs[0].ID
	var stale, own error
	r := testRunner(t, w, func(_ context.Context, _ shrink.RemoteJob, _ shrink.Probe, _, out string, _ func(float64)) error {
		_, stale = os.Stat(filepath.Join(filepath.Dir(filepath.Dir(out)), "0ebdbac8d7baba3927dc9a2650a71828"))
		_, own = os.Stat(filepath.Join(filepath.Dir(out), "kept"))
		return writeResult(out, 50000000)
	})
	// A cancelled job left part of its source. This job's own folder stays.
	for _, name := range []string{"0ebdbac8d7baba3927dc9a2650a71828/source.mkv", id + "/kept"} {
		os.MkdirAll(filepath.Join(r.Work, filepath.Dir(name)), 0o700)
		os.WriteFile(filepath.Join(r.Work, name), []byte("part"), 0o600)
	}
	w.runUntil(t, r, "done")
	if !errors.Is(stale, os.ErrNotExist) {
		t.Fatalf("the other job's download is still there: %v", stale)
	}
	if own != nil {
		t.Fatalf("this job's folder was removed: %v", own)
	}
}

func TestRunnerReportsFailures(t *testing.T) {
	for _, tc := range []struct {
		encode func(string) error
		state  string
	}{
		{func(string) error { return errors.New("ffmpeg failed: exit status 1: No NVENC capable devices found") }, "failed"},
		{func(out string) error { return writeResult(out, 380000000) }, "not-smaller"},
	} {
		w := newWorker(t)
		r := testRunner(t, w, func(_ context.Context, _ shrink.RemoteJob, _ shrink.Probe, _, out string, _ func(float64)) error {
			return tc.encode(out)
		})
		job := w.runUntil(t, r, tc.state)
		if tc.state == "failed" && !strings.Contains(job.Error, "No NVENC capable devices") {
			t.Fatalf("error %q", job.Error)
		}
		data, _ := os.ReadFile(filepath.Join(w.root, w.path))
		if !strings.HasPrefix(string(data), "original 4K source") {
			t.Fatal("original changed")
		}
	}
}

func TestClientRefusesAnotherCertificate(t *testing.T) {
	w := newWorker(t)
	other := NewClient(w.client.URL, strings.Repeat("0", 64), w.client.Token)
	if _, _, err := other.Lease(context.Background()); err == nil || !strings.Contains(err.Error(), "pinned fingerprint") {
		t.Fatalf("lease with a wrong pin: %v", err)
	}
}

func TestConfigIsPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "iglo-encoder", "config.json")
	if err := SaveConfig(path, Config{URL: "https://x:8790", Fingerprint: strings.Repeat("a", 64), Token: "secret", Name: "pc"}); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode %v", info.Mode())
	}
	c, err := LoadConfig(path)
	if err != nil || c.Token != "secret" {
		t.Fatalf("load: %v %+v", err, c)
	}
	if _, err := LoadConfig(filepath.Join(t.TempDir(), "none.json")); !errors.Is(err, ErrNotPaired) {
		t.Fatalf("missing config: %v", err)
	}
}

// In use mode, a game starting mid-job still gives the job back.
func TestRunnerStepsAsideForOtherGPUWork(t *testing.T) {
	w := newWorker(t)
	var game atomic.Bool
	r := testRunner(t, w, func(ctx context.Context, _ shrink.RemoteJob, _ shrink.Probe, _, _ string, _ func(float64)) error {
		game.Store(true)
		<-ctx.Done()
		return ctx.Err()
	})
	r.Idle = Config{Mode: ModeInUse}.Idle()
	r.GPUBusy = func(context.Context) (bool, string) { return game.Load(), "a game" }
	w.runUntil(t, r, "running", "queued")
}

func TestModes(t *testing.T) {
	if idle, _ := (Config{Mode: ModeInUse}).Idle()(context.Background()); !idle {
		t.Fatal("in-use mode waits for idle")
	}
	path := filepath.Join(t.TempDir(), "config.json")
	SaveConfig(path, Config{URL: "https://x:8790", Fingerprint: strings.Repeat("a", 64), Token: "t", Mode: ModeInUse})
	if c, err := LoadConfig(path); err != nil || c.Mode != ModeInUse {
		t.Fatalf("mode not kept: %v %+v", err, c)
	}
}
