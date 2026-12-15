package shrink

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/NickBevers/iglo-remote/encode"
)

// The persisted version lets an updated backfill run once.
const upscaleBackfillVersion = 2

type UpscaleBackfill struct {
	Complete       bool     `json:"complete"`
	Paths          []string `json:"paths,omitempty"`
	Ambiguous      int      `json:"ambiguous,omitempty"`
	AmbiguousPaths []string `json:"ambiguousPaths,omitempty"`
}

func completedJobs(jobs []Job) map[string]Job {
	byPath := make(map[string]Job, len(jobs))
	for _, job := range jobs {
		if job.State == "done" {
			byPath[job.Path] = job
		}
	}
	return byPath
}

func (c cached) knownUpscale(completed Job) bool {
	if c.Probe.HasUpscaleTag() || c.Profile == Upscale {
		return true
	}
	return c.Profile == "" && completed.Profile == Upscale && !completed.FinishedAt.IsZero() &&
		!c.Modified.Before(completed.FinishedAt) && legacyUpscaleShape(c.Probe)
}

func legacyUpscaleShape(p Probe) bool {
	video, err := p.Video()
	return err == nil && video.Codec == "hevc" && video.Depth() == 10 && !video.HDR() &&
		video.Width > 0 && video.Height > 0 && video.Width <= 3840 && video.Height <= 2160 && (video.Width == 3840 || video.Height == 2160)
}

func (s *Service) UpscaleBackfill(ctx context.Context) (UpscaleBackfill, error) {
	s.mu.Lock()
	if s.state.UpscaleBackfillVersion == upscaleBackfillVersion {
		s.mu.Unlock()
		return UpscaleBackfill{Complete: true}, nil
	}
	// The initial scan discovers tagged files that have no saved history.
	if s.runCtx != nil && (s.library.ScannedAt.IsZero() || s.library.Error != "") {
		if s.library.Error != "" && !s.library.Scanning {
			s.RequestScan()
		}
		s.mu.Unlock()
		return UpscaleBackfill{}, errors.New("waiting for a successful initial library scan")
	}
	revision := s.cacheRevision
	jobs := completedJobs(s.state.Jobs)
	candidates := map[string]cached{}
	for rel, entry := range s.state.Cache {
		if entry.knownUpscale(jobs[rel]) || (entry.Done && entry.Profile == "" && jobs[rel].Profile == "" && legacyUpscaleShape(entry.Probe)) {
			candidates[rel] = entry
		}
	}
	for rel, job := range jobs {
		if job.Profile == Upscale {
			candidates[rel] = s.state.Cache[rel]
		}
	}
	s.mu.Unlock()

	if len(candidates) > 0 && !s.MountOK() {
		return UpscaleBackfill{}, errors.New("Videos share is unavailable")
	}
	view := UpscaleBackfill{}
	repairs := map[string]cached{}
	for rel, entry := range candidates {
		if err := ctx.Err(); err != nil {
			return UpscaleBackfill{}, err
		}
		if ValidatePath(rel) != nil || strings.Count(rel, "/") < 2 || !strings.EqualFold(path.Ext(rel), ".mkv") {
			continue
		}
		job := jobs[rel]
		// The completion flow already handles jobs still waiting for acknowledgement.
		if job.Profile == Upscale && !job.Rescanned {
			continue
		}
		current, err := s.inspectBackfillFile(ctx, rel, entry, job.Profile == Upscale)
		if errors.Is(err, errChanged) {
			continue
		}
		if err != nil {
			return UpscaleBackfill{}, err
		}
		if current.Bytes == 0 {
			continue
		}
		confirmed := current.knownUpscale(job)
		if !confirmed && current.Done && current.Profile == "" && job.Profile == "" && legacyUpscaleShape(current.Probe) {
			// Shrink converts these tracks to Opus. A verified 4K done file
			// retaining lossless audio can only be an upscale.
			confirmed = slices.ContainsFunc(current.Probe.Streams, func(stream Stream) bool {
				return stream.Type == "audio" && encode.Lossless(stream)
			})
		}
		if !confirmed {
			video, err := current.Probe.Video()
			if err != nil || video.Width <= 0 || video.Height <= 0 || video.UHD() {
				view.AmbiguousPaths = append(view.AmbiguousPaths, rel)
			}
			continue
		}
		current.Done, current.Profile = true, Upscale
		repairs[rel] = current
	}
	if err := s.recordBackfill(revision, repairs); err != nil {
		return UpscaleBackfill{}, err
	}
	view.Paths = slices.Sorted(maps.Keys(repairs))
	slices.Sort(view.AmbiguousPaths)
	view.Ambiguous = len(view.AmbiguousPaths)
	return view, nil
}

func (s *Service) inspectBackfillFile(ctx context.Context, rel string, previous cached, fromHistory bool) (cached, error) {
	parent, input, err := s.openSource(rel)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrInvalid) {
		return cached{}, nil
	}
	if err != nil {
		return cached{}, err
	}
	defer input.Close()
	defer parent.Close()
	info, err := input.Stat()
	if err != nil {
		return cached{}, err
	}
	if previous.identity().matchesResult(info) {
		previous.Bytes, previous.Inode, previous.Modified = info.Size(), fileInode(info), info.ModTime()
		return previous, nil
	}
	if !fromHistory {
		return cached{}, nil
	}
	s.probeMu.Lock()
	probe, err := s.Inspect(ctx, input)
	s.probeMu.Unlock()
	if err != nil {
		return cached{}, err
	}
	now, err := input.Stat()
	if err != nil {
		return cached{}, err
	}
	visible, err := statAt(parent, path.Base(rel))
	if err != nil {
		return cached{}, err
	}
	if SourceChanged(info, now) || SourceChanged(now, visible) {
		return cached{}, errChanged
	}
	return cached{Bytes: now.Size(), Inode: fileInode(now), Modified: now.ModTime(), Probe: probe}, nil
}

func (s *Service) recordBackfill(revision uint64, repairs map[string]cached) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cacheRevision != revision {
		// Use the latest scan and swap records to keep repairs for files
		// that still have the same identity.
		for rel, repair := range repairs {
			current, ok := s.state.Cache[rel]
			if !ok || !repair.identity().matchesResultIdentity(current.identity()) ||
				(current.Profile != "" && current.Profile != Upscale) {
				delete(repairs, rel)
				continue
			}
			current.Done, current.Profile = true, Upscale
			repairs[rel] = current
		}
	}
	var updated map[string]cached
	for rel, entry := range repairs {
		existing := s.state.Cache[rel]
		if existing.Done && existing.Profile == Upscale && existing.identity().same(entry.identity()) {
			continue
		}
		if updated == nil {
			updated = maps.Clone(s.state.Cache)
		}
		updated[rel] = entry
	}
	if updated == nil {
		return nil
	}
	old := s.state.Cache
	s.state.Cache = updated
	if err := s.saveDurable(); err != nil {
		s.state.Cache = old
		return err
	}
	s.cacheRevision++
	for rel, entry := range repairs {
		if f, ok := s.files[rel]; ok {
			f.Status, f.Reason, f.Upscaled, f.Upscalable = "done", "", true, false
			f.Bytes, f.Modified = entry.Bytes, entry.Modified
			s.files[rel] = f
		}
	}
	s.library.Kinds = buildTree(s.files)
	s.emit("library")
	return nil
}

func (s *Service) CompleteUpscaleBackfill() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.UpscaleBackfillVersion == upscaleBackfillVersion {
		return nil
	}
	old := s.state.UpscaleBackfillVersion
	s.state.UpscaleBackfillVersion = upscaleBackfillVersion
	if err := s.saveDurable(); err != nil {
		s.state.UpscaleBackfillVersion = old
		return err
	}
	return nil
}
