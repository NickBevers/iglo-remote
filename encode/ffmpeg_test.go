package encode

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func sourceProbe() Probe {
	p := Probe{}
	p.Format.Duration = "1440"
	p.Streams = []Stream{{Duration: "1440", Index: 0, Type: "video", Codec: "h264", Pixel: "yuv420p", Width: 1920, Height: 1080}, {Index: 1, Type: "audio", Codec: "flac", Channels: 2, Tags: map[string]string{"language": "jpn"}}, {Index: 2, Type: "audio", Codec: "aac", Channels: 6, Tags: map[string]string{"language": "eng"}}, {Index: 3, Type: "subtitle", Codec: "ass"}, {Index: 4, Type: "attachment", Codec: "ttf"}}
	return p
}
func resultProbe() Probe {
	p := sourceProbe()
	p.Streams = append(p.Streams[:2], p.Streams[3:]...)
	p.Streams[0].Codec = "hevc"
	p.Streams[0].Pixel = "yuv420p10le"
	p.Streams[1].Codec = "opus"
	return p
}

// uhd makes a probe 4K.
func uhd(p Probe) Probe {
	p.Streams[0].Width, p.Streams[0].Height = 3840, 2160
	return p
}

func TestArguments(t *testing.T) {
	for _, kind := range []string{"anime", "anime-movies", "movies", "series"} {
		for _, gpu := range []bool{false, true} {
			for _, profile := range []string{"standard", "high"} {
				p := sourceProbe()
				a := strings.Join(Arguments(p, kind, profile, "in.mkv", "out.mkv", gpu), " ")
				anime := kind == "anime" || kind == "anime-movies"
				if strings.Contains(a, "-map 0:2") == anime {
					t.Fatal(a)
				}
				if !strings.Contains(a, "-c:a:0 libopus -b:a:0 160k") {
					t.Fatal(a)
				}
				if strings.Contains(a, "-c:a:1 libopus") {
					t.Fatal("lossy audio not copied", a)
				}
				if gpu {
					q := "21"
					if profile == "high" {
						q = "17"
					}
					if !strings.Contains(a, "-c:v:0 hevc_qsv -profile:v:0 main10 -preset:v:0 veryslow -global_quality:v:0 "+q) {
						t.Fatal(a)
					}
				} else {
					q := "19"
					if profile == "high" {
						q = "17"
					}
					if !strings.Contains(a, "-c:v:0 libx265 -preset:v:0 slow -crf:v:0 "+q) || !strings.Contains(a, "yuv420p10le") {
						t.Fatal(a)
					}
				}
				for _, keep := range []string{"-map 0:s?", "-map 0:t?", "-map_metadata 0", "-map_chapters 0", "-c:s copy", "-c:t copy"} {
					if !strings.Contains(a, keep) {
						t.Fatal(a)
					}
				}
			}
		}
	}
}
func TestAudioRatesAndFallback(t *testing.T) {
	for _, tc := range []struct {
		channels int
		rate     string
	}{{2, "160k"}, {6, "384k"}, {8, "512k"}} {
		p := sourceProbe()
		p.Streams[1].Channels = tc.channels
		a := strings.Join(Arguments(p, "anime", "standard", "in", "out", false), " ")
		if !strings.Contains(a, "-b:a:0 "+tc.rate) {
			t.Fatal(a)
		}
		if strings.Contains(a, "-mapping_family:a:0 1") != (tc.channels > 2) {
			t.Fatal(a)
		}
	}
	for _, codec := range []string{"flac", "truehd", "pcm_s24le", "alac", "dts"} {
		s := Stream{Codec: codec, Profile: "DTS-HD MA"}
		if !Lossless(s) {
			t.Fatal(codec)
		}
	}
	if Lossless(Stream{Codec: "dts", Profile: "DTS"}) {
		t.Fatal("lossy DTS changed")
	}
	p := sourceProbe()
	p.Streams[1].Tags["language"] = "eng"
	if len(keptAudio(p, "anime")) != 2 {
		t.Fatal("no Japanese fallback dropped tracks")
	}
}
func TestEstimatesAndVerification(t *testing.T) {
	p := sourceProbe()
	standard := Estimate(p, "anime", "standard")
	if standard != 307800000 {
		t.Fatal(standard)
	}
	p.Streams[0].Width = 1280
	p.Streams[0].Height = 720
	if Estimate(p, "anime", "standard") >= standard {
		t.Fatal("no resolution scaling")
	}
	if Estimate(p, "anime", "high") <= Estimate(p, "anime", "standard") {
		t.Fatal("no profile scaling")
	}
	src, out := sourceProbe(), resultProbe()
	if err := Verify(src, out, "anime"); err != nil {
		t.Fatal(err)
	}
	out.Streams[0].Duration = "1442"
	if err := Verify(src, out, "anime"); err != nil {
		t.Fatal("video duration tolerance", err)
	}
	out.Streams[0].Duration = "1444"
	if err := Verify(src, out, "anime"); err == nil {
		t.Fatal("duration mismatch accepted")
	}
	if CheckSize(1000, 900) == nil || CheckSize(1000, 899) != nil {
		t.Fatal("90 percent gate")
	}
}

// An 8-bit source reaches hevc_qsv as 8-bit surfaces, which Main10 refuses.
func TestArgumentsConvertEightBitForQSV(t *testing.T) {
	eight := sourceProbe()
	ten := sourceProbe()
	ten.Streams[0].Pixel = "yuv420p10le"
	const convert = "-filter:v:0 vpp_qsv=format=p010 -c:v:0 hevc_qsv"
	if a := strings.Join(Arguments(eight, "anime", "high", "in", "out", true), " "); !strings.Contains(a, convert) {
		t.Fatalf("8-bit source not converted: %s", a)
	}
	if a := strings.Join(Arguments(ten, "anime", "high", "in", "out", true), " "); strings.Contains(a, "vpp_qsv") {
		t.Fatalf("10-bit source converted: %s", a)
	}
	if a := strings.Join(Arguments(eight, "anime", "high", "in", "out", false), " "); strings.Contains(a, "vpp_qsv") {
		t.Fatalf("CPU encode got a QSV filter: %s", a)
	}
}

// The tracks of a dual audio Death March episode, as ffprobe showed them on
// 2026-11-29.
func dualAudioProbe() Probe {
	return Probe{Streams: []Stream{
		{Index: 0, Type: "video", Codec: "hevc", Width: 1920, Height: 1080},
		{Index: 1, Type: "audio", Codec: "flac", Channels: 6, Tags: map[string]string{"language": "eng"}, Disposition: map[string]int{"default": 1}},
		{Index: 2, Type: "audio", Codec: "flac", Channels: 2, Tags: map[string]string{"language": "jpn"}, Disposition: map[string]int{"default": 1}},
		{Index: 3, Type: "subtitle", Codec: "ass", Tags: map[string]string{"language": "eng", "title": "Signs & Songs [Asakura]"}, Disposition: map[string]int{"default": 1, "forced": 1}},
		{Index: 4, Type: "subtitle", Codec: "ass", Tags: map[string]string{"language": "eng", "title": "Full Subtitles [Asakura]"}, Disposition: map[string]int{"default": 0, "forced": 0}},
	}}
}

func TestAnimeWithoutDubDefaultsToFullSubtitles(t *testing.T) {
	a := strings.Join(Arguments(dualAudioProbe(), "anime", "standard", "in.mkv", "out.mkv", false), " ")
	if !strings.Contains(a, "-disposition:s:0 0 ") || !strings.Contains(a, "-disposition:s:1 default ") {
		t.Fatal(a)
	}

	// Series keep the dub, so the signs track stays the default.
	a = strings.Join(Arguments(dualAudioProbe(), "series", "standard", "in.mkv", "out.mkv", false), " ")
	if !strings.Contains(a, "-disposition:s:0 default+forced ") || !strings.Contains(a, "-disposition:s:1 0 ") {
		t.Fatal(a)
	}

	// Anything else keeps the dispositions of the source.
	for name, change := range map[string]func(*Probe){
		"no japanese audio":            func(p *Probe) { p.Streams[2].Tags["language"] = "eng" },
		"full track is default":        func(p *Probe) { p.Streams[3].Disposition = map[string]int{}; p.Streams[4].Disposition["default"] = 1 },
		"no full track":                func(p *Probe) { p.Streams = p.Streams[:4] },
		"full track in other language": func(p *Probe) { p.Streams[4].Tags["language"] = "spa" },
	} {
		p := dualAudioProbe()
		change(&p)
		a := " " + strings.Join(Arguments(p, "anime", "standard", "in.mkv", "out.mkv", false), " ") + " "
		n := 0
		for _, s := range p.Streams {
			if s.Type != "subtitle" {
				continue
			}
			want := "0"
			switch {
			case s.Disposition["default"] != 0 && s.Disposition["forced"] != 0:
				want = "default+forced"
			case s.Disposition["default"] != 0:
				want = "default"
			}
			if arg := fmt.Sprintf(" -disposition:s:%d %s ", n, want); !strings.Contains(a, arg) {
				t.Errorf("%s: want%s in %s", name, arg, a)
			}
			n++
		}
	}
}

// hdr10 makes a probe HDR10 with the metadata FFprobe prints for a typical
// 1000-nit master.
func hdr10(p Probe) Probe {
	p.Streams[0].Transfer, p.Streams[0].Primaries, p.Streams[0].Space = "smpte2084", "bt2020", "bt2020nc"
	p.Streams[0].SideData = []SideData{
		{Type: masteringDisplay, RedX: "34000/50000", RedY: "16000/50000", GreenX: "13250/50000", GreenY: "34500/50000",
			BlueX: "7500/50000", BlueY: "3000/50000", WhiteX: "15635/50000", WhiteY: "16450/50000",
			MinLuminance: "50/10000", MaxLuminance: "10000000/10000"},
		{Type: contentLightLevel, MaxContent: 1000, MaxAverage: 400},
	}
	p.FramesChecked = true
	return p
}

func TestVerifyHDR(t *testing.T) {
	src := hdr10(sourceProbe())
	if err := Verify(src, hdr10(resultProbe()), "anime"); err != nil {
		t.Fatal(err)
	}
	// Other denominators for the same values pass, as hevc_qsv rescales them.
	out := hdr10(resultProbe())
	out.Streams[0].SideData[0].MaxLuminance = "1000/1"
	out.Streams[0].SideData[0].RedX = "17/25"
	if err := Verify(src, out, "anime"); err != nil {
		t.Fatal("rescaled metadata", err)
	}
	for name, change := range map[string]func(*Stream){
		"lost transfer":      func(s *Stream) { s.Transfer = "" },
		"lost primaries":     func(s *Stream) { s.Primaries = "bt709" },
		"lost matrix":        func(s *Stream) { s.Space = "" },
		"lost mastering":     func(s *Stream) { s.SideData = s.SideData[1:] },
		"lost light level":   func(s *Stream) { s.SideData = s.SideData[:1] },
		"changed luminance":  func(s *Stream) { s.SideData[0].MaxLuminance = "4000/1" },
		"changed white":      func(s *Stream) { s.SideData[0].WhiteX = "15700/50000" },
		"unreadable value":   func(s *Stream) { s.SideData[0].BlueY = "N/A" },
		"changed light":      func(s *Stream) { s.SideData[1].MaxContent = 400 },
		"changed frame avg.": func(s *Stream) { s.SideData[1].MaxAverage = 0 },
	} {
		out := hdr10(resultProbe())
		change(&out.Streams[0])
		if err := Verify(src, out, "anime"); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	// HLG has no static metadata. Only the colour description must stay.
	hlg := sourceProbe()
	hlg.Streams[0].Transfer, hlg.Streams[0].Primaries, hlg.Streams[0].Space = "arib-std-b67", "bt2020", "bt2020nc"
	result := resultProbe()
	result.Streams[0].Transfer, result.Streams[0].Primaries, result.Streams[0].Space = "arib-std-b67", "bt2020", "bt2020nc"
	if err := Verify(hlg, result, "anime"); err != nil {
		t.Fatal("HLG", err)
	}
	result.Streams[0].Transfer = "bt709"
	if err := Verify(hlg, result, "anime"); err == nil {
		t.Fatal("HLG turned SDR accepted")
	}
	// Without the choice to drop it, Dolby Vision never passes.
	dv := hdr10(sourceProbe())
	dv.Streams[0].SideData = append(dv.Streams[0].SideData, SideData{Type: "DOVI configuration record"})
	if err := Verify(dv, hdr10(resultProbe()), "anime"); err == nil {
		t.Fatal("Dolby Vision accepted")
	}
	// HDR10+ never passes, and neither does PQ whose frames were not checked.
	plus := hdr10(sourceProbe())
	plus.HDR10Plus = true
	unchecked := hdr10(sourceProbe())
	unchecked.FramesChecked = false
	for _, src := range []Probe{plus, unchecked} {
		if err := Verify(src, hdr10(resultProbe()), "anime"); err == nil || err.Error() != "HDR10+ is not supported" {
			t.Fatalf("HDR10+ check: %v", err)
		}
	}
	// SDR sources keep the old checks only.
	if err := Verify(sourceProbe(), resultProbe(), "anime"); err != nil {
		t.Fatal("SDR", err)
	}
}

// Frame output trimmed from FFprobe 9.0.1 on a synthetic x265 HDR10 clip,
// with the HDR10+ entry name from Jellyfin FFmpeg v7.1.4-3.
func TestParseFrames(t *testing.T) {
	hdr10Frames := `{"frames": [{"side_data_list": [{"side_data_type": "H.26[45] User Data Unregistered SEI message"}, {"side_data_type": "Mastering display metadata", "red_x": "34000/50000"}, {"side_data_type": "Content light level metadata", "max_content": 1000, "max_average": 400}]}, {"side_data_list": [{"side_data_type": "Content light level metadata", "max_content": 1}]}]}`
	found, static, err := ParseFrames([]byte(hdr10Frames))
	if found || err != nil || len(static) != 2 || static[0].RedX != "34000/50000" || static[1].MaxContent != 1000 || static[1].MaxAverage != 400 {
		t.Fatalf("HDR10: %v, %+v, %v", found, static, err)
	}
	plusFrames := `{"frames": [{"side_data_list": [{"side_data_type": "Mastering display metadata"}]}, {"side_data_list": [{"side_data_type": "HDR Dynamic Metadata SMPTE2094-40 (HDR10+)", "application version": 1}]}]}`
	if found, _, err := ParseFrames([]byte(plusFrames)); !found || err != nil {
		t.Fatalf("HDR10+: %v, %v", found, err)
	}
	for _, bad := range []string{`{"frames": []}`, `not JSON`} {
		if _, _, err := ParseFrames([]byte(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestNVENCArguments(t *testing.T) {
	p := uhd(sourceProbe())
	p.Streams[0].Codec, p.Streams[0].Pixel = "hevc", "yuv420p10le"
	nvenc := strings.Join(ArgumentsFor(p, "series", "high", "in.mkv", "out.mkv", NVENC), " ")
	for _, want := range []string{"-hwaccel cuda -hwaccel_output_format cuda", "-c:v:0 hevc_nvenc", "-profile:v:0 main10", "-preset:v:0 p7", "-rc:v:0 vbr -cq:v:0 26 -b:v:0 0", "-multipass:v:0 fullres"} {
		if !strings.Contains(nvenc, want) {
			t.Errorf("missing %q in %s", want, nvenc)
		}
	}
	for _, unwanted := range []string{"aq", "scale_cuda", "qsv", "libx265"} {
		if strings.Contains(nvenc, unwanted) {
			t.Errorf("has %q in %s", unwanted, nvenc)
		}
	}
	if a := strings.Join(ArgumentsFor(p, "series", "standard", "in.mkv", "out.mkv", NVENC), " "); !strings.Contains(a, "-cq:v:0 28") {
		t.Errorf("standard profile: %s", a)
	}
	// An 8-bit source becomes P010 on the GPU first.
	eight := uhd(sourceProbe())
	if a := strings.Join(ArgumentsFor(eight, "series", "high", "in.mkv", "out.mkv", NVENC), " "); !strings.Contains(a, "-filter:v:0 scale_cuda=format=p010le") {
		t.Errorf("8-bit source: %s", a)
	}
	// Streams, metadata and audio match the local encoders, so the worker
	// verifies the result the same way.
	maps := func(args []string) []string {
		out := []string{}
		for i, a := range args {
			if (a == "-map" || strings.HasPrefix(a, "-disposition") || strings.HasPrefix(a, "-metadata") || a == "-map_metadata" || a == "-map_chapters") && i+1 < len(args) {
				out = append(out, a+" "+args[i+1])
			}
		}
		return out
	}
	for _, kind := range []string{"anime", "series"} {
		if !slices.Equal(maps(ArgumentsFor(p, kind, "high", "in", "out", NVENC)), maps(ArgumentsFor(p, kind, "high", "in", "out", QSV))) {
			t.Errorf("%s: NVENC maps streams differently from QSV", kind)
		}
	}
}

// dv81 is a Dolby Vision profile 8.1 source: an HDR10 picture with Dolby
// Vision and HDR10+ data, like the Suzume remux.
func dv81() Probe {
	p := hdr10(sourceProbe())
	p.Streams[0].SideData = append(p.Streams[0].SideData, SideData{Type: doviRecord, DVProfile: 8, DVCompat: 1})
	p.HDR10Plus = true
	return p
}

func TestDropDynamicHDR(t *testing.T) {
	src, out := dv81(), hdr10(resultProbe())
	if got := src.DynamicHDR(); got != "Dolby Vision and HDR10+" || !src.CanDropDynamicHDR() {
		t.Fatalf("profile 8.1: %q %v", got, src.CanDropDynamicHDR())
	}
	if err := VerifyJob(src, out, "anime", Ultra, true); err != nil {
		t.Fatal("chosen drop refused:", err)
	}
	if err := VerifyJob(src, out, "anime", Ultra, false); err == nil || err.Error() != "Dolby Vision is not supported" {
		t.Fatalf("drop without the choice: %v", err)
	}
	plus := hdr10(sourceProbe())
	plus.HDR10Plus = true
	if err := VerifyJob(plus, out, "anime", High, true); err != nil {
		t.Fatal("HDR10+ drop refused:", err)
	}
	// Profiles without an HDR10 base layer never pass, and neither does an
	// unchecked PQ source.
	for name, change := range map[string]func(*Probe){
		"profile 5":       func(p *Probe) { p.Streams[0].SideData[2].DVProfile, p.Streams[0].SideData[2].DVCompat = 5, 0 },
		"profile 7":       func(p *Probe) { p.Streams[0].SideData[2].DVProfile, p.Streams[0].SideData[2].DVCompat = 7, 6 },
		"enhancement":     func(p *Probe) { p.Streams[0].SideData[2].DVEnhance = 1 },
		"profile 8.4 HLG": func(p *Probe) { p.Streams[0].SideData[2].DVCompat = 4 },
		"frames unknown":  func(p *Probe) { p.FramesChecked = false },
	} {
		p := dv81()
		change(&p)
		if p.CanDropDynamicHDR() {
			t.Fatalf("%s: may drop", name)
		}
		if err := VerifyJob(p, out, "anime", High, true); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	// The result must be plain HDR10.
	for name, change := range map[string]func(*Probe){
		"kept Dolby Vision": func(p *Probe) {
			p.Streams[0].SideData = append(p.Streams[0].SideData, SideData{Type: doviRecord, DVProfile: 8, DVCompat: 1})
		},
		"kept HDR10+":      func(p *Probe) { p.HDR10Plus = true },
		"frames unchecked": func(p *Probe) { p.FramesChecked = false },
		"lost mastering":   func(p *Probe) { p.Streams[0].SideData = p.Streams[0].SideData[1:] },
	} {
		o := hdr10(resultProbe())
		change(&o)
		if err := VerifyJob(dv81(), o, "anime", High, true); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if hdr10(sourceProbe()).DynamicHDR() != "" || hdr10(sourceProbe()).CanDropDynamicHDR() {
		t.Fatal("plain HDR10 has no dynamic layer")
	}
}

func TestUltraProfile(t *testing.T) {
	if !ValidProfile(Ultra) || !RemoteOnly(Ultra) || !RemoteOnly(Upscale) || RemoteOnly(High) {
		t.Fatal("Ultra profile rules")
	}
	p := uhd(sourceProbe())
	if a := strings.Join(ArgumentsFor(p, "anime", Ultra, "in.mkv", "out.mkv", NVENC), " "); !strings.Contains(a, "-cq:v:0 24") {
		t.Fatal(a)
	}
	if u, h := Estimate(p, "anime", Ultra), Estimate(p, "anime", High); u <= h {
		t.Fatalf("Ultra estimate %d not above High %d", u, h)
	}
}
