package encode

import (
	"slices"
	"strings"
	"testing"
)

// shortSource is sourceProbe as a 100-second clip: a 400 MB file of that
// length has room for a 4K result.
func shortSource() Probe {
	p := sourceProbe()
	p.Streams = slices.Clone(p.Streams)
	p.Format.Duration, p.Streams[0].Duration = "100", "100"
	return p
}

// upscaled is the 4K result of shortSource as anime: HEVC Main10, the
// Japanese FLAC track unchanged and the English dub gone.
func upscaled() Probe {
	p := shortSource()
	p.Streams = slices.Delete(slices.Clone(p.Streams), 2, 3)
	p.Streams[0].Codec, p.Streams[0].Pixel = "hevc", "yuv420p10le"
	p.Streams[0].Width, p.Streams[0].Height = 3840, 2160
	p.Format.Tags = map[string]string{ProfileTag: Upscale}
	return p
}

// shortSource4K is upscaled with the English dub still in it.
func shortSource4K() Probe {
	p := shortSource()
	p.Streams = slices.Clone(p.Streams)
	p.Streams[0].Codec, p.Streams[0].Pixel = "hevc", "yuv420p10le"
	p.Streams[0].Width, p.Streams[0].Height = 3840, 2160
	p.Format.Tags = map[string]string{ProfileTag: Upscale}
	return p
}

func TestUpscaleSize(t *testing.T) {
	for _, tc := range []struct{ w, h, ow, oh int }{
		{1920, 1080, 3840, 2160},
		{1920, 1036, 3840, 2072},
		{1280, 720, 3840, 2160},
		{1440, 1080, 2880, 2160},
		{720, 480, 3240, 2160},
		{0, 1080, 0, 0},
	} {
		if w, h := UpscaleSize(tc.w, tc.h); w != tc.ow || h != tc.oh {
			t.Errorf("%dx%d: %dx%d, want %dx%d", tc.w, tc.h, w, h, tc.ow, tc.oh)
		}
	}
}

func TestUpscalable(t *testing.T) {
	v, _ := sourceProbe().Video()
	if !v.Upscalable() {
		t.Fatal("1080p SDR is upscalable")
	}
	hdr := v
	hdr.Transfer = "smpte2084"
	if hdr.Upscalable() || uhdStream().Upscalable() {
		t.Fatal("HDR and 4K are not upscalable")
	}
}

func uhdStream() Stream {
	v, _ := uhd(sourceProbe()).Video()
	return v
}

func TestUpscaleArgumentsKeepAudioAndUseLibplacebo(t *testing.T) {
	p := sourceProbe()
	p.Streams[0].Height = 1036
	args := strings.Join(UpscaleArguments(p, "anime-movies", "in.mkv", "out.mkv", "/work/job/anime4k-mode-a.glsl"), " ")
	for _, want := range []string{
		// The filter gets its Vulkan device from FFmpeg.
		"-init_hw_device vulkan=vk -filter_hw_device vk",
		"-filter:v:0 libplacebo=w=3840:h=2072:upscaler=ewa_lanczossharp:format=p010le:custom_shader_path=/work/job/anime4k-mode-a.glsl",
		"-c:v:0 hevc_nvenc", "-cq:v:0 26", "-metadata:g IGLO_PROFILE=upscale",
		// The Japanese FLAC track copied as it is, without the dub.
		"-map 0:1 -map 0:s?", "-c:a copy",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("missing %q in %s", want, args)
		}
	}
	for _, unwanted := range []string{"-hwaccel", "libopus", "scale_cuda", "-map 0:2"} {
		if strings.Contains(args, unwanted) {
			t.Errorf("unexpected %q in %s", unwanted, args)
		}
	}
	// Live action has no Anime4K shader and keeps every audio track.
	args = strings.Join(UpscaleArguments(p, "movies", "in.mkv", "out.mkv", ""), " ")
	if strings.Contains(args, "custom_shader_path") || !strings.Contains(args, "upscaler=ewa_lanczossharp") || !strings.Contains(args, "-map 0:1 -map 0:2") {
		t.Fatalf("live action: %s", args)
	}
	// A shrink of the same anime still turns FLAC into Opus and drops the dub.
	args = strings.Join(ArgumentsFor(p, "anime-movies", "high", "in.mkv", "out.mkv", NVENC), " ")
	if !strings.Contains(args, "libopus") || strings.Contains(args, "-map 0:2") || strings.Contains(args, ProfileTag) {
		t.Fatalf("shrink: %s", args)
	}
}

func TestVerifyUpscale(t *testing.T) {
	src := shortSource()
	if err := VerifyFor(src, upscaled(), "anime", Upscale); err != nil {
		t.Fatal(err)
	}
	untagged := upscaled()
	untagged.Format.Tags = nil
	if err := VerifyFor(src, untagged, "anime", Upscale); err != nil {
		t.Fatalf("older encoder result without the tag: %v", err)
	}
	// An anime result that kept the dub is wrong.
	if VerifyFor(src, shortSource4K(), "anime", Upscale) == nil {
		t.Fatal("verify passed a result with the dub")
	}
	// A shrink result of the same size is no upscale.
	same := upscaled()
	same.Streams[0].Width, same.Streams[0].Height = 1920, 1080
	if VerifyFor(src, same, "anime", Upscale) == nil {
		t.Fatal("a 1080p result passed as an upscale")
	}
	// Lossless audio must stay lossless.
	opus := upscaled()
	opus.Streams[1].Codec = "opus"
	if VerifyFor(src, opus, "anime", Upscale) == nil {
		t.Fatal("an Opus track passed for a FLAC one")
	}
	// The dub stays.
	dropped := upscaled()
	dropped.Streams = slices.Delete(dropped.Streams, 2, 3)
	if VerifyFor(src, dropped, "anime", Upscale) == nil {
		t.Fatal("a dropped dub passed")
	}
}

func TestCheckSizeFor(t *testing.T) {
	if CheckSizeFor(Upscale, 1000, 1500) != nil || CheckSizeFor(Upscale, 1000, 2000) != nil {
		t.Fatal("an upscale may grow up to twice the source")
	}
	if CheckSizeFor(Upscale, 1000, 2001) != ErrTooBig || CheckSizeFor(Upscale, 1000, 0) != ErrTooBig {
		t.Fatal("too big or empty upscale passed")
	}
	if CheckSizeFor("high", 1000, 950) != ErrNotSmaller {
		t.Fatal("a shrink must still be 10% smaller")
	}
}
