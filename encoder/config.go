package encoder

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// Config is saved in the user's config folder, readable only by them,
// because it holds the token.
type Config struct {
	URL         string `json:"url"`
	Fingerprint string `json:"fingerprint"`
	Token       string `json:"token"`
	Name        string `json:"name"`
	// Mode is ModeIdle (the default) or ModeInUse.
	Mode string `json:"mode,omitempty"`
}

const (
	// ModeIdle encodes only while nobody uses the machine.
	ModeIdle = "idle"
	// ModeInUse also encodes while someone uses it, and steps aside only for
	// other GPU work.
	ModeInUse = "in-use"
)

// Idle returns the idle check for the mode.
func (c Config) Idle() Idle {
	if c.Mode == ModeInUse {
		return func(context.Context) (bool, string) { return true, "encoding while in use is on" }
	}
	return SessionIdle
}

// Paths are where the encoder keeps its files.
type Paths struct {
	Config string
	FFmpeg string
	Work   string
}

// DefaultPaths follows the XDG folders.
func DefaultPaths() (Paths, error) {
	config, err := os.UserConfigDir()
	if err != nil {
		return Paths{}, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Paths{}, err
	}
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		data = filepath.Join(home, ".local", "share")
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return Paths{}, err
	}
	return Paths{
		Config: filepath.Join(config, "iglo-encoder", "config.json"),
		FFmpeg: filepath.Join(data, "iglo-encoder", "ffmpeg-"+FFmpegVersion),
		Work:   filepath.Join(cache, "iglo-encoder"),
	}, nil
}

var ErrNotPaired = errors.New("not paired: run iglo-encoder pair")

func LoadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return Config{}, ErrNotPaired
	}
	if err != nil {
		return Config{}, err
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return Config{}, err
	}
	if c.URL == "" || c.Token == "" || len(c.Fingerprint) != 64 {
		return Config{}, ErrNotPaired
	}
	return c, nil
}

func SaveConfig(path string, c Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
