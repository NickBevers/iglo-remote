package encoder

import (
	"embed"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// The Anime4K v4.0.1 GLSL shaders (MIT, bloc97/Anime4K, tag v4.0.1, fetched
// 8 December 2026), unchanged. LICENSE in the folder is theirs.
//
//go:embed anime4k/*.glsl anime4k/LICENSE
var anime4k embed.FS

// modeA is Anime4K's "Mode A (HQ)" chain for GPUs that upscale to 4K, in the
// order of GLSL_Instructions.md at v4.0.1. Anime4K recommends Mode A for most
// 1080p anime. Each shader runs only when the output size needs it, so a
// 720p source gets the second x2 step and a 1080p source doesn't.
var modeA = []string{
	"Anime4K_Clamp_Highlights.glsl",
	"Anime4K_Restore_CNN_VL.glsl",
	"Anime4K_Upscale_CNN_x2_VL.glsl",
	"Anime4K_AutoDownscalePre_x2.glsl",
	"Anime4K_AutoDownscalePre_x4.glsl",
	"Anime4K_Upscale_CNN_x2_M.glsl",
}

// writeModeA writes the Mode A chain as one mpv hook file into dir, which
// libplacebo reads as a single custom shader, and returns its path.
func writeModeA(dir string) (string, error) {
	var b strings.Builder
	for _, name := range modeA {
		data, err := anime4k.ReadFile("anime4k/" + name)
		if err != nil {
			return "", err
		}
		b.Write(data)
		b.WriteString("\n")
	}
	path := filepath.Join(dir, "anime4k-mode-a.glsl")
	// The path goes into an FFmpeg filter option. Keep it to characters that
	// no level of filter graph parsing treats as special.
	if strings.ContainsAny(path, `'\:,;[]=`) {
		return "", errors.New("the work folder's path has a character FFmpeg's filter options can't take, like a colon or quote")
	}
	return path, os.WriteFile(path, []byte(b.String()), 0o600)
}
