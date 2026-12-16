package encode

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// toOpus is true for audio that a result of profile turns into Opus: lossless
// tracks of a shrink. An upscale keeps lossless audio as it is.
func toOpus(s Stream, profile string) bool { return profile != Upscale && Lossless(s) }

// keptAudio is the audio a result keeps, for every profile. Anime keeps only
// its Japanese tracks when it has any, so the dubs go. An upscale copies the
// kept tracks unchanged, lossless ones too.
func keptAudio(p Probe, kind string) []Stream {
	all, jpn := []Stream{}, []Stream{}
	for _, s := range p.Streams {
		if s.Type == "audio" {
			all = append(all, s)
			if s.Tags["language"] == "jpn" {
				jpn = append(jpn, s)
			}
		}
	}
	if AnimeKind(kind) && len(jpn) > 0 {
		return jpn
	}
	return all
}

// partialSubtitle reports a track with only signs and songs. Dual audio
// releases flag it default and forced for the dub, like Death March by
// YURASUKA, checked 2026-11-29.
func partialSubtitle(s Stream) bool {
	title := strings.ToLower(s.Tags["title"])
	if strings.Contains(title, "full") || strings.Contains(title, "dialog") {
		return false
	}
	return s.Disposition["forced"] != 0 || strings.Contains(title, "sign") || strings.Contains(title, "song")
}

// subtitleDispositions moves the default from a signs and songs track to the
// full track in its language, when an anime keeps only Japanese audio. With
// the dub gone, the signs track alone leaves the dialogue untranslated. The
// result holds the new dispositions by stream index.
func subtitleDispositions(p Probe, kind string, audio []Stream) map[int]map[string]int {
	if !AnimeKind(kind) || len(audio) == 0 {
		return nil
	}
	for _, s := range audio {
		if s.Tags["language"] != "jpn" {
			return nil
		}
	}
	subs := []Stream{}
	for _, s := range p.Streams {
		if s.Type == "subtitle" {
			subs = append(subs, s)
		}
	}
	i := slices.IndexFunc(subs, func(s Stream) bool { return s.Disposition["default"] != 0 })
	if i < 0 || !partialSubtitle(subs[i]) {
		return nil
	}
	partial := subs[i]
	j := slices.IndexFunc(subs, func(s Stream) bool {
		return !partialSubtitle(s) && s.Tags["language"] == partial.Tags["language"]
	})
	if j < 0 {
		return nil
	}
	full := subs[j]
	cleared := maps.Clone(partial.Disposition)
	cleared["default"], cleared["forced"] = 0, 0
	chosen := maps.Clone(full.Disposition)
	if chosen == nil {
		chosen = map[string]int{}
	}
	chosen["default"] = 1
	return map[int]map[string]int{partial.Index: cleared, full.Index: chosen}
}
func Lossless(s Stream) bool {
	return s.Codec == "flac" || s.Codec == "truehd" || s.Codec == "alac" || strings.HasPrefix(s.Codec, "pcm_") || (s.Codec == "dts" && (strings.Contains(strings.ToUpper(s.Profile), "MA") || strings.Contains(strings.ToUpper(s.Profile), "MASTER")))
}
func opusRate(ch int) int64 {
	if ch > 6 {
		return 512000
	}
	if ch > 2 {
		return 384000
	}
	return 160000
}
func Estimate(p Probe, kind, profile string) int64 {
	v, err := p.Video()
	if err != nil {
		return 0
	}
	rate := 1550000.0
	switch profile {
	case High, Upscale:
		rate = 2100000
	case Ultra:
		// cq24 was 25 to 30% bigger than cq26 on 4K HDR samples of Suzume.
		rate = 2700000
	}
	width, height := v.Width, v.Height
	if profile == Upscale {
		width, height = UpscaleSize(width, height)
	}
	rate *= float64(width) * float64(height) / (1920 * 1080)
	for _, a := range keptAudio(p, kind) {
		if toOpus(a, profile) {
			rate += float64(opusRate(a.Channels))
		} else {
			b, _ := strconv.ParseFloat(a.BitRate, 64)
			if b <= 0 {
				for _, key := range []string{"BPS", "BPS-eng"} {
					if value, e := strconv.ParseFloat(a.Tags[key], 64); e == nil && value > 0 {
						b = value
						break
					}
				}
			}
			if b <= 0 {
				b = float64(opusRate(a.Channels))
			}
			rate += b
		}
	}
	return int64(p.Duration() * rate / 8)
}

// Jellyfin FFmpeg 7 QSV settings were measured on the owner's UHD 770,
// checked 2026-11-08. Debian's QSV runtime is not a substitute. Metadata and
// dispositions are mapped explicitly so removing an audio stream keeps them.
// Anime without its dub gets the full subtitles as default, not signs only.
func Arguments(p Probe, kind, profile, input, output string, gpu bool) []string {
	if gpu {
		return ArgumentsFor(p, kind, profile, input, output, QSV)
	}
	return ArgumentsFor(p, kind, profile, input, output, CPU)
}

// VideoEncoder picks the video encoder. Streams, metadata and audio are the
// same for all of them, so verification treats their results alike.
type VideoEncoder int

const (
	CPU VideoEncoder = iota
	QSV
	// NVENC is the remote encoder's NVIDIA GPU, like the home PC's RTX 4070.
	NVENC
)

// ArgumentsFor builds the FFmpeg arguments for one encoder.
func ArgumentsFor(p Probe, kind, profile, input, output string, encoder VideoEncoder) []string {
	return argumentsFor(p, kind, profile, input, output, encoder, "")
}

// UpscaleArguments builds the arguments of an Upscale job for the paired
// NVIDIA encoder. shader is the Anime4K file for anime; other kinds use
// libplacebo's own upscaler.
func UpscaleArguments(p Probe, kind, input, output, shader string) []string {
	return argumentsFor(p, kind, Upscale, input, output, NVENC, shader)
}

// AnimeKind is true for the library folders that hold anime.
func AnimeKind(kind string) bool { return kind == "anime" || kind == "anime-movies" }

// upscaleFilter scales the video to 4K with libplacebo on Vulkan. It takes
// the decoded frames and returns 10-bit frames for hevc_nvenc. Color options
// default to the source's. Options checked in vf_libplacebo.c of
// jellyfin-ffmpeg v7.1.4-3 on 8 December 2026.
func upscaleFilter(video Stream, shader string) string {
	w, h := UpscaleSize(video.Width, video.Height)
	f := fmt.Sprintf("libplacebo=w=%d:h=%d:upscaler=ewa_lanczossharp:format=p010le", w, h)
	if shader != "" {
		// iglo-encoder writes the shader to a path without characters that
		// filter graph parsing treats as special.
		f += ":custom_shader_path=" + shader
	}
	return f
}

func argumentsFor(p Probe, kind, profile, input, output string, encoder VideoEncoder, shader string) []string {
	a := []string{"-nostdin", "-v", "error", "-n", "-progress", "pipe:1"}
	switch {
	case encoder == QSV:
		a = append(a, "-init_hw_device", "vaapi=va:/dev/dri/renderD128", "-init_hw_device", "qsv=qs@va", "-filter_hw_device", "qs", "-hwaccel", "qsv", "-hwaccel_output_format", "qsv")
	case encoder == NVENC && profile == Upscale:
		// The libplacebo of jellyfin-ffmpeg v7.1.4-3 is not linked against
		// the Vulkan loader, so it can't make a device of its own: "No
		// vkGetInstanceProcAddr function provided". FFmpeg makes the device
		// and hands it to the filter. Tried on an RTX 4070, 8 December 2026.
		a = append(a, "-init_hw_device", "vulkan=vk", "-filter_hw_device", "vk")
	case encoder == NVENC:
		// An upscale decodes on the CPU, because libplacebo takes system
		// frames and has no CUDA import.
		a = append(a, "-hwaccel", "cuda", "-hwaccel_output_format", "cuda")
	}
	video, _ := p.Video()
	a = append(a, "-protocol_whitelist", "file,pipe", "-format_whitelist", "matroska,webm", "-i", input, "-map", fmt.Sprintf("0:%d", video.Index))
	covers := coverStreams(p)
	for _, cover := range covers {
		a = append(a, "-map", fmt.Sprintf("0:%d", cover.Index))
	}
	audio := keptAudio(p, kind)
	for _, s := range audio {
		a = append(a, "-map", fmt.Sprintf("0:%d", s.Index))
	}
	a = append(a, "-map", "0:s?", "-map", "0:t?", "-map_metadata", "0", "-map_chapters", "0", "-c:v", "copy", "-c:a", "copy", "-c:s", "copy", "-c:t", "copy")
	// Jellyfin FFmpeg v7.1.4-3, checked 2026-12-12. matroskaenc.c writes
	// global metadata as tags. FFprobe reports it under format.tags.
	if profile == Upscale {
		a = append(a, "-metadata:g", ProfileTag+"="+Upscale)
	}
	switch encoder {
	case NVENC:
		// Settings from 4K HLG samples of Blue Planet III on an RTX 4070,
		// 2 December 2026: without spatial or temporal AQ, cq26 was about
		// 10 to 25% smaller than QSV High at the same VMAF and looked as
		// good as the original on the TV. AQ moved bits to flat areas and
		// lost detail in particles. Options checked in the FFmpeg n7.1
		// source of nvenc_hevc.c and vf_scale_cuda.c on 3 December 2026.
		q := "28"
		switch profile {
		case High, Upscale:
			q = "26"
		case Ultra:
			// 4K HDR samples of Suzume, 16 December 2026: VMAF 4K 98.7 to
			// 99.7 at cq24, against 98.1 to 99.4 at cq26.
			q = "24"
		}
		if profile == Upscale {
			a = append(a, "-filter:v:0", upscaleFilter(video, shader))
		} else if video.Depth() < 10 {
			// Main10 needs 10-bit frames, like QSV: convert on the GPU.
			a = append(a, "-filter:v:0", "scale_cuda=format=p010le")
		}
		a = append(a, "-c:v:0", "hevc_nvenc", "-profile:v:0", "main10", "-preset:v:0", "p7", "-tune:v:0", "hq", "-rc:v:0", "vbr", "-cq:v:0", q, "-b:v:0", "0",
			"-multipass:v:0", "fullres", "-rc-lookahead:v:0", "32", "-bf:v:0", "3", "-b_ref_mode:v:0", "middle")
	case QSV:
		q := "21"
		if profile == High || profile == Ultra {
			// Ultra never runs here. Should it, it gets High's quality.
			q = "17"
		}
		if video.Depth() < 10 {
			// QSV decodes an 8-bit source to 8-bit surfaces, and hevc_qsv
			// refuses Main10 for those: "Current profile is unsupported",
			// exit status 218. Convert to P010 on the GPU first. Jellyfin
			// FFmpeg 7.1.4-3 on the UHD 770, checked 2026-11-20.
			a = append(a, "-filter:v:0", "vpp_qsv=format=p010")
		}
		a = append(a, "-c:v:0", "hevc_qsv", "-profile:v:0", "main10", "-preset:v:0", "veryslow", "-global_quality:v:0", q)
	default:
		q := "19"
		if profile == High || profile == Ultra {
			q = "17"
		}
		a = append(a, "-c:v:0", "libx265", "-preset:v:0", "slow", "-crf:v:0", q, "-pix_fmt:v:0", "yuv420p10le", "-x265-params:v:0", "aq-mode=3:no-sao=1:pools=2:frame-threads=2")
	}
	groups := map[string]int{}
	selected := []Stream{}
	v, _ := p.Video()
	selected = append(selected, v)
	selected = append(selected, covers...)
	selected = append(selected, audio...)
	for _, typ := range []string{"subtitle", "attachment"} {
		for _, s := range p.Streams {
			if s.Type == typ {
				selected = append(selected, s)
			}
		}
	}
	specs := map[string]string{"video": "v", "audio": "a", "subtitle": "s", "attachment": "t"}
	subtitles := subtitleDispositions(p, kind, audio)
	for _, s := range selected {
		spec := fmt.Sprintf("%s:%d", specs[s.Type], groups[s.Type])
		groups[s.Type]++
		dispositions := s.Disposition
		if d, ok := subtitles[s.Index]; ok && s.Type == "subtitle" {
			dispositions = d
		}
		names := []string{}
		for name, on := range dispositions {
			if on != 0 {
				names = append(names, name)
			}
		}
		// Sort map keys for stable command arguments and tests.
		slices.Sort(names)
		disposition := "0"
		if len(names) > 0 {
			disposition = strings.Join(names, "+")
		}
		a = append(a, "-disposition:"+spec, disposition)
		if (s.Type == "video" && s.Disposition["attached_pic"] == 0) || (s.Type == "audio" && toOpus(s, profile)) {
			for _, tag := range statisticsTags(s.Tags) {
				a = append(a, "-metadata:s:"+spec, tag+"=")
			}
		}
		if s.Type == "audio" && toOpus(s, profile) {
			a = append(a, "-c:"+spec, "libopus", "-b:"+spec, strconv.FormatInt(opusRate(s.Channels)/1000, 10)+"k")
			if s.Channels > 2 {
				a = append(a, "-mapping_family:"+spec, "1")
			}
		}
	}
	return append(a, output)
}
func statisticsTags(tags map[string]string) []string {
	out := []string{}
	for tag := range tags {
		upper := strings.ToUpper(tag)
		if strings.HasPrefix(upper, "_STATISTICS_") {
			out = append(out, tag)
			continue
		}
		for _, base := range []string{"BPS", "NUMBER_OF_BYTES", "NUMBER_OF_FRAMES", "DURATION"} {
			if upper == base || strings.HasPrefix(upper, base+"-") {
				out = append(out, tag)
				break
			}
		}
	}
	slices.Sort(out)
	return out
}
