// Package shrink lists and replaces selected library videos in the Video tools guest.
package shrink

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"time"
	"unicode"

	"github.com/NickBevers/iglo-remote/encode"
)

// LibraryFolders points to the one Go definition used by both encoders and the worker.
var LibraryFolders = &encode.LibraryFolders

var ErrInvalid = errors.New("invalid library shrink request")

type Input struct {
	Paths   []string `json:"paths"`
	Profile string   `json:"profile"`
	Confirm string   `json:"confirm"`
	// Auto marks a submission from the manager's automatic pass. The worker
	// remembers those files, so a failed or not-smaller result is not queued
	// again until the file itself changes.
	Auto bool `json:"auto,omitempty"`
	// DropDynamicHDR lets the jobs of files with Dolby Vision profile 8.1 or
	// HDR10+ drop those layers and keep their HDR10 picture. Without it,
	// such files are left out.
	DropDynamicHDR bool `json:"dropDynamicHDR,omitempty"`
}

// Settings changes one or both fields. AutoAnime is the profile for new
// anime files, or "" for off.
type Settings struct {
	Paused    *bool   `json:"paused,omitempty"`
	AutoAnime *string `json:"autoAnime,omitempty"`
}

// ValidSettings needs at least one field and a known AutoAnime profile.
func ValidSettings(in Settings) bool {
	if in.Paused == nil && in.AutoAnime == nil {
		return false
	}
	return in.AutoAnime == nil || *in.AutoAnime == "" || *in.AutoAnime == encode.Standard || *in.AutoAnime == encode.High
}

type Audio struct {
	Index    int    `json:"index"`
	Codec    string `json:"codec"`
	Language string `json:"language"`
	Channels int    `json:"channels"`
}
type Estimates struct {
	Standard int64 `json:"standard"`
	High     int64 `json:"high"`
	// Ultra is the size after an Ultra shrink, which only the paired
	// encoder runs.
	Ultra int64 `json:"ultra,omitempty"`
	// Upscale is the size after upscaling to 4K, for an upscalable file.
	Upscale int64 `json:"upscale,omitempty"`
}
type File struct {
	Path      string    `json:"path"`
	Bytes     int64     `json:"bytes"`
	Modified  time.Time `json:"modified"`
	Duration  float64   `json:"duration"`
	Codec     string    `json:"codec"`
	Height    int       `json:"height"`
	BitDepth  int       `json:"bitDepth"`
	HDR       bool      `json:"hdr"`
	Audio     []Audio   `json:"audio"`
	Estimates Estimates `json:"estimates"`
	Status    string    `json:"status"`
	Reason    string    `json:"reason,omitempty"`
	// AutoTried is set when the automatic pass already queued this exact file.
	AutoTried bool `json:"autoTried,omitempty"`
	// Encoder is "remote" for a ready 4K file: its job waits for the paired
	// encoder on the LAN.
	Encoder string `json:"encoder,omitempty"`
	// Upscalable is set for an SDR file of at most 1080p that the paired
	// encoder can upscale to 4K.
	Upscalable bool `json:"upscalable,omitempty"`
	// Upscaled marks a known upscale result even if the cached status is stale.
	Upscaled bool `json:"upscaled,omitempty"`
	// DynamicHDR names the layers a shrink of this ready file drops, like
	// "Dolby Vision and HDR10+". Only a submission that allows it queues it.
	DynamicHDR string `json:"dynamicHDR,omitempty"`
}
type Folder struct {
	Path    string   `json:"path"`
	Name    string   `json:"name"`
	Folders []Folder `json:"folders"`
	Files   []File   `json:"files"`
}
type Library struct {
	Kinds     []Folder  `json:"kinds"`
	Scanning  bool      `json:"scanning"`
	ScannedAt time.Time `json:"scannedAt,omitzero"`
	Error     string    `json:"error,omitempty"`
}
type Job struct {
	ID          string    `json:"id"`
	Path        string    `json:"path"`
	Profile     string    `json:"profile"`
	State       string    `json:"state"`
	Progress    float64   `json:"progress"`
	SourceBytes int64     `json:"sourceBytes"`
	ResultBytes int64     `json:"resultBytes"`
	SavedBytes  int64     `json:"savedBytes"`
	Modified    time.Time `json:"sourceModified"`
	Error       string    `json:"error,omitempty"`
	FinishedAt  time.Time `json:"finishedAt,omitzero"`
	Rescanned   bool      `json:"rescanned"`
	// Encoder is "" for the local GPU, "remote" for a job that waits for the
	// paired encoder, and "local" for a job sent back to the local GPU: a 4K
	// job, or a borrowed job that the paired encoder couldn't finish.
	Encoder string `json:"encoder,omitempty"`
	// Borrowed marks a local job that the paired encoder took while it had
	// no 4K job to do. Its Encoder is "remote" while it runs there. If it
	// comes back unfinished, it returns to the local queue.
	Borrowed bool `json:"borrowed,omitempty"`
	// DropDynamicHDR lets the result drop the source's Dolby Vision or
	// HDR10+ layer, as the user chose. It must keep the HDR10 picture.
	DropDynamicHDR bool `json:"dropDynamicHDR,omitempty"`
}

// giveBack returns a borrowed job that didn't finish to the local queue.
func (j *Job) giveBack() {
	if j.Borrowed && j.State == "queued" {
		j.Encoder, j.Borrowed = "", false
	}
}

type View struct {
	Paused    bool   `json:"paused"`
	AutoAnime string `json:"autoAnime"`
	Admitted  bool   `json:"admitted"`
	Jobs      []Job  `json:"jobs"`
	// Encoder is the paired remote encoder, if any.
	Encoder *EncoderView `json:"encoder,omitempty"`
}

const (
	Upscale = encode.Upscale
	Ultra   = encode.Ultra
)

func ValidProfile(p string) bool { return encode.ValidProfile(p) }

// RemoteOnly is true for Ultra and Upscale, which only the paired encoder runs.
func RemoteOnly(p string) bool { return encode.RemoteOnly(p) }

func ValidatePath(p string) error {
	if !fs.ValidPath(p) || p == "." || len(p) > 4096 || strings.Contains(p, "\\") || strings.ContainsFunc(p, unicode.IsControl) {
		return ErrInvalid
	}
	parts := strings.Split(p, "/")
	allowed := false
	for _, kind := range LibraryFolders {
		if parts[0] == kind {
			allowed = true
		}
	}
	if !allowed {
		return ErrInvalid
	}
	for _, part := range parts {
		if strings.HasPrefix(part, ".") {
			return ErrInvalid
		}
	}
	return nil
}
func Validate(in Input) error {
	if in.Confirm != "replace-originals" || !ValidProfile(in.Profile) || len(in.Paths) == 0 {
		return ErrInvalid
	}
	if len(in.Paths) > 100 {
		return fmt.Errorf("%w: select at most 100 file paths per request; no files were queued", ErrInvalid)
	}
	for _, p := range in.Paths {
		if ValidatePath(p) != nil || !strings.Contains(p, "/") || !strings.EqualFold(path.Ext(p), ".mkv") {
			return fmt.Errorf("%w: select explicit .mkv file paths, not folders", ErrInvalid)
		}
	}
	return nil
}
func titlePath(p string) string {
	parts := strings.Split(p, "/")
	if len(parts) > 1 {
		return path.Join(parts[0], parts[1])
	}
	return p
}
