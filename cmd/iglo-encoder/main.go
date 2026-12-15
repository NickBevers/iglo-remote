// iglo-encoder shrinks 4K jobs and upscales jobs to 4K for an Iglo-OS Video
// tools worker on a machine with an NVIDIA GPU, like the home PC. It works
// while the machine is idle, or also in use with mode in-use. See
// docs/remote-encoder.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/NickBevers/iglo-remote/encoder"
)

var version = "dev"

const usage = `usage:
  iglo-encoder setup                         download the pinned FFmpeg
  iglo-encoder pair -url URL -fingerprint HEX -code CODE [-name NAME]
  iglo-encoder status                        show pairing, idle and GPU state
  iglo-encoder mode idle|in-use              encode only while idle (default), or also while in use
  iglo-encoder run                           work while idle (the service)
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	paths, err := encoder.DefaultPaths()
	if err != nil {
		log.Fatal(err)
	}
	switch os.Args[1] {
	case "setup":
		err = encoder.InstallFFmpeg(ctx, paths.FFmpeg)
		if err == nil {
			fmt.Println("FFmpeg", encoder.FFmpegVersion, "is in", paths.FFmpeg)
		}
	case "pair":
		err = pair(ctx, paths, os.Args[2:])
	case "status":
		err = status(ctx, paths)
	case "mode":
		err = setMode(paths, os.Args[2:])
	case "run":
		err = run(ctx, paths)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func pair(ctx context.Context, paths encoder.Paths, args []string) error {
	flags := flag.NewFlagSet("pair", flag.ExitOnError)
	url := flags.String("url", "", "the worker, like https://192.168.0.198:8790")
	fingerprint := flags.String("fingerprint", "", "the worker certificate's SHA-256, from the Iglo-OS page")
	code := flags.String("code", "", "the pairing code from the Iglo-OS page")
	host, _ := os.Hostname()
	name := flags.String("name", host, "how Iglo-OS shows this machine")
	flags.Parse(args)
	if !strings.HasPrefix(*url, "https://") || len(*fingerprint) != 64 || *code == "" {
		return errors.New("give -url https://..., -fingerprint (64 hex characters) and -code")
	}
	token, err := encoder.NewClient(*url, *fingerprint, "").Pair(ctx, *code, *name)
	if err != nil {
		return err
	}
	if err := encoder.SaveConfig(paths.Config, encoder.Config{URL: *url, Fingerprint: strings.ToLower(*fingerprint), Token: token, Name: *name}); err != nil {
		return err
	}
	fmt.Println("Paired as", *name+". Start the service: systemctl --user enable --now iglo-encoder")
	return nil
}

func status(ctx context.Context, paths encoder.Paths) error {
	config, err := encoder.LoadConfig(paths.Config)
	if err != nil {
		fmt.Println("pairing:", err)
	} else {
		fmt.Println("pairing:", config.Name, "with", config.URL)
	}
	version, err := encoder.FFmpeg{Dir: paths.FFmpeg}.Version(ctx)
	if err != nil {
		fmt.Println("ffmpeg: missing, run iglo-encoder setup")
	} else {
		fmt.Println("ffmpeg:", version)
	}
	mode := config.Mode
	if mode == "" {
		mode = encoder.ModeIdle
	}
	fmt.Println("mode:", mode)
	idle, why := config.Idle()(ctx)
	fmt.Printf("may encode: %v (%s)\n", idle, why)
	busy, why := encoder.GPUBusy(ctx)
	fmt.Printf("gpu busy: %v (%s)\n", busy, why)
	return nil
}

func run(ctx context.Context, paths encoder.Paths) error {
	config, err := encoder.LoadConfig(paths.Config)
	if err != nil {
		return err
	}
	ffmpeg := encoder.FFmpeg{Dir: paths.FFmpeg}
	ffmpegVersion, err := ffmpeg.Version(ctx)
	if err != nil {
		return fmt.Errorf("the pinned FFmpeg is missing, run iglo-encoder setup: %w", err)
	}
	logger := log.New(os.Stderr, "", 0)
	logger.Printf("iglo-encoder: %s, %s, working for %s", config.Name, ffmpegVersion, config.URL)
	client := encoder.NewClient(config.URL, config.Fingerprint, config.Token)
	client.Version = version
	runner := encoder.NewRunner(client, ffmpeg, paths.Work, logger.Printf)
	runner.Idle = config.Idle()
	runner.Run(ctx)
	return nil
}

func setMode(paths encoder.Paths, args []string) error {
	if len(args) != 1 || (args[0] != encoder.ModeIdle && args[0] != encoder.ModeInUse) {
		return errors.New("give idle or in-use")
	}
	config, err := encoder.LoadConfig(paths.Config)
	if err != nil {
		return err
	}
	config.Mode = args[0]
	if err := encoder.SaveConfig(paths.Config, config); err != nil {
		return err
	}
	fmt.Println("Mode is", args[0]+". Restart the service: systemctl --user restart iglo-encoder")
	return nil
}
