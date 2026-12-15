// Package remoteproto defines the HTTPS contract between Video tools and a paired encoder.
package remoteproto

import (
	"net/url"
	"strings"
)

const (
	ProtocolVersion = 1

	HeaderProtocol = "Iglo-Encoder-Protocol"
	HeaderVersion  = "Iglo-Encoder-Version"
	HeaderProfiles = "Iglo-Encoder-Profiles"

	PairPath     = "/remote/pair"
	LeasePath    = "/remote/lease"
	SourcePath   = "/remote/jobs/{id}/source"
	ResultPath   = "/remote/jobs/{id}/result"
	ProgressPath = "/remote/jobs/{id}/progress"
	FailPath     = "/remote/jobs/{id}/fail"
	ReleasePath  = "/remote/jobs/{id}/release"
)

// JobPath fills the worker's route pattern for an encoder request.
func JobPath(pattern, id string) string {
	return strings.Replace(pattern, "{id}", url.PathEscape(id), 1)
}

type PairRequest struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

type PairResponse struct {
	Token string `json:"token"`
}

// RemoteJob is the lease response. A worker with no matching job returns 204.
type RemoteJob struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Profile     string `json:"profile"`
	SourceBytes int64  `json:"sourceBytes"`
}

type ProgressRequest struct {
	Progress float64 `json:"progress"`
}

type FailRequest struct {
	Error      string `json:"error,omitempty"`
	NotSmaller bool   `json:"notSmaller"`
}
