package encoder

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NickBevers/iglo-remote/shrink"
)

// fakeFFmpeg writes scripts that stand in for the pinned build.
func fakeFFmpeg(t *testing.T, ffmpeg, ffprobe string) FFmpeg {
	t.Helper()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte("#!/bin/sh\n"+ffmpeg), 0o755)
	os.WriteFile(filepath.Join(dir, "ffprobe"), []byte("#!/bin/sh\n"+ffprobe), 0o755)
	return FFmpeg{Dir: dir}
}

func TestEncodeRunsNVENCAndReportsProgress(t *testing.T) {
	args := filepath.Join(t.TempDir(), "args")
	f := fakeFFmpeg(t, `printf '%s\n' "$@" > `+args+`
echo out_time_us=720000000
echo progress=continue
echo out_time_us=1440000000
echo progress=end
for last; do :; done
echo result > "$last"
`, "")
	var seen []float64
	out := filepath.Join(t.TempDir(), "result.mkv")
	job := shrink.RemoteJob{ID: strings.Repeat("a", 32), Kind: "series", Profile: "high"}
	if err := f.Encode(context.Background(), job, probe("hevc", "yuv420p10le"), "source.mkv", out, func(v float64) { seen = append(seen, v) }); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[0] != 0.5 || seen[1] != 0.99 {
		t.Fatalf("progress %v", seen)
	}
	data, _ := os.ReadFile(args)
	a := strings.ReplaceAll(string(data), "\n", " ")
	if !strings.Contains(a, "-c:v:0 hevc_nvenc") || !strings.Contains(a, "-cq:v:0 26") || !strings.Contains(a, "-i source.mkv") {
		t.Fatalf("arguments: %s", a)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatal("no result")
	}
}

// With subtitles that wrote nothing yet, FFmpeg prints out_time_us=N/A. The
// frame count gives the progress then, as found on a 4K film with 15
// subtitle tracks.
func TestEncodeReportsProgressFromFrames(t *testing.T) {
	f := fakeFFmpeg(t, `echo frame=8631
echo out_time_us=N/A
echo progress=continue
for last; do :; done
echo result > "$last"
`, "")
	p := probe("hevc", "yuv420p10le")
	p.Streams[0].AvgRate = "24000/1001"
	var seen []float64
	out := filepath.Join(t.TempDir(), "result.mkv")
	job := shrink.RemoteJob{ID: strings.Repeat("a", 32), Kind: "series", Profile: "high"}
	if err := f.Encode(context.Background(), job, p, "source.mkv", out, func(v float64) { seen = append(seen, v) }); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] < 0.249 || seen[0] > 0.251 {
		t.Fatalf("progress %v", seen)
	}
}

func TestEncodeReportsFFmpegErrors(t *testing.T) {
	f := fakeFFmpeg(t, "echo 'No NVENC capable devices found' >&2\nexit 1\n", "")
	err := f.Encode(context.Background(), shrink.RemoteJob{Kind: "series", Profile: "high"}, probe("hevc", "yuv420p10le"), "in", "out", func(float64) {})
	if err == nil || !strings.Contains(err.Error(), "No NVENC capable devices found") {
		t.Fatalf("error: %v", err)
	}
}

func TestProbeReadsTheSource(t *testing.T) {
	f := fakeFFmpeg(t, "", `echo '{"streams":[{"index":0,"codec_type":"video","codec_name":"hevc","width":3840,"height":2160}],"format":{"duration":"3505.5"}}'`)
	p, err := f.Probe(context.Background(), "source.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := p.Video(); !v.UHD() || p.Duration() != 3505.5 {
		t.Fatalf("probe: %+v", p)
	}
}
