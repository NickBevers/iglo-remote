package shrink

import (
	"math"
	"strings"
	"testing"

	"github.com/NickBevers/iglo-remote/encode"
)

// progressBlock is one -progress block as Jellyfin FFmpeg 7.1.4 prints it.
func progressBlock(frame, outTime string) string {
	return "frame=" + frame + "\nfps=23.98\nstream_0_0_q=-0.0\nbitrate=N/A\ntotal_size=7340032\nout_time_us=" + outTime +
		"\nout_time_ms=" + outTime + "\nout_time=N/A\ndup_frames=0\ndrop_frames=0\nspeed=N/A\nprogress=continue\n"
}

func TestReadProgress(t *testing.T) {
	p := sourceProbe()
	p.Streams[0].AvgRate = "24000/1001"
	read := func(p Probe, stream string) []float64 {
		t.Helper()
		got := []float64{}
		if err := encode.ReadProgress(strings.NewReader(stream), p, func(v float64) { got = append(got, v) }); err != nil {
			t.Fatal(err)
		}
		return got
	}
	near := func(got []float64, want ...float64) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		for i := range want {
			if math.Abs(got[i]-want[i]) > 0.001 {
				t.Fatalf("got %v, want %v", got, want)
			}
		}
	}
	// With fonts mapped, out_time_us stays N/A, so frames give the fraction.
	// 1440 seconds at 23.976 fps is 34525 frames.
	near(read(p, progressBlock("8631", "N/A")+progressBlock("17263", "N/A")), 0.25, 0.5)
	// A real output time wins over frames.
	near(read(p, progressBlock("1", "720000000")), 0.5)
	// The base rate is the fallback, and the end stays below done.
	p.Streams[0].AvgRate, p.Streams[0].BaseRate = "0/0", "24/1"
	near(read(p, progressBlock("999999", "N/A")), 0.99)
	// Without a frame rate there is nothing to report.
	p.Streams[0].BaseRate = ""
	near(read(p, progressBlock("100", "N/A")))
}

func TestFirstError(t *testing.T) {
	stderr := "libva info: VA-API version 1.23.0\nlibva info: va_openDriver() returns 0\n[hevc_qsv @ 0x1] Current profile is unsupported\n[out#0/matroska @ 0x2] Nothing was written into output file\n"
	if got := firstError(stderr); got != "[hevc_qsv @ 0x1] Current profile is unsupported" {
		t.Fatalf("firstError = %q", got)
	}
	if got := firstError("libva info: only\n\n"); got != "" {
		t.Fatalf("firstError = %q", got)
	}
}

// hdr10 makes a probe HDR10 with the metadata FFprobe prints for a typical
// 1000-nit master.
func hdr10(p Probe) Probe {
	p.Streams[0].Transfer, p.Streams[0].Primaries, p.Streams[0].Space = "smpte2084", "bt2020", "bt2020nc"
	p.Streams[0].SideData = []SideData{
		{Type: "Mastering display metadata", RedX: "34000/50000", RedY: "16000/50000", GreenX: "13250/50000", GreenY: "34500/50000",
			BlueX: "7500/50000", BlueY: "3000/50000", WhiteX: "15635/50000", WhiteY: "16450/50000",
			MinLuminance: "50/10000", MaxLuminance: "10000000/10000"},
		{Type: "Content light level metadata", MaxContent: 1000, MaxAverage: 400},
	}
	p.FramesChecked = true
	return p
}
