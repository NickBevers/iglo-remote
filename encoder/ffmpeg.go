package encoder

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/NickBevers/iglo-remote/encode"
	"github.com/NickBevers/iglo-remote/remoteproto"
)

// The pinned FFmpeg: the same Jellyfin FFmpeg as the Video tools worker, as
// a portable build, so a Manjaro update can't change the output. The NVIDIA
// driver comes from the system. Checksum from the GitHub release, checked on
// 2 December 2026.
const (
	FFmpegVersion = "7.1.4-3"
	ffmpegURL     = "https://github.com/jellyfin/jellyfin-ffmpeg/releases/download/v7.1.4-3/jellyfin-ffmpeg_7.1.4-3_portable_linux64-gpl.tar.xz"
	ffmpegSHA256  = "cab9ff40a47e4232d231e4eb7e4e85fabfeec56c6905266bc94291fc0881f83f"
)

// InstallFFmpeg downloads the pinned build into dir and checks it.
func InstallFFmpeg(ctx context.Context, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	archive := filepath.Join(dir, "ffmpeg.tar.xz")
	defer os.Remove(archive)
	req, err := http.NewRequestWithContext(ctx, "GET", ffmpegURL, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("download FFmpeg: %s", resp.Status)
	}
	f, err := os.Create(archive)
	if err != nil {
		return err
	}
	sum := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, sum), resp.Body); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != ffmpegSHA256 {
		return fmt.Errorf("FFmpeg checksum is %s, want %s", got, ffmpegSHA256)
	}
	if out, err := exec.CommandContext(ctx, "tar", "-xJf", archive, "-C", dir).CombinedOutput(); err != nil {
		return fmt.Errorf("unpack FFmpeg: %v: %s", err, out)
	}
	return nil
}

// FFmpeg runs the pinned build in Dir.
type FFmpeg struct {
	Dir string
}

func (f FFmpeg) ffmpeg() string  { return filepath.Join(f.Dir, "ffmpeg") }
func (f FFmpeg) ffprobe() string { return filepath.Join(f.Dir, "ffprobe") }

// Version returns the first line of ffmpeg -version.
func (f FFmpeg) Version(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, f.ffmpeg(), "-hide_banner", "-version").Output()
	if err != nil {
		return "", err
	}
	return strings.SplitN(string(out), "\n", 2)[0], nil
}

// Probe reads the source like the worker does.
func (f FFmpeg) Probe(ctx context.Context, path string) (encode.Probe, error) {
	out, err := exec.CommandContext(ctx, f.ffprobe(), "-v", "error", "-show_streams", "-show_format", "-show_chapters", "-of", "json", path).Output()
	if err != nil {
		return encode.Probe{}, fmt.Errorf("ffprobe: %w", err)
	}
	var p encode.Probe
	if err := json.Unmarshal(out, &p); err != nil {
		return p, err
	}
	if _, err := p.Video(); err != nil {
		return p, err
	}
	return p, nil
}

// Encode runs hevc_nvenc with the same stream mapping as the worker. It
// reports progress from 0 to 1.
func (f FFmpeg) Encode(ctx context.Context, job remoteproto.RemoteJob, probe encode.Probe, source, out string, progress func(float64)) error {
	args := encode.ArgumentsFor(probe, job.Kind, job.Profile, source, out, encode.NVENC)
	if job.Profile == encode.Upscale {
		shader := ""
		if encode.AnimeKind(job.Kind) {
			var err error
			if shader, err = writeModeA(filepath.Dir(out)); err != nil {
				return err
			}
		}
		args = encode.UpscaleArguments(probe, job.Kind, source, out, shader)
	}
	cmd := exec.CommandContext(ctx, f.ffmpeg(), args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr := &tail{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	duration := probe.VideoDuration()
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		value, ok := strings.CutPrefix(scanner.Text(), "out_time_us=")
		if !ok || duration <= 0 {
			continue
		}
		if us, err := strconv.ParseFloat(value, 64); err == nil && us > 0 {
			progress(min(us/1e6/duration, 1))
		}
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("ffmpeg failed: %v: %s", err, stderr.String())
	}
	return nil
}

// tail keeps the end of FFmpeg's error output for the error message.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > 2048 {
		t.b = t.b[len(t.b)-2048:]
	}
	return len(p), nil
}
func (t *tail) String() string { return strings.TrimSpace(string(t.b)) }
