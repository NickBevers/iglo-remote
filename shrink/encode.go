package shrink

import "github.com/NickBevers/iglo-remote/encode"

// Keep the worker API stable while both encoders share the same rules.
type (
	Probe        = encode.Probe
	Stream       = encode.Stream
	SideData     = encode.SideData
	VideoEncoder = encode.VideoEncoder
)

const (
	CPU   = encode.CPU
	QSV   = encode.QSV
	NVENC = encode.NVENC
)

var (
	ErrNotSmaller = encode.ErrNotSmaller
	ErrTooBig     = encode.ErrTooBig
)

func Arguments(p Probe, kind, profile, input, output string, gpu bool) []string {
	return encode.Arguments(p, kind, profile, input, output, gpu)
}

func ArgumentsFor(p Probe, kind, profile, input, output string, encoder VideoEncoder) []string {
	return encode.ArgumentsFor(p, kind, profile, input, output, encoder)
}

func UpscaleArguments(p Probe, kind, input, output, shader string) []string {
	return encode.UpscaleArguments(p, kind, input, output, shader)
}

func AnimeKind(kind string) bool { return encode.AnimeKind(kind) }

func UpscaleSize(width, height int) (int, int) { return encode.UpscaleSize(width, height) }

func Estimate(p Probe, kind, profile string) int64 { return encode.Estimate(p, kind, profile) }

func Verify(src, out Probe, kind string) error { return encode.Verify(src, out, kind) }

func VerifyFor(src, out Probe, kind, profile string) error {
	return encode.VerifyFor(src, out, kind, profile)
}

func VerifyJob(src, out Probe, kind, profile string, dropDynamicHDR bool) error {
	return encode.VerifyJob(src, out, kind, profile, dropDynamicHDR)
}

func CheckSize(source, result int64) error { return encode.CheckSize(source, result) }

func CheckSizeFor(profile string, source, result int64) error {
	return encode.CheckSizeFor(profile, source, result)
}
