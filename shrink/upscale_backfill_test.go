package shrink

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestUpscaleBackfillLegacyAndClearedHistory(t *testing.T) {
	s, _ := fixture(t)
	sdr := func(audio string) Probe {
		probe := resultProbe()
		probe.Streams[0].Width, probe.Streams[0].Height = 3840, 2072
		probe.Streams[1].Codec = audio
		return probe
	}
	add := func(rel, profile, audio string) cached {
		t.Helper()
		full := writeSource(t, s.Root, rel)
		info, err := os.Stat(full)
		if err != nil {
			t.Fatal(err)
		}
		c := cached{Bytes: info.Size(), Inode: fileInode(info), Modified: info.ModTime(), Probe: sdr(audio), Done: true, Profile: profile}
		s.state.Cache[rel] = c
		return c
	}
	totoro := "anime-movies/My Neighbor Totoro (1988)/film.mkv"
	add(totoro, "", "flac")
	history := "series/With history/season 1/episode.mkv"
	known := add(history, "", "aac")
	knownShrink := "series/Shrunk 4K/season 1/episode.mkv"
	shrunk := add(knownShrink, "", "opus")
	s.state.Jobs = []Job{
		{ID: "01010101010101010101010101010101", Path: history, Profile: Upscale, Encoder: "remote", State: "done", ResultBytes: known.Bytes, FinishedAt: known.Modified, Rescanned: true},
		{ID: "02020202020202020202020202020202", Path: knownShrink, Profile: "standard", State: "done", ResultBytes: shrunk.Bytes},
	}
	add("movies/Ambiguous/movie.mkv", "", "aac")
	add("movies/Current upscale/movie.mkv", Upscale, "flac")
	add("movies/Current shrink/movie.mkv", "high", "opus")
	stale := "movies/Replaced/movie.mkv"
	add(stale, "", "flac")
	full := filepath.Join(s.Root, stale)
	if err := os.Rename(full, full+".old"); err != nil {
		t.Fatal(err)
	}
	writeSource(t, s.Root, stale)
	if err := s.save(); err != nil {
		t.Fatal(err)
	}

	s.MountOK = func() bool { return false }
	if _, err := s.UpscaleBackfill(t.Context()); err == nil {
		t.Fatal("unmounted share accepted")
	}
	s.MountOK = func() bool { return true }
	first, err := s.UpscaleBackfill(t.Context())
	if err != nil || first.Complete || first.Ambiguous != 1 || !reflect.DeepEqual(first.AmbiguousPaths, []string{"movies/Ambiguous/movie.mkv"}) ||
		!reflect.DeepEqual(first.Paths, []string{totoro, "movies/Current upscale/movie.mkv", history}) {
		t.Fatal(first, err)
	}
	if _, err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	afterClear, err := s.UpscaleBackfill(t.Context())
	if err != nil || !reflect.DeepEqual(afterClear.Paths, first.Paths) || afterClear.Ambiguous != 1 {
		t.Fatal(afterClear, err)
	}
	s.saveFault = func() error { return errors.New("state write failed") }
	if err := s.CompleteUpscaleBackfill(); err == nil || s.state.UpscaleBackfillVersion != 0 {
		t.Fatal("failed write committed a completion marker")
	}
	s.saveFault = nil
	if err := s.CompleteUpscaleBackfill(); err != nil {
		t.Fatal(err)
	}
	restart, err := New(s.Dir, s.Root)
	if err != nil {
		t.Fatal(err)
	}
	done, err := restart.UpscaleBackfill(t.Context())
	if err != nil || !done.Complete || len(done.Paths) != 0 {
		t.Fatal(done, err)
	}
}

func TestKnownUpscaleCannotBeQueuedWithStaleLibrary(t *testing.T) {
	for _, evidence := range []string{"history", "tag", "profile"} {
		t.Run(evidence, func(t *testing.T) {
			s, rel := fixture(t)
			entry := s.state.Cache[rel]
			entry.Probe = upscaled()
			switch evidence {
			case "history":
				entry.Probe.Format.Tags = nil
				s.state.Jobs = []Job{{Path: rel, Profile: Upscale, State: "done", ResultBytes: 500000000, FinishedAt: entry.Modified, Rescanned: true}}
			case "profile":
				entry.Probe.Format.Tags = nil
				entry.Profile = Upscale
			}
			s.state.Cache[rel] = entry
			if s.files[rel].Status != "ready" || entry.Done {
				t.Fatal("fixture is already marked done")
			}
			for _, auto := range []bool{false, true} {
				jobs, err := s.Submit(Input{Paths: []string{rel}, Profile: "high", Confirm: "replace-originals", Auto: auto})
				if err != nil || len(jobs) != 0 {
					t.Fatal(jobs, err)
				}
			}
			view, err := s.UpscaleBackfill(t.Context())
			if err != nil || !reflect.DeepEqual(view.Paths, []string{rel}) || !s.state.Cache[rel].Done {
				t.Fatal(view, err)
			}
		})
	}
}

func TestAlreadyQueuedJobRefusesTaggedSource(t *testing.T) {
	s, rel := fixture(t)
	submit(t, s, rel)
	s.Inspect = func(context.Context, *os.File) (Probe, error) { return upscaled(), nil }
	s.Encode = func(context.Context, *os.File, string, Probe, string, string, func(float64)) error {
		t.Fatal("encoded an upscale result")
		return nil
	}
	s.Settings(false)
	if !s.step(t.Context()) {
		t.Fatal("job did not run")
	}
	job := s.Status().Jobs[0]
	if job.State != "failed" || job.Error != "source is already an upscale result" {
		t.Fatal(job)
	}
}

func TestUpscaleHistoryRequiresMatchingShapeAndFinishTime(t *testing.T) {
	s, _ := fixture(t)
	for _, test := range []struct {
		name      string
		modify    func(*Probe)
		finished  time.Duration
		protected bool
		ambiguous bool
	}{
		{name: "Legacy upscale", protected: true},
		{name: "Replacement HDR remux", modify: func(p *Probe) { p.Streams[0].Transfer = "smpte2084"; p.FramesChecked = true }, ambiguous: true},
		{name: "Older SDR remux", finished: time.Minute, ambiguous: true},
		{name: "Replacement 1080p", modify: func(p *Probe) { p.Streams[0].Width, p.Streams[0].Height = 1920, 1080 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			rel := "movies/" + test.name + "/film.mkv"
			full := writeSource(t, s.Root, rel)
			info, err := os.Stat(full)
			if err != nil {
				t.Fatal(err)
			}
			probe := upscaled()
			probe.Format.Tags = nil
			if test.modify != nil {
				test.modify(&probe)
			}
			s.state.Cache[rel] = cached{Bytes: info.Size(), Inode: fileInode(info), Modified: info.ModTime(), Probe: probe}
			s.state.Jobs = []Job{{Path: rel, Profile: Upscale, State: "done", Rescanned: true, FinishedAt: info.ModTime().Add(test.finished)}}
			if err := s.Scan(t.Context()); err != nil {
				t.Fatal(err)
			}
			if entry := s.state.Cache[rel]; entry.Done != test.protected || s.files[rel].Upscaled != test.protected {
				t.Fatal(entry, s.files[rel])
			}
			view, err := s.UpscaleBackfill(t.Context())
			if err != nil || slices.Contains(view.Paths, rel) != test.protected || slices.Contains(view.AmbiguousPaths, rel) != test.ambiguous {
				t.Fatal(view, err)
			}
		})
	}
}

func TestBackfillKeepsMatchingRepairsAcrossCacheChanges(t *testing.T) {
	s, stable := fixture(t)
	changed := "movies/Another/film.mkv"
	revision := s.cacheRevision
	repair := s.state.Cache[stable]
	repair.Done, repair.Profile = true, Upscale
	other := repair
	other.Inode++
	repairs := map[string]cached{stable: repair, changed: other}
	s.cacheRevision++
	other.Inode++
	other.Done, other.Profile = false, ""
	s.state.Cache[changed] = other
	if err := s.recordBackfill(revision, repairs); err != nil {
		t.Fatal(err)
	}
	if len(repairs) != 1 || !s.state.Cache[stable].Done || s.state.Cache[stable].Profile != Upscale || s.state.Cache[changed].Done {
		t.Fatal(repairs, s.state.Cache)
	}
}
