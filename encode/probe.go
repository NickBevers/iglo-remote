package encode

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
)

type Stream struct {
	Duration    string            `json:"duration"`
	Index       int               `json:"index"`
	Type        string            `json:"codec_type"`
	Codec       string            `json:"codec_name"`
	Profile     string            `json:"profile"`
	Width       int               `json:"width"`
	Height      int               `json:"height"`
	Pixel       string            `json:"pix_fmt"`
	Bits        string            `json:"bits_per_raw_sample"`
	Transfer    string            `json:"color_transfer"`
	Primaries   string            `json:"color_primaries"`
	Space       string            `json:"color_space"`
	Channels    int               `json:"channels"`
	BitRate     string            `json:"bit_rate"`
	AvgRate     string            `json:"avg_frame_rate"`
	BaseRate    string            `json:"r_frame_rate"`
	Tags        map[string]string `json:"tags"`
	Disposition map[string]int    `json:"disposition"`
	SideData    []SideData        `json:"side_data_list"`
}

// SideData is one entry of FFprobe's stream side data. Mastering display
// values are rationals like "34000/50000"; light levels are integers. Names
// from fftools/ffprobe.c print_pkt_side_data and libavcodec/packet.c in
// Jellyfin FFmpeg v7.1.4-3, checked 2026-12-02.
type SideData struct {
	Type         string `json:"side_data_type"`
	RedX         string `json:"red_x,omitempty"`
	RedY         string `json:"red_y,omitempty"`
	GreenX       string `json:"green_x,omitempty"`
	GreenY       string `json:"green_y,omitempty"`
	BlueX        string `json:"blue_x,omitempty"`
	BlueY        string `json:"blue_y,omitempty"`
	WhiteX       string `json:"white_point_x,omitempty"`
	WhiteY       string `json:"white_point_y,omitempty"`
	MinLuminance string `json:"min_luminance,omitempty"`
	MaxLuminance string `json:"max_luminance,omitempty"`
	MaxContent   int    `json:"max_content,omitempty"`
	MaxAverage   int    `json:"max_average,omitempty"`
	// The Dolby Vision configuration record (FFprobe of Jellyfin FFmpeg
	// v7.1.4-3, checked on a profile 8.1 remux on 16 December 2026).
	DVProfile int `json:"dv_profile,omitempty"`
	DVCompat  int `json:"dv_bl_signal_compatibility_id,omitempty"`
	DVEnhance int `json:"el_present_flag,omitempty"`
}

const (
	masteringDisplay  = "Mastering display metadata"
	contentLightLevel = "Content light level metadata"
	doviRecord        = "DOVI configuration record"
)

type Probe struct {
	Streams  []Stream          `json:"streams"`
	Chapters []json.RawMessage `json:"chapters"`
	Format   struct {
		Duration string            `json:"duration"`
		Tags     map[string]string `json:"tags,omitempty"`
	} `json:"format"`
	// FramesChecked says the first frames of a PQ source were decoded to look
	// for HDR10+, which FFprobe only shows per frame. Iglo-OS sets both
	// fields; FFprobe's own output has no such keys.
	FramesChecked bool `json:"iglo_frames_checked,omitempty"`
	HDR10Plus     bool `json:"iglo_hdr10_plus,omitempty"`
}

func (p Probe) HasUpscaleTag() bool {
	for key, value := range p.Format.Tags {
		if strings.EqualFold(key, ProfileTag) && value == Upscale {
			return true
		}
	}
	return false
}

const hdr10Plus = "HDR Dynamic Metadata SMPTE2094-40 (HDR10+)"

// NeedsFrameCheck is true for PQ video whose frames were not checked yet.
// Dolby Vision without an HDR10 base layer is skipped anyway.
// NeedsDVProfile is true for a probe whose Dolby Vision record carries no
// profile. Probes cached before the profile was read look like this, and
// without it a profile 8.1 file can't be told apart from the others.
func (p Probe) NeedsDVProfile() bool {
	v, err := p.Video()
	if err != nil {
		return false
	}
	d, ok := v.sideData(doviRecord)
	return ok && d.DVProfile == 0
}

func (p Probe) NeedsFrameCheck() bool {
	v, err := p.Video()
	return err == nil && v.Transfer == "smpte2084" && (!v.DolbyVision() || v.DolbyVisionHDR10()) && !p.FramesChecked
}

// DynamicHDR names the dynamic HDR layers that a re-encode drops: "Dolby
// Vision", "HDR10+", both, or "" for none.
func (p Probe) DynamicHDR() string {
	v, err := p.Video()
	if err != nil {
		return ""
	}
	var parts []string
	if v.DolbyVision() {
		parts = append(parts, "Dolby Vision")
	}
	if p.HDR10Plus {
		parts = append(parts, "HDR10+")
	}
	return strings.Join(parts, " and ")
}

// CanDropDynamicHDR is true when the dynamic HDR layers may go on request,
// because an HDR10 picture stays: HDR10+, and Dolby Vision profile 8.1,
// whose base layer is HDR10. Other Dolby Vision files have no such picture.
func (p Probe) CanDropDynamicHDR() bool {
	v, err := p.Video()
	if err != nil || p.DynamicHDR() == "" || v.Transfer != "smpte2084" || p.NeedsFrameCheck() {
		return false
	}
	return !v.DolbyVision() || v.DolbyVisionHDR10()
}

func (p Probe) Duration() float64 {
	if d := p.VideoDuration(); d > 0 {
		return d
	}
	d, _ := strconv.ParseFloat(p.Format.Duration, 64)
	return d
}
func (p Probe) VideoDuration() float64 {
	v, err := p.Video()
	if err != nil {
		return 0
	}
	if d, err := strconv.ParseFloat(v.Duration, 64); err == nil && validDuration(d) {
		return d
	}
	for key, value := range v.Tags {
		if strings.EqualFold(key, "DURATION") || strings.EqualFold(key, "DURATION-eng") {
			parts := strings.Split(value, ":")
			if len(parts) != 3 {
				continue
			}
			hours, e1 := strconv.ParseFloat(parts[0], 64)
			minutes, e2 := strconv.ParseFloat(parts[1], 64)
			seconds, e3 := strconv.ParseFloat(parts[2], 64)
			if e1 == nil && e2 == nil && e3 == nil {
				d := hours*3600 + minutes*60 + seconds
				if validDuration(d) {
					return d
				}
			}
		}
	}
	return 0
}

// FrameRate is the primary video's average frame rate, or its base rate when
// FFprobe has no average. It is 0 when neither is known.
func (p Probe) FrameRate() float64 {
	v, err := p.Video()
	if err != nil {
		return 0
	}
	for _, rate := range []string{v.AvgRate, v.BaseRate} {
		num, den, ok := strings.Cut(rate, "/")
		if !ok {
			continue
		}
		n, e1 := strconv.ParseFloat(num, 64)
		d, e2 := strconv.ParseFloat(den, 64)
		if e1 == nil && e2 == nil && n > 0 && d > 0 {
			return n / d
		}
	}
	return 0
}

func validDuration(d float64) bool { return d > 0 && !math.IsNaN(d) && !math.IsInf(d, 0) }
func (p Probe) UnsupportedReason() string {
	videos := 0
	for _, s := range p.Streams {
		switch s.Type {
		case "video":
			if s.Disposition["attached_pic"] == 0 {
				videos++
			}
		case "data":
			return "data streams are not supported"
		case "audio", "subtitle", "attachment":
		default:
			return "unsupported stream type"
		}
	}
	if videos != 1 {
		return "use exactly one primary video stream"
	}
	if !validDuration(p.VideoDuration()) {
		return "video stream duration is unavailable"
	}
	return ""
}
func coverStreams(p Probe) []Stream {
	covers := []Stream{}
	for _, s := range p.Streams {
		if s.Type == "video" && s.Disposition["attached_pic"] != 0 {
			covers = append(covers, s)
		}
	}
	return covers
}
func (p Probe) Video() (Stream, error) {
	for _, s := range p.Streams {
		if s.Type == "video" && s.Disposition["attached_pic"] == 0 {
			return s, nil
		}
	}
	return Stream{}, errors.New("no video stream")
}

// HDR is true for PQ (HDR10, HDR10+), HLG and Dolby Vision video.
func (s Stream) HDR() bool {
	return s.Transfer == "smpte2084" || s.Transfer == "arib-std-b67" || s.DolbyVision()
}

// UHD is true for video wider than 1920 or taller than 1080 pixels. It goes
// to the paired remote encoder, and is skipped without one: on 4K HLG
// samples, Shrink's QSV settings looked worse on the TV than NVENC on the
// home PC, and an original is gone once replaced (2 December 2026).
func (s Stream) UHD() bool {
	return s.Width > 1920 || s.Height > 1080
}

// Upscalable is true for SDR video of at most 1920x1080, which the paired
// encoder can upscale to 4K. HDR sources are left alone: libplacebo would
// have to keep their metadata through the upscale, which is untested.
func (s Stream) Upscalable() bool {
	return s.Width > 0 && s.Height > 0 && !s.UHD() && !s.HDR()
}

// UpscaleSize is the 4K frame size for a source: the largest size that keeps
// its aspect ratio within 3840x2160, rounded to even numbers for HEVC.
// 1920x1036 becomes 3840x2072.
func UpscaleSize(width, height int) (int, int) {
	if width <= 0 || height <= 0 {
		return 0, 0
	}
	f := min(3840/float64(width), 2160/float64(height))
	even := func(v float64) int { return int(math.Round(v/2)) * 2 }
	return min(even(float64(width)*f), 3840), min(even(float64(height)*f), 2160)
}

// DolbyVision files are skipped unless the user lets the layer go:
// re-encoding drops it, and the Pi 4 can't play Dolby Vision without an HDR
// fallback.
func (s Stream) DolbyVision() bool {
	for _, d := range s.SideData {
		v := strings.ToLower(d.Type)
		if strings.Contains(v, "dovi") || strings.Contains(v, "dolby vision") {
			return true
		}
	}
	return false
}

// DolbyVisionHDR10 is true for Dolby Vision profile 8.1: one layer, whose
// base is a full HDR10 picture. Players without Dolby Vision show that
// picture, so dropping the Dolby Vision data keeps what they show.
func (s Stream) DolbyVisionHDR10() bool {
	d, ok := s.sideData(doviRecord)
	return ok && d.DVProfile == 8 && d.DVCompat == 1 && d.DVEnhance == 0 && s.Transfer == "smpte2084"
}

func (s Stream) sideData(kind string) (SideData, bool) {
	for _, d := range s.SideData {
		if d.Type == kind {
			return d, true
		}
	}
	return SideData{}, false
}

// rational reads FFprobe's "num/den" form. ok is false for anything else.
func rational(v string) (float64, bool) {
	num, den, found := strings.Cut(v, "/")
	n, e1 := strconv.ParseFloat(num, 64)
	d, e2 := strconv.ParseFloat(den, 64)
	if !found || e1 != nil || e2 != nil || d == 0 {
		return 0, false
	}
	return n / d, true
}

// verifyHDR checks that an HDR10 or HLG result kept its colour description
// and static HDR metadata. Both encoders take the metadata from the decoded
// frames and the Matroska muxer writes it from the encoder (libavcodec
// decode.c ff_decode_frame_props, encode.c, libx265.c handle_side_data,
// qsvenc_hevc.c qsv_hevc_set_encode_ctrl, matroskaenc.c; Jellyfin FFmpeg
// v7.1.4-3, checked 2026-12-02). HDR10+ and Dolby Vision are skipped before
// this. hevc_qsv rounds chromaticity to 1/50000 and luminance to
// 1/10000 cd/m², so values compare within those steps.
func verifyHDR(src, out Stream) error {
	if src.Transfer != "smpte2084" && src.Transfer != "arib-std-b67" {
		return nil
	}
	if out.Transfer != src.Transfer || out.Primaries != src.Primaries || out.Space != src.Space {
		return errors.New("HDR colour verification failed")
	}
	if want, ok := src.sideData(masteringDisplay); ok {
		got, found := out.sideData(masteringDisplay)
		if !found {
			return errors.New("HDR mastering display verification failed")
		}
		pairs := [][3]string{
			{want.RedX, got.RedX, "c"}, {want.RedY, got.RedY, "c"}, {want.GreenX, got.GreenX, "c"}, {want.GreenY, got.GreenY, "c"},
			{want.BlueX, got.BlueX, "c"}, {want.BlueY, got.BlueY, "c"}, {want.WhiteX, got.WhiteX, "c"}, {want.WhiteY, got.WhiteY, "c"},
			{want.MinLuminance, got.MinLuminance, "l"}, {want.MaxLuminance, got.MaxLuminance, "l"},
		}
		for _, p := range pairs {
			if p[0] == "" {
				continue
			}
			a, ok1 := rational(p[0])
			b, ok2 := rational(p[1])
			step := 1.0 / 50000
			if p[2] == "l" {
				step = 1.0 / 10000
			}
			if !ok1 || !ok2 || math.Abs(a-b) > step {
				return errors.New("HDR mastering display verification failed")
			}
		}
	}
	if want, ok := src.sideData(contentLightLevel); ok {
		got, found := out.sideData(contentLightLevel)
		if !found || got.MaxContent != min(want.MaxContent, 65535) || got.MaxAverage != min(want.MaxAverage, 65535) {
			return errors.New("HDR light level verification failed")
		}
	}
	return nil
}
func (s Stream) Depth() int {
	if b, _ := strconv.Atoi(s.Bits); b > 0 {
		return b
	}
	for _, b := range []int{16, 14, 12, 10, 9} {
		if strings.Contains(s.Pixel, strconv.Itoa(b)) {
			return b
		}
	}
	return 8
}

// AddFrames adds metadata from the first frames. HDR10 data from the frames only
// fills in what the stream probe lacks.
func (p *Probe) AddFrames(plus bool, static []SideData) {
	v, err := p.Video()
	if err != nil {
		return
	}
	for i, s := range p.Streams {
		if s.Index != v.Index {
			continue
		}
		for _, d := range static {
			if _, ok := s.sideData(d.Type); !ok {
				p.Streams[i].SideData = append(p.Streams[i].SideData, d)
			}
		}
	}
	p.HDR10Plus = plus
	p.FramesChecked = true
}

// ParseFrames also returns the HDR10 mastering display and light level data
// of the first frames. Some files carry it only in the HEVC stream and not
// in the Matroska Colour element, so the stream probe shows none, and
// verification would have nothing to compare. A sample muxed by FFmpeg 9
// did that; hevc_qsv in Jellyfin FFmpeg 7.1.4-3 kept the data anyway,
// checked on the UHD 770 on 2 December 2026.
func ParseFrames(data []byte) (bool, []SideData, error) {
	var out struct {
		Frames []struct {
			SideData []SideData `json:"side_data_list"`
		} `json:"frames"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return false, nil, err
	}
	if len(out.Frames) == 0 {
		return false, nil, errors.New("ffprobe decoded no frames")
	}
	plus := false
	var static []SideData
	seen := map[string]bool{}
	for _, frame := range out.Frames {
		for _, d := range frame.SideData {
			switch {
			case d.Type == hdr10Plus:
				plus = true
			case (d.Type == masteringDisplay || d.Type == contentLightLevel) && !seen[d.Type]:
				seen[d.Type] = true
				static = append(static, d)
			}
		}
	}
	return plus, static, nil
}
