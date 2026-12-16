package shrink

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
)

// dv81Source is a Dolby Vision profile 8.1 probe with HDR10+, like a 4K
// remux, at the fixture's 1080p.
func dv81Source() Probe {
	p := hdr10(sourceProbe())
	p.Streams[0].SideData = append(p.Streams[0].SideData, SideData{Type: "DOVI configuration record", DVProfile: 8, DVCompat: 1})
	p.HDR10Plus = true
	return p
}

// A file with Dolby Vision 8.1 is queued only when the submission lets the
// layer go, and its job then keeps the HDR10 picture.
func TestDropDynamicHDRJob(t *testing.T) {
	for _, plain := range []bool{true, false} {
		s, p := fixture(t)
		s.Inspect = func(_ context.Context, f *os.File) (Probe, error) {
			info, _ := f.Stat()
			if info.Size() >= 400000000 {
				return dv81Source(), nil
			}
			out := hdr10(resultProbe())
			if !plain {
				out.HDR10Plus = true
			}
			return out, nil
		}
		s.mu.Lock()
		s.state.Cache = map[string]cached{}
		s.mu.Unlock()
		if err := s.Scan(context.Background()); err != nil || s.files[p].Status != "ready" || s.files[p].DynamicHDR != "Dolby Vision and HDR10+" {
			t.Fatalf("scan: %+v, %v", s.files[p], err)
		}
		jobs, err := s.Submit(Input{Paths: []string{p}, Profile: "high", Confirm: "replace-originals"})
		if err != nil || len(jobs) != 0 {
			t.Fatalf("queued without the choice: %v %v", jobs, err)
		}
		if _, err := s.Submit(Input{Paths: []string{p}, Profile: "high", Confirm: "replace-originals", DropDynamicHDR: true, Auto: true}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("automatic drop: %v", err)
		}
		jobs, err = s.Submit(Input{Paths: []string{p}, Profile: "high", Confirm: "replace-originals", DropDynamicHDR: true})
		if err != nil || len(jobs) != 1 || !jobs[0].DropDynamicHDR {
			t.Fatalf("with the choice: %v %v", jobs, err)
		}
		s.Settings(false)
		if !s.step(context.Background()) {
			t.Fatal("did not work")
		}
		got := s.Status().Jobs[0]
		if plain && got.State != "done" {
			t.Fatalf("plain HDR10 result: %+v", got)
		}
		if !plain && (got.State != "failed" || got.Error != "dynamic HDR removal verification failed") {
			t.Fatalf("result kept HDR10+: %+v", got)
		}
	}
}

// A job queued without the choice refuses a file that gained Dolby Vision,
// like after an upgrade by Radarr.
func TestJobWithoutChoiceRefusesDynamicHDR(t *testing.T) {
	s, p := fixture(t)
	submit(t, s, p)
	s.Inspect = func(context.Context, *os.File) (Probe, error) { return dv81Source(), nil }
	s.Settings(false)
	s.step(context.Background())
	if got := s.Status().Jobs[0]; got.State != "failed" || got.Error != "source is no longer ready" {
		t.Fatalf("%+v", got)
	}
}

// Ultra needs the paired PC, waits for it, stays with it, and goes only to an
// encoder that names the profile.
func TestUltraRunsOnThePC(t *testing.T) {
	s, _, token, _ := borrowQueue(t, false)
	const hd = "series/Show/hd.mkv"
	for _, j := range s.Status().Jobs {
		if err := s.Cancel(j.ID); err != nil {
			t.Fatal(err)
		}
	}
	s.mu.Lock()
	s.state.Jobs = []Job{}
	s.mu.Unlock()
	if _, err := s.Submit(Input{Paths: []string{hd}, Profile: Ultra, Confirm: "replace-originals", Auto: true}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("automatic Ultra: %v", err)
	}
	jobs, err := s.Submit(Input{Paths: []string{hd}, Profile: Ultra, Confirm: "replace-originals"})
	if err != nil || len(jobs) != 1 || jobs[0].Encoder != "remote" {
		t.Fatalf("Ultra job: %v %v", jobs, err)
	}
	if err := s.RunLocal(jobs[0].ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Ultra sent to the Elite Mini: %v", err)
	}
	if i := nextLocal(s); i >= 0 {
		t.Fatalf("the local GPU took Ultra job %d", i)
	}
	if w := requestLease(s, token, "1", "standard,high,upscale"); w.Code != 204 {
		t.Fatalf("an encoder without Ultra got it: %d %s", w.Code, w.Body)
	}
	w := requestLease(s, token, "1", "standard,high,ultra,upscale")
	var leased RemoteJob
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &leased) != nil || leased.ID != jobs[0].ID || leased.Profile != Ultra {
		t.Fatalf("lease: %d %s", w.Code, w.Body)
	}
}

func TestUltraNeedsThePC(t *testing.T) {
	s, p := fixture(t)
	if _, err := s.Submit(Input{Paths: []string{p}, Profile: Ultra, Confirm: "replace-originals"}); err == nil {
		t.Fatal("Ultra queued without a PC")
	}
	if s.files[p].Estimates.Ultra != 0 {
		t.Fatal("Ultra estimate without a PC")
	}
}
