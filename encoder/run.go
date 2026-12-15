package encoder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/NickBevers/iglo-remote/encode"
	"github.com/NickBevers/iglo-remote/remoteproto"
)

var (
	errUserBack  = errors.New("the user came back")
	errNotSmall  = errors.New("the result is not at least 10% smaller")
	errNoSpace   = errors.New("not enough free disk space")
	errStopping  = errors.New("iglo-encoder is stopping")
	keepDownload = 2 * 24 * time.Hour
)

// Runner leases jobs while the machine is idle and encodes them.
type Runner struct {
	Client  *Client
	Idle    Idle
	GPUBusy func(context.Context) (bool, string)
	// OtherGPUWork replaces GPUBusy during an upscale, which loads the GPU
	// itself. Without it, an upscale doesn't step aside for other GPU work.
	OtherGPUWork func(context.Context) (bool, string)
	Probe        func(context.Context, string) (encode.Probe, error)
	Encode       func(context.Context, remoteproto.RemoteJob, encode.Probe, string, string, func(float64)) error
	Work         string
	Logf         func(string, ...any)
	// Poll is the wait between lease attempts, Check how often the user and
	// the lease are checked during a job, Report how often progress goes to
	// the worker. The worker drops a lease after 2 minutes without word.
	Poll, Check, Report time.Duration
	Free                func(string) (uint64, error)

	last string
}

// NewRunner sets the defaults for the real machine.
func NewRunner(client *Client, ffmpeg FFmpeg, work string, logf func(string, ...any)) *Runner {
	return &Runner{
		Client: client, Idle: SessionIdle, GPUBusy: GPUBusy, OtherGPUWork: OtherGPUWork, Probe: ffmpeg.Probe, Encode: ffmpeg.Encode,
		Work: work, Logf: logf, Poll: time.Minute, Check: 10 * time.Second, Report: 30 * time.Second, Free: freeBytes,
	}
}

func freeBytes(dir string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

// say logs a waiting reason only when it changes.
func (r *Runner) say(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	if line != r.last {
		r.Logf("%s", line)
		r.last = line
	}
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// Run works until ctx ends.
func (r *Runner) Run(ctx context.Context) {
	if err := os.MkdirAll(r.Work, 0o700); err != nil {
		r.Logf("work folder: %v", err)
	}
	for ctx.Err() == nil {
		r.cleanWork()
		if idle, why := r.Idle(ctx); !idle {
			r.say("waiting: %s", why)
			sleep(ctx, r.Poll)
			continue
		}
		if busy, why := r.GPUBusy(ctx); busy {
			r.say("waiting: %s", why)
			sleep(ctx, r.Poll)
			continue
		}
		job, ok, err := r.Client.Lease(ctx)
		if err != nil {
			r.say("could not ask the worker for a job: %v", err)
			sleep(ctx, r.Poll)
			continue
		}
		if !ok {
			r.say("idle, no jobs waiting")
			sleep(ctx, r.Poll)
			continue
		}
		r.last = ""
		r.dropOthers(job.ID)
		r.Job(ctx, job)
	}
}

// cleanWork removes downloads of jobs that never came back.
func (r *Runner) cleanWork() {
	entries, err := os.ReadDir(r.Work)
	if err != nil {
		return
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > keepDownload {
			os.RemoveAll(filepath.Join(r.Work, e.Name()))
		}
	}
}

// dropOthers removes the downloads of every job but this one. A job that is
// given back keeps its place in the queue, so it is usually the next lease and
// its download resumes. Another job means the old one was cancelled, moved to
// the Elite Mini or finished elsewhere, and its download is of no use.
func (r *Runner) dropOthers(id string) {
	entries, err := os.ReadDir(r.Work)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Name() != id {
			os.RemoveAll(filepath.Join(r.Work, e.Name()))
		}
	}
}

// Job runs one lease to its end: done, failed, given back or lost.
func (r *Runner) Job(parent context.Context, job remoteproto.RemoteJob) {
	r.Logf("job %s: %s (%s, %s, %.1f GB)", job.ID, job.Name, job.Kind, job.Profile, float64(job.SourceBytes)/1e9)
	dir := filepath.Join(r.Work, job.ID)
	source, out := filepath.Join(dir, "source.mkv"), filepath.Join(dir, "result.mkv")
	err := r.run(parent, job, dir, source, out)
	// Answers to the worker must reach it even when the job's context ended.
	answer, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	switch {
	case err == nil:
		r.Logf("job %s: uploaded", job.ID)
		os.RemoveAll(dir)
	case errors.Is(err, ErrLeaseGone):
		r.Logf("job %s: the worker ended the lease: %v", job.ID, err)
		os.RemoveAll(dir)
	case errors.Is(err, errNotSmall):
		r.Logf("job %s: %v", job.ID, err)
		r.Client.Fail(answer, job.ID, err, true)
		os.RemoveAll(dir)
	case errors.Is(err, errUserBack), errors.Is(err, errStopping), errors.Is(err, errNoSpace), isTransfer(err):
		// Keep the download, so the next try resumes it.
		r.Logf("job %s: giving it back: %v", job.ID, err)
		os.Remove(out)
		if err := r.Client.Release(answer, job.ID); err != nil && !errors.Is(err, ErrLeaseGone) {
			r.Logf("job %s: could not give it back, the worker will after 2 minutes: %v", job.ID, err)
		}
	default:
		r.Logf("job %s: failed: %v", job.ID, err)
		r.Client.Fail(answer, job.ID, err, false)
		os.RemoveAll(dir)
	}
}

// transferError marks network trouble, which is worth another try later.
type transferError struct{ error }

func (e transferError) Unwrap() error { return e.error }
func isTransfer(err error) bool {
	var t transferError
	return errors.As(err, &t)
}

func (r *Runner) run(parent context.Context, job remoteproto.RemoteJob, dir, source, out string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// The source and a result of at most its size, plus room to spare. An
	// upscale result may be twice the source.
	need := uint64(job.SourceBytes)*2 + 2<<30
	if job.Profile == encode.Upscale {
		need = uint64(job.SourceBytes)*3 + 2<<30
	}
	if free, err := r.Free(r.Work); err == nil && free < need {
		if info, err := os.Stat(source); err != nil || free+uint64(info.Size()) < need {
			return fmt.Errorf("%w: %.1f GB free", errNoSpace, float64(free)/1e9)
		}
	}
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	var mu sync.Mutex
	progress := 0.0
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		check := time.NewTicker(r.Check)
		defer check.Stop()
		report := time.NewTicker(r.Report)
		defer report.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-check.C:
				if idle, why := r.Idle(ctx); !idle {
					r.Logf("job %s: stopping: %s", job.ID, why)
					cancel(errUserBack)
					return
				}
				// Something else took the GPU, like a game. The encode
				// itself barely loads it: NVENC is a separate chip, and the
				// GPU stayed near 3% during encodes on an RTX 4070.
				busyCheck := r.GPUBusy
				if job.Profile == encode.Upscale {
					busyCheck = r.OtherGPUWork
				}
				if busyCheck == nil {
					continue
				}
				if busy, why := busyCheck(ctx); busy {
					r.Logf("job %s: stopping: %s", job.ID, why)
					cancel(errUserBack)
					return
				}
			case <-report.C:
				mu.Lock()
				value := progress
				mu.Unlock()
				if err := r.Client.Progress(ctx, job.ID, value); errors.Is(err, ErrLeaseGone) {
					cancel(err)
					return
				}
			}
		}
	}()
	defer func() {
		cancel(nil)
		<-watchDone
	}()
	cause := func(err error) error {
		if c := context.Cause(ctx); ctx.Err() != nil && c != nil {
			if parent.Err() != nil {
				return errStopping
			}
			return c
		}
		return err
	}
	if err := r.Client.Download(ctx, job, source); err != nil {
		return cause(transferError{err})
	}
	probe, err := r.Probe(ctx, source)
	if err != nil {
		return cause(err)
	}
	os.Remove(out)
	err = r.Encode(ctx, job, probe, source, out, func(v float64) {
		mu.Lock()
		progress = v
		mu.Unlock()
	})
	if err != nil {
		return cause(err)
	}
	info, err := os.Stat(out)
	if err != nil {
		return err
	}
	// The worker refuses a shrink that is not 10% smaller and an upscale over
	// twice the source: say so instead of uploading it.
	if err := encode.CheckSizeFor(job.Profile, job.SourceBytes, info.Size()); err != nil {
		if job.Profile == encode.Upscale {
			return err
		}
		return errNotSmall
	}
	if err := r.Client.Upload(ctx, job.ID, out); err != nil {
		if errors.Is(err, ErrLeaseGone) || errors.Is(err, ErrTooLarge) {
			return err
		}
		return cause(transferError{err})
	}
	return nil
}
