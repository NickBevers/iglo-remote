package encode

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestVideoDurationAndChapterVerification(t *testing.T) {
	src, out := sourceProbe(), resultProbe()
	out.Streams[0].Duration = "1300" // Container duration is still identical.
	if Verify(src, out, "anime") == nil {
		t.Fatal("used container duration instead of video")
	}
	for _, tc := range []struct {
		source, result string
		ok             bool
	}{{"100", "101.1", true}, {"100", "101.101", false}, {"1440", "1442.44", true}, {"1440", "1442.441", false}, {"7200", "7203", true}, {"7200", "7203.01", false}} {
		src, out = sourceProbe(), resultProbe()
		src.Streams[0].Duration = tc.source
		out.Streams[0].Duration = tc.result
		if got := Verify(src, out, "anime") == nil; got != tc.ok {
			t.Fatalf("duration %s -> %s: %v", tc.source, tc.result, got)
		}
	}
	src, out = sourceProbe(), resultProbe()
	src.Chapters = []json.RawMessage{json.RawMessage(`{"id":1}`)}
	if Verify(src, out, "anime") == nil {
		t.Fatal("dropped chapters")
	}
	out.Chapters = src.Chapters
	if err := Verify(src, out, "anime"); err != nil {
		t.Fatal(err)
	}
	src.Streams[0].Duration = ""
	src.Streams[0].Tags = map[string]string{"DURATION": "00:24:00.000000000"}
	if src.VideoDuration() != 1440 {
		t.Fatal(src.VideoDuration())
	}
	delete(src.Streams[0].Tags, "DURATION")
	if Verify(src, out, "anime") == nil {
		t.Fatal("accepted unknown video duration")
	}
}
func TestStatisticsAreClearedOnlyOnEncodedStreams(t *testing.T) {
	p := sourceProbe()
	tags := map[string]string{"BPS": "9", "BPS-eng": "9", "NUMBER_OF_BYTES": "9", "NUMBER_OF_FRAMES-eng": "9", "DURATION": "00:24:00", "_STATISTICS_WRITING_APP": "mkvmerge", "_STATISTICS_TAGS": "BPS", "title": "Keep"}
	for i := range p.Streams {
		p.Streams[i].Tags = tags
	}
	args := strings.Join(Arguments(p, "movies", "standard", "in", "out", false), " ")
	for _, tag := range []string{"BPS", "BPS-eng", "NUMBER_OF_BYTES", "NUMBER_OF_FRAMES-eng", "DURATION", "_STATISTICS_WRITING_APP", "_STATISTICS_TAGS"} {
		for _, spec := range []string{"v:0", "a:0"} {
			if !strings.Contains(args, "-metadata:s:"+spec+" "+tag+"=") {
				t.Fatal("stale tag", args)
			}
		}
	}
	for _, bad := range []string{"-metadata:s:a:1 BPS=", "-metadata:s:s:0 DURATION=", "title="} {
		if strings.Contains(args, bad) {
			t.Fatal("cleared metadata on a copied stream", args)
		}
	}
}
func TestRealFFmpegClearsStatistics(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe is not installed")
	}
	dir := t.TempDir()
	src, out := filepath.Join(dir, "source.mkv"), filepath.Join(dir, "result.mkv")
	cmd := exec.Command(ffmpeg, "-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=64x64:r=10:d=1", "-f", "lavfi", "-i", "sine=frequency=440:duration=1", "-c:v", "libx264", "-c:a", "flac", "-metadata:s:v:0", "BPS=99999999", "-metadata:s:a:0", "NUMBER_OF_BYTES=999999999", "-metadata:s:a:0", "title=Keep track title", src)
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate fixture: %v %s", err, data)
	}
	probe := func(path string) Probe {
		t.Helper()
		data, err := exec.Command(ffprobe, "-v", "error", "-show_streams", "-show_format", "-show_chapters", "-of", "json", path).Output()
		if err != nil {
			t.Fatal(err)
		}
		var p Probe
		if err = json.Unmarshal(data, &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	before := probe(src)
	if before.Streams[0].Tags["BPS"] != "99999999" {
		t.Fatal("fixture lacks stale tags")
	}
	cmd = exec.Command(ffmpeg, Arguments(before, "anime", "standard", src, out, false)...)
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("encode fixture: %v %s", err, data)
	}
	after := probe(out)
	if err = Verify(before, after, "anime"); err != nil {
		t.Fatal(err)
	}
	if after.Streams[0].Tags["BPS"] == "99999999" || after.Streams[1].Tags["NUMBER_OF_BYTES"] == "999999999" {
		t.Fatal("copied stale statistics")
	}
	if after.Streams[1].Tags["title"] != "Keep track title" {
		t.Fatal("lost ordinary stream metadata")
	}
}

// The HDR10 chain from source frames to the result's Matroska track needs
// FFmpeg 7 or newer, like the pinned Jellyfin FFmpeg v7.1.4-3: older encoders
// don't take frame side data at init. CI's Ubuntu FFmpeg is older and skips.
func TestRealFFmpegKeepsHDR10(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe is not installed")
	}
	version, err := exec.Command(ffmpeg, "-version").Output()
	if err != nil {
		t.Fatal(err)
	}
	var major int
	if _, err := fmt.Sscanf(string(version), "ffmpeg version %d.", &major); err != nil || major < 7 {
		t.Skipf("needs FFmpeg 7 or newer: %.40s", version)
	}
	dir := t.TempDir()
	src, out := filepath.Join(dir, "source.mkv"), filepath.Join(dir, "result.mkv")
	cmd := exec.Command(ffmpeg, "-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=64x64:r=10:d=1,format=yuv420p10le,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc", "-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libx265", "-x265-params", "log-level=error:hdr10=1:repeat-headers=1:master-display=G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,50):max-cll=1000,400", "-c:a", "flac", "-metadata:s:a:0", "language=jpn", src)
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("no libx265 for the fixture: %v %s", err, data)
	}
	probe := func(path string) Probe {
		t.Helper()
		data, err := exec.Command(ffprobe, "-v", "error", "-show_streams", "-show_format", "-show_chapters", "-of", "json", path).Output()
		if err != nil {
			t.Fatal(err)
		}
		var p Probe
		if err = json.Unmarshal(data, &p); err != nil {
			t.Fatal(err)
		}
		// The same frame check as Encoder.checkFrames, without nice and ionice.
		frames, err := exec.Command(ffprobe, "-v", "error", "-read_intervals", "%+#3", "-select_streams", "v:0", "-show_frames", "-of", "json", path).Output()
		if err != nil {
			t.Fatal(err)
		}
		plus, static, err := ParseFrames(frames)
		if err != nil {
			t.Fatal(err)
		}
		p.AddFrames(plus, static)
		return p
	}
	before := probe(src)
	if v, _ := before.Video(); v.Transfer != "smpte2084" || before.HDR10Plus {
		t.Fatalf("fixture is not plain HDR10: %+v", v)
	}
	// FFmpeg 9 writes the HDR10 data only into the HEVC stream here, so it
	// comes from the frames.
	if v, _ := before.Video(); len(v.SideData) != 2 {
		t.Fatalf("source HDR10 data not found: %+v", v.SideData)
	}
	cmd = exec.Command(ffmpeg, Arguments(before, "anime", "standard", src, out, false)...)
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("encode fixture: %v %s", err, data)
	}
	after := probe(out)
	if err = Verify(before, after, "anime"); err != nil {
		t.Fatal(err)
	}
	v, _ := after.Video()
	mdcv, ok := v.sideData(masteringDisplay)
	cll, ok2 := v.sideData(contentLightLevel)
	if !ok || !ok2 || mdcv.MaxLuminance != "1000/1" || cll.MaxContent != 1000 || cll.MaxAverage != 400 {
		t.Fatalf("result lost HDR10 metadata: %+v", v.SideData)
	}
	// Verification now also compares the track metadata it carries.
	broken := after
	broken.Streams = slices.Clone(after.Streams)
	broken.Streams[0].SideData = nil
	if err := Verify(after, broken, "anime"); err == nil {
		t.Fatal("lost track metadata accepted")
	}
}
