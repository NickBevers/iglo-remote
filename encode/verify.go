package encode

import (
	"errors"
	"fmt"
	"math"
)

// Verify checks a shrink result against its source.
func Verify(src, out Probe, kind string) error { return VerifyFor(src, out, kind, "") }

// VerifyFor checks a result of profile against its source. An Upscale result
// has the 4K size of UpscaleSize instead of the source's.
func VerifyFor(src, out Probe, kind, profile string) error {
	return VerifyJob(src, out, kind, profile, false)
}

// VerifyJob is VerifyFor for a job that may drop the source's dynamic HDR
// layers, when the user chose so. The result must then be plain HDR10 with
// the source's static metadata.
func VerifyJob(src, out Probe, kind, profile string, dropDynamicHDR bool) error {
	if reason := src.UnsupportedReason(); reason != "" {
		return errors.New(reason)
	}
	if reason := out.UnsupportedReason(); reason != "" {
		return errors.New(reason)
	}
	d, v := src.VideoDuration(), out.VideoDuration()
	if !validDuration(d) || !validDuration(v) || math.Round(math.Abs(v-d)*1e9) > math.Round(math.Min(3, 1+d*0.001)*1e9) {
		return errors.New("video duration verification failed")
	}
	if len(src.Chapters) != len(out.Chapters) {
		return errors.New("chapter count verification failed")
	}
	count := func(p Probe, typ string) int {
		n := 0
		for _, s := range p.Streams {
			if s.Type == typ {
				n++
			}
		}
		return n
	}
	if count(out, "video") != 1+len(coverStreams(src)) {
		return errors.New("video stream verification failed")
	}
	covers, originalCovers := coverStreams(out), coverStreams(src)
	if len(covers) != len(originalCovers) {
		return errors.New("cover image verification failed")
	}
	for i, cover := range covers {
		before := originalCovers[i]
		if cover.Codec != before.Codec || cover.Width != before.Width || cover.Height != before.Height {
			return errors.New("cover image verification failed")
		}
	}
	video, _ := out.Video()
	sourceVideo, _ := src.Video()
	width, height := sourceVideo.Width, sourceVideo.Height
	if profile == Upscale {
		width, height = UpscaleSize(width, height)
	}
	if video.Codec != "hevc" || video.Depth() != 10 || video.Width != width || video.Height != height {
		return errors.New("HEVC Main10 verification failed")
	}
	if src.NeedsFrameCheck() {
		return errors.New("HDR10+ is not supported")
	}
	if src.DynamicHDR() != "" {
		switch {
		case !dropDynamicHDR || !src.CanDropDynamicHDR():
			if sourceVideo.DolbyVision() {
				return errors.New("Dolby Vision is not supported")
			}
			return errors.New("HDR10+ is not supported")
		case video.DolbyVision() || out.HDR10Plus || out.NeedsFrameCheck():
			return errors.New("dynamic HDR removal verification failed")
		}
	}
	if err := verifyHDR(sourceVideo, video); err != nil {
		return err
	}
	for _, typ := range []string{"subtitle", "attachment"} {
		if count(src, typ) != count(out, typ) {
			return fmt.Errorf("%s stream verification failed", typ)
		}
	}
	expected := keptAudio(src, kind)
	actual := []Stream{}
	for _, s := range out.Streams {
		if s.Type == "audio" {
			actual = append(actual, s)
		}
	}
	if len(expected) != len(actual) {
		return errors.New("audio stream count verification failed")
	}
	for i, s := range expected {
		codec := s.Codec
		if toOpus(s, profile) {
			codec = "opus"
		}
		if actual[i].Codec != codec || actual[i].Channels != s.Channels || actual[i].Tags["language"] != s.Tags["language"] {
			return errors.New("audio stream verification failed")
		}
	}
	return nil
}

var ErrNotSmaller = errors.New("result is not below 90 percent of source size")

func CheckSize(source, result int64) error {
	if result <= 0 || float64(result) >= float64(source)*0.9 {
		return ErrNotSmaller
	}
	return nil
}

// ErrTooBig stops an upscale that would take much more room than its source.
var ErrTooBig = errors.New("result is more than twice the source size")

// CheckSizeFor checks a result's size for its profile. An upscale may be
// bigger than its source, up to twice its size.
func CheckSizeFor(profile string, source, result int64) error {
	if profile != Upscale {
		return CheckSize(source, result)
	}
	if result <= 0 || result > 2*source {
		return ErrTooBig
	}
	return nil
}
