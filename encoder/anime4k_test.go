package encoder

import (
	"os"
	"strings"
	"testing"
)

func TestModeAShaderKeepsAnime4KOrder(t *testing.T) {
	path, err := writeModeA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	last := -1
	for _, name := range modeA {
		part, _ := anime4k.ReadFile("anime4k/" + name)
		i := strings.Index(text, string(part))
		if i <= last {
			t.Fatalf("%s is missing or out of order", name)
		}
		last = i
	}
	if _, err := writeModeA("/tmp/it's"); err == nil {
		t.Fatal("a quote in the path reached FFmpeg's filter options")
	}
}

func TestOtherGPULoadLeavesFFmpegOut(t *testing.T) {
	// The layout of nvidia-smi pmon --count 1 --select u. Not yet compared
	// with the PC's driver.
	out := `# gpu         pid   type     sm    mem    enc    dec    jpg    ofa    command
# Idx           #    C/G      %      %      %      %      %      %    name
    0       1873     G      4      2      -      -      -      -    kwin_wayland
    0      40211   C+G     88     35     40     12      -      -    ffmpeg
`
	if busy, why := otherGPULoad(out); busy || why != "other programs keep the GPU 4% busy" {
		t.Fatalf("own upscale: %v %s", busy, why)
	}
	game := out + "    0      51234     G     62     40      -      -      -      -    game.x86_64\n"
	if busy, _ := otherGPULoad(game); !busy {
		t.Fatal("a game next to the upscale was missed")
	}
	if busy, why := otherGPULoad("# gpu pid type sm\n# Idx # C/G %\n"); busy || why != "nvidia-smi pmon listed no processes" {
		t.Fatalf("no processes: %v %s", busy, why)
	}
}
