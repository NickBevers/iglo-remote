package shrink

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/NickBevers/iglo-remote/encode"
)

// readProgress turns FFmpeg's -progress blocks into a fraction of the source.
// FFmpeg 7.1 reports out_time_us as the lowest DTS over all output streams and
// prints N/A while any stream has written nothing (fftools/ffmpeg_sched.c,
// trailing_dts, Jellyfin FFmpeg v7.1.4-3, checked 2026-11-11). Matroska
// attachments never write a packet, so with fonts mapped out_time_us stays N/A
// for the whole encode. The frame line counts packets of the first video
// output, which is the primary video here, so it is the fallback.
func readProgress(r io.Reader, p Probe, progress func(float64)) error {
	duration := p.Duration()
	frames := duration * p.FrameRate()
	report := func(v float64) {
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			progress(math.Max(0, math.Min(0.99, v)))
		}
	}
	var frame float64
	timed := false
	scan := bufio.NewScanner(r)
	for scan.Scan() {
		key, value, ok := strings.Cut(scan.Text(), "=")
		if !ok {
			continue
		}
		switch key {
		case "frame":
			frame, _ = strconv.ParseFloat(value, 64)
		case "out_time_us":
			v, err := strconv.ParseFloat(value, 64)
			timed = err == nil
			if timed && duration > 0 {
				report(v / 1e6 / duration)
			}
		case "progress":
			// One block ends here. Use frames only when it had no time.
			if !timed && frames > 0 {
				report(frame / frames)
			}
			timed = false
		}
	}
	return scan.Err()
}

type Encoder struct {
	FFmpeg, FFprobe string
	GPU             bool
}

func NewEncoder() *Encoder {
	return &Encoder{FFmpeg: "/usr/lib/jellyfin-ffmpeg/ffmpeg", FFprobe: "/usr/lib/jellyfin-ffmpeg/ffprobe"}
}

// Process groups let cancellation stop nice/ionice and all their children.
func lowCommand(ctx context.Context, binary string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "nice", append([]string{"-n", "15", "ionice", "-c", "3", binary}, args...)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

type limitedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.limit {
		return 0, errors.New("tool output too large")
	}
	return b.Buffer.Write(p)
}
func (e *Encoder) Probe(ctx context.Context, f *os.File) (Probe, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	f.Seek(0, 0)
	cmd := lowCommand(ctx, e.FFprobe, "-v", "error", "-protocol_whitelist", "file,pipe", "-format_whitelist", "mov,matroska,webm,avi,mpegts,mpeg", "-show_streams", "-show_format", "-show_chapters", "-of", "json", "/dev/fd/3")
	cmd.ExtraFiles = []*os.File{f}
	b := &limitedBuffer{limit: 1 << 20}
	cmd.Stdout = b
	cmd.Stderr = &limitedBuffer{limit: 8192}
	if err := cmd.Run(); err != nil {
		return Probe{}, fmt.Errorf("ffprobe failed: %w", err)
	}
	var p Probe
	if err := json.Unmarshal(b.Bytes(), &p); err != nil {
		return p, err
	}
	d := p.Duration()
	v, err := p.Video()
	if err != nil || d <= 0 || math.IsNaN(d) || math.IsInf(d, 0) || v.Width <= 0 || v.Height <= 0 {
		return p, errors.New("invalid video probe")
	}
	if p.NeedsFrameCheck() {
		plus, static, err := e.checkFrames(ctx, f)
		if err != nil {
			return p, err
		}
		p.AddFrames(plus, static)
	}
	return p, nil
}

// checkFrames decodes the first three video frames. The HEVC decoder attaches
// HDR10+ SEI to each frame as AV_FRAME_DATA_DYNAMIC_HDR_PLUS, named
// hdr10Plus (hevc/hevcdec.c and libavutil/frame.c, Jellyfin FFmpeg
// v7.1.4-3, checked 2026-12-02). Re-encoding would drop it for good, so these
// files are skipped.
func (e *Encoder) checkFrames(ctx context.Context, f *os.File) (bool, []SideData, error) {
	f.Seek(0, 0)
	cmd := lowCommand(ctx, e.FFprobe, "-v", "error", "-protocol_whitelist", "file,pipe", "-format_whitelist", "mov,matroska,webm,avi,mpegts,mpeg", "-read_intervals", "%+#3", "-select_streams", "v:0", "-show_frames", "-of", "json", "/dev/fd/3")
	cmd.ExtraFiles = []*os.File{f}
	b := &limitedBuffer{limit: 1 << 20}
	cmd.Stdout = b
	cmd.Stderr = &limitedBuffer{limit: 8192}
	if err := cmd.Run(); err != nil {
		return false, nil, fmt.Errorf("ffprobe frames failed: %w", err)
	}
	return encode.ParseFrames(b.Bytes())
}

func (e *Encoder) DetectGPU(ctx context.Context) bool {
	e.GPU = false
	if _, err := os.Stat("/dev/dri/renderD128"); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := lowCommand(ctx, e.FFmpeg, "-nostdin", "-v", "error", "-init_hw_device", "vaapi=va:/dev/dri/renderD128", "-init_hw_device", "qsv=qs@va", "-filter_hw_device", "qs", "-f", "lavfi", "-i", "color=s=128x128:d=0.2", "-vf", "format=p010le,hwupload=extra_hw_frames=16", "-c:v", "hevc_qsv", "-profile:v", "main10", "-preset", "veryslow", "-global_quality:v", "21", "-f", "null", "-")
	cmd.Stdout = &limitedBuffer{limit: 8192}
	cmd.Stderr = &limitedBuffer{limit: 8192}
	e.GPU = cmd.Run() == nil
	return e.GPU
}
func (e *Encoder) Encode(ctx context.Context, f *os.File, out string, p Probe, kind, profile string, progress func(float64)) error {
	if reason := p.UnsupportedReason(); reason != "" {
		return errors.New(reason)
	}
	cmd := lowCommand(ctx, e.FFmpeg, Arguments(p, kind, profile, "/dev/fd/3", out, e.GPU)...)
	cmd.ExtraFiles = []*os.File{f}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr := &limitedBuffer{limit: 32768}
	cmd.Stderr = stderr
	if err = cmd.Start(); err != nil {
		return err
	}
	scanErr := readProgress(pipe, p, progress)
	err = cmd.Wait()
	if err != nil {
		if reason := firstError(stderr.String()); reason != "" {
			return fmt.Errorf("ffmpeg failed: %w: %s", err, reason)
		}
		return fmt.Errorf("ffmpeg failed: %w", err)
	}
	return scanErr
}

// firstError is the first line FFmpeg wrote with -v error. It names the cause;
// later lines only report the failure spreading. libva writes its own info
// lines to the same stream, so those are skipped. Paths in it are library
// paths that the job already shows.
func firstError(stderr string) string {
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "libva info:") {
			continue
		}
		if len(line) > 300 {
			line = line[:300]
		}
		return line
	}
	return ""
}
