package encoder

import (
	"context"
	"fmt"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"time"
)

// Idle tells whether the machine may encode now, and why.
type Idle func(ctx context.Context) (bool, string)

// IdleAfter is how long the session must be without input before encoding
// starts.
const IdleAfter = 10 * time.Minute

// gpuBusyAbove is the GPU load that counts as someone using it, like a game.
// It is only checked before a job starts, because the encode loads it too.
const gpuBusyAbove = 30

// SessionIdle decides from what the desktop reports, without extra
// software:
//
//   - No active graphical session of this user, like at the login screen
//     with the service lingering, counts as idle.
//   - A locked screen counts as idle (org.freedesktop.ScreenSaver.GetActive).
//   - The session's idle time from org.freedesktop.ScreenSaver
//     GetSessionIdleTime, which KDE Plasma implements, or logind's IdleHint.
//
// Neither the D-Bus interface nor IdleHint is checked on the PC yet: run
// `iglo-encoder status` there to see what it reports.
func SessionIdle(ctx context.Context) (bool, string) {
	me, err := user.Current()
	if err != nil {
		return false, "could not read the current user: " + err.Error()
	}
	sessions, err := graphicalSessions(ctx, me.Username)
	if err != nil {
		return false, "could not ask logind: " + err.Error()
	}
	if len(sessions) == 0 {
		return true, "no one is logged in on the desktop"
	}
	if locked, ok := busctlBool(ctx, "GetActive"); ok && locked {
		return true, "the screen is locked"
	}
	if seconds, ok := busctlUint(ctx, "GetSessionIdleTime"); ok {
		idle := time.Duration(seconds) * time.Second
		if idle >= IdleAfter {
			return true, fmt.Sprintf("no input for %v", idle.Round(time.Second))
		}
		return false, fmt.Sprintf("in use, last input %v ago", idle.Round(time.Second))
	}
	for _, s := range sessions {
		if !s.idle {
			return false, "logind says session " + s.id + " is in use"
		}
	}
	return true, "logind says the session is idle"
}

type session struct {
	id   string
	idle bool
}

// graphicalSessions lists this user's active desktop sessions.
func graphicalSessions(ctx context.Context, name string) ([]session, error) {
	out, err := exec.CommandContext(ctx, "loginctl", "list-sessions", "--no-legend").Output()
	if err != nil {
		return nil, err
	}
	var sessions []session
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[2] != name {
			continue
		}
		props, err := exec.CommandContext(ctx, "loginctl", "show-session", fields[0], "-p", "Type", "-p", "Active", "-p", "IdleHint").Output()
		if err != nil {
			continue
		}
		values := map[string]string{}
		for _, prop := range strings.Split(string(props), "\n") {
			if key, value, ok := strings.Cut(prop, "="); ok {
				values[key] = value
			}
		}
		if (values["Type"] == "wayland" || values["Type"] == "x11") && values["Active"] == "yes" {
			sessions = append(sessions, session{id: fields[0], idle: values["IdleHint"] == "yes"})
		}
	}
	return sessions, nil
}

func busctl(ctx context.Context, method string) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "busctl", "--user", "call", "org.freedesktop.ScreenSaver", "/ScreenSaver", "org.freedesktop.ScreenSaver", method).Output()
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

// busctlBool reads an answer like "b true".
func busctlBool(ctx context.Context, method string) (bool, bool) {
	out, ok := busctl(ctx, method)
	if !ok {
		return false, false
	}
	switch out {
	case "b true":
		return true, true
	case "b false":
		return false, true
	}
	return false, false
}

// busctlUint reads an answer like "u 42".
func busctlUint(ctx context.Context, method string) (uint64, bool) {
	out, ok := busctl(ctx, method)
	value, found := strings.CutPrefix(out, "u ")
	if !ok || !found {
		return 0, false
	}
	n, err := strconv.ParseUint(value, 10, 64)
	return n, err == nil
}

// GPUBusy reports whether something else uses the GPU, like a game.
func GPUBusy(ctx context.Context) (bool, string) {
	out, err := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu=utilization.gpu", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return true, "could not ask nvidia-smi: " + err.Error()
	}
	load, err := strconv.Atoi(strings.TrimSpace(strings.Split(string(out), "\n")[0]))
	if err != nil {
		return true, "could not read the GPU load"
	}
	if load > gpuBusyAbove {
		return true, fmt.Sprintf("the GPU is %d%% busy", load)
	}
	return false, fmt.Sprintf("the GPU is %d%% busy", load)
}

// OtherGPUWork reports whether processes other than FFmpeg load the GPU,
// like a game. An upscale loads the GPU itself, so GPUBusy would stop its
// own job. It reads the per-process load of `nvidia-smi pmon`. When the
// driver can't report that, it says so and lets the job go on.
func OtherGPUWork(ctx context.Context) (bool, string) {
	out, err := exec.CommandContext(ctx, "nvidia-smi", "pmon", "--count", "1", "--select", "u").Output()
	if err != nil {
		return false, "could not ask nvidia-smi pmon: " + err.Error()
	}
	return otherGPULoad(string(out))
}

// otherGPULoad sums the SM load of every process but FFmpeg in pmon output:
// "# gpu pid type sm mem enc dec ... command", with "-" for no load.
func otherGPULoad(out string) (bool, string) {
	load, known := 0, false
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		known = true
		if fields[len(fields)-1] == "ffmpeg" {
			continue
		}
		if sm, err := strconv.Atoi(fields[3]); err == nil {
			load += sm
		}
	}
	if !known {
		return false, "nvidia-smi pmon listed no processes"
	}
	if load > gpuBusyAbove {
		return true, fmt.Sprintf("other programs keep the GPU %d%% busy", load)
	}
	return false, fmt.Sprintf("other programs keep the GPU %d%% busy", load)
}
