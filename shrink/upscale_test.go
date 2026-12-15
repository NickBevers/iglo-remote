package shrink

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NickBevers/iglo-remote/encode"
)

// shortSource is sourceProbe as a 100-second clip: a 400 MB file of that
// length has room for a 4K result.
func shortSource() Probe {
	p := sourceProbe()
	p.Streams = slices.Clone(p.Streams)
	p.Format.Duration, p.Streams[0].Duration = "100", "100"
	return p
}

// upscaled is the 4K result of shortSource as anime: HEVC Main10, the
// Japanese FLAC track unchanged and the English dub gone.
func upscaled() Probe {
	p := shortSource()
	p.Streams = slices.Delete(slices.Clone(p.Streams), 2, 3)
	p.Streams[0].Codec, p.Streams[0].Pixel = "hevc", "yuv420p10le"
	p.Streams[0].Width, p.Streams[0].Height = 3840, 2160
	p.Format.Tags = map[string]string{encode.ProfileTag: Upscale}
	return p
}

// upscaleFixture is a 1080p anime file in a library with a paired encoder.
// probe is the source's probe; a file that starts with "upscaled" is the 4K
// result.
func upscaleFixture(t *testing.T, probe Probe) *remoteFixture {
	t.Helper()
	f := newRemoteFixture(t)
	f.s.Inspect = func(_ context.Context, file *os.File) (Probe, error) {
		head := make([]byte, 8)
		file.ReadAt(head, 0)
		if string(head) == "upscaled" {
			return upscaled(), nil
		}
		return probe, nil
	}
	f.s.mu.Lock()
	f.s.state.Cache = map[string]cached{}
	f.s.mu.Unlock()
	if err := f.s.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestUpscaleJobEndToEnd(t *testing.T) {
	f := upscaleFixture(t, shortSource())
	file := f.s.files[f.p]
	if !file.Upscalable || file.Encoder != "" || file.Estimates.Upscale <= file.Estimates.High {
		t.Fatalf("1080p file: %+v", file)
	}
	jobs, err := f.s.Submit(Input{Paths: []string{f.p}, Profile: Upscale, Confirm: "replace-originals"})
	if err != nil || len(jobs) != 1 || jobs[0].Encoder != "remote" || jobs[0].Profile != Upscale {
		t.Fatalf("submit: %+v %v", jobs, err)
	}
	job := jobs[0]
	// Only the PC upscales: no Run on Elite Mini, and the local lane leaves it.
	if f.s.RunLocal(job.ID) == nil {
		t.Fatal("an upscale job was sent to the local GPU")
	}
	f.s.Settings(false)
	if f.s.step(context.Background()) {
		t.Fatal("local lane took the upscale job")
	}
	leased := f.lease(t)
	if leased.ID != job.ID || leased.Profile != Upscale {
		t.Fatalf("lease: %+v", leased)
	}
	// The 4K result is bigger than its source, within twice its size.
	result := io.MultiReader(strings.NewReader("upscaled library result"), io.LimitReader(zeros{}, 500000000-23))
	if code := f.call(t, "PUT", "/remote/jobs/"+job.ID+"/result", result, nil); code != 204 {
		t.Fatalf("upload: %d", code)
	}
	done := f.waitState(t, "done")
	if done.ResultBytes != 500000000 {
		t.Fatalf("done job: %+v", done)
	}
	data, _ := os.ReadFile(filepath.Join(f.s.Root, f.p))
	if !strings.HasPrefix(string(data), "upscaled library result") {
		t.Fatal("original not replaced by the upscale")
	}
	// The result is never upscaled or shrunk again.
	if err := f.s.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if after := f.s.files[f.p]; after.Status != "done" || after.Upscalable {
		t.Fatalf("upscaled file: %+v", after)
	}
}

func TestUpscaleNeedsAPairedEncoder(t *testing.T) {
	s, p := fixture(t)
	if s.files[p].Upscalable {
		t.Fatal("upscalable without a paired encoder")
	}
	if jobs, err := s.Submit(Input{Paths: []string{p}, Profile: Upscale, Confirm: "replace-originals"}); err != nil || len(jobs) != 0 {
		t.Fatalf("submit without encoder: %+v %v", jobs, err)
	}
}

func TestUpscaleRefusesMoreThanTwiceTheSource(t *testing.T) {
	f := upscaleFixture(t, shortSource())
	jobs, err := f.s.Submit(Input{Paths: []string{f.p}, Profile: Upscale, Confirm: "replace-originals"})
	if err != nil || len(jobs) != 1 {
		t.Fatalf("submit: %+v %v", jobs, err)
	}
	f.s.Settings(false)
	f.lease(t)
	result := io.MultiReader(strings.NewReader("upscaled library result"), io.LimitReader(zeros{}, 800000001-23))
	if code := f.call(t, "PUT", "/remote/jobs/"+jobs[0].ID+"/result", result, nil); code != 413 {
		t.Fatalf("upload over twice the source: %d", code)
	}
}

func TestUpscaleSkipsFilesTooSmallForA4KResult(t *testing.T) {
	// 400 MB for 24 minutes: a 4K result would be about 1.5 GB.
	f := upscaleFixture(t, sourceProbe())
	if file := f.s.files[f.p]; file.Upscalable {
		t.Fatalf("a small long file was offered: %+v", file)
	}
}
