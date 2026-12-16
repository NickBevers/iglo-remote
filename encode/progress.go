package encode

import (
	"bufio"
	"io"
	"math"
	"strconv"
	"strings"
)

// ReadProgress turns FFmpeg's -progress blocks into a fraction of the source.
// FFmpeg 7.1 reports out_time_us as the lowest DTS over all output streams and
// prints N/A while any stream has written nothing (fftools/ffmpeg_sched.c,
// trailing_dts, Jellyfin FFmpeg v7.1.4-3, checked 2026-11-11). Matroska
// attachments never write a packet, so with fonts mapped out_time_us stays N/A
// for the whole encode. The frame line counts packets of the first video
// output, which is the primary video here, so it is the fallback. The worker
// and the PC encoder both read their FFmpeg through this.
func ReadProgress(r io.Reader, p Probe, progress func(float64)) error {
	duration := p.Duration()
	frames := duration * p.FrameRate()
	report := func(v float64) {
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			progress(math.Max(0, math.Min(0.99, v)))
		}
	}
	var frame float64
	timed := false
	scan := bufio.NewScanner(r)
	for scan.Scan() {
		key, value, ok := strings.Cut(scan.Text(), "=")
		if !ok {
			continue
		}
		switch key {
		case "frame":
			frame, _ = strconv.ParseFloat(value, 64)
		case "out_time_us":
			v, err := strconv.ParseFloat(value, 64)
			timed = err == nil
			if timed && duration > 0 {
				report(v / 1e6 / duration)
			}
		case "progress":
			// One block ends here. Use frames only when it had no time.
			if !timed && frames > 0 {
				report(frame / frames)
			}
			timed = false
		}
	}
	return scan.Err()
}
