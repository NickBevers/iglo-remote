// Package encoder is iglo-encoder: it runs on a machine with an NVIDIA GPU,
// like the home PC, and shrinks the 4K jobs of a paired Video tools worker.
// It only works while the machine is idle.
package encoder

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NickBevers/iglo-remote/encode"
	"github.com/NickBevers/iglo-remote/remoteproto"
)

// ErrLeaseGone means the worker ended the lease: the job was cancelled, given
// to another machine, or the lease timed out.
var ErrLeaseGone = errors.New("the worker ended this lease")

// ErrTooLarge means the worker refused the result for its size. Trying again
// would make the same result, so the job fails instead.
var ErrTooLarge = errors.New("the worker refused the result's size")

// Client talks to one Video tools worker. It trusts only the certificate
// with the fingerprint it pinned when it paired.
type Client struct {
	URL     string
	Token   string
	HTTP    *http.Client
	Version string
}

// NewClient pins the worker certificate by its SHA-256 fingerprint.
func NewClient(url, fingerprint, token string) *Client {
	want, _ := hex.DecodeString(strings.ToLower(fingerprint))
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS13,
			// The worker's certificate is self-signed, so the chain can't be
			// checked. VerifyConnection checks the pinned fingerprint instead.
			InsecureSkipVerify: true,
			VerifyConnection: func(state tls.ConnectionState) error {
				if len(state.PeerCertificates) == 0 {
					return errors.New("the worker sent no certificate")
				}
				got := sha256.Sum256(state.PeerCertificates[0].Raw)
				if len(want) != len(got) || subtle.ConstantTimeCompare(got[:], want) != 1 {
					return errors.New("the worker's certificate does not match the pinned fingerprint; pair again")
				}
				return nil
			},
		},
		ResponseHeaderTimeout: 3 * time.Minute,
		IdleConnTimeout:       time.Minute,
	}
	return &Client{URL: strings.TrimRight(url, "/"), Token: token, Version: "dev", HTTP: &http.Client{Transport: transport}}
}

func (c *Client) request(ctx context.Context, method, path string, body io.Reader, size int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, body)
	if err != nil {
		return nil, err
	}
	if size >= 0 && body != nil {
		req.ContentLength = size
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if path == remoteproto.LeasePath {
		req.Header.Set(remoteproto.HeaderProtocol, strconv.Itoa(remoteproto.ProtocolVersion))
		req.Header.Set(remoteproto.HeaderVersion, c.Version)
		req.Header.Set(remoteproto.HeaderProfiles, encode.Standard+","+encode.High+","+encode.Ultra+","+encode.Upscale)
	}
	return c.HTTP.Do(req)
}

func (c *Client) post(ctx context.Context, path string, in any) (*http.Response, error) {
	var body io.Reader
	size := int64(-1)
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body, size = bytes.NewReader(data), int64(len(data))
	}
	return c.request(ctx, "POST", path, body, size)
}

func status(resp *http.Response) error {
	if resp.StatusCode < 300 {
		return nil
	}
	message, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode == http.StatusGone {
		return fmt.Errorf("%w: %s", ErrLeaseGone, strings.TrimSpace(string(message)))
	}
	if resp.StatusCode == http.StatusRequestEntityTooLarge {
		return fmt.Errorf("%w: %s", ErrTooLarge, strings.TrimSpace(string(message)))
	}
	return fmt.Errorf("worker: %s: %s", resp.Status, strings.TrimSpace(string(message)))
}

// Pair trades a pairing code for a token.
func (c *Client) Pair(ctx context.Context, code, name string) (string, error) {
	resp, err := c.post(ctx, remoteproto.PairPath, remoteproto.PairRequest{Code: code, Name: name})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if err := status(resp); err != nil {
		return "", err
	}
	var out remoteproto.PairResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Token == "" {
		return "", errors.New("the worker sent no token")
	}
	return out.Token, nil
}

// Lease asks for a job. It returns false when there is none.
func (c *Client) Lease(ctx context.Context) (remoteproto.RemoteJob, bool, error) {
	resp, err := c.post(ctx, remoteproto.LeasePath, nil)
	if err != nil {
		return remoteproto.RemoteJob{}, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return remoteproto.RemoteJob{}, false, nil
	}
	if err := status(resp); err != nil {
		return remoteproto.RemoteJob{}, false, err
	}
	var job remoteproto.RemoteJob
	if err := json.NewDecoder(resp.Body).Decode(&job); err != nil {
		return remoteproto.RemoteJob{}, false, err
	}
	if !validJob(job) {
		return remoteproto.RemoteJob{}, false, errors.New("the worker sent an invalid job")
	}
	return job, true, nil
}

func validJob(job remoteproto.RemoteJob) bool {
	id, err := hex.DecodeString(job.ID)
	return err == nil && len(id) == 16 && encode.ValidProfile(job.Profile) &&
		job.SourceBytes > 0 && slices.Contains(encode.LibraryFolders[:], job.Kind)
}

// Download fetches the source into path. A partial file from an earlier try
// is resumed with a range request.
func (c *Client) Download(ctx context.Context, job remoteproto.RemoteJob, path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	have, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if have == job.SourceBytes {
		return nil
	}
	if have > job.SourceBytes {
		if err := f.Truncate(0); err != nil {
			return err
		}
		have, _ = f.Seek(0, io.SeekStart)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", c.URL+remoteproto.JobPath(remoteproto.SourcePath, job.ID), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if have > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(have, 10)+"-")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusPartialContent:
	case http.StatusOK:
		// The worker sent the whole file: start over.
		if err := f.Truncate(0); err != nil {
			return err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
	default:
		return status(resp)
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() != job.SourceBytes {
		return fmt.Errorf("downloaded %d of %d bytes", info.Size(), job.SourceBytes)
	}
	return f.Sync()
}

// Progress reports progress from 0 to 1. It keeps the lease alive.
func (c *Client) Progress(ctx context.Context, id string, value float64) error {
	resp, err := c.post(ctx, remoteproto.JobPath(remoteproto.ProgressPath, id), remoteproto.ProgressRequest{Progress: value})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return status(resp)
}

// Upload sends the result.
func (c *Client) Upload(ctx context.Context, id, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	resp, err := c.request(ctx, "PUT", remoteproto.JobPath(remoteproto.ResultPath, id), f, info.Size())
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return status(resp)
}

// Release gives a job back, like when the user comes back.
func (c *Client) Release(ctx context.Context, id string) error {
	resp, err := c.post(ctx, remoteproto.JobPath(remoteproto.ReleasePath, id), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return status(resp)
}

// Fail ends a job this machine can't finish.
func (c *Client) Fail(ctx context.Context, id string, failure error, notSmaller bool) error {
	body := remoteproto.FailRequest{NotSmaller: notSmaller}
	if !notSmaller {
		message := failure.Error()
		if len(message) > 500 {
			message = message[:500]
		}
		body.Error = message
	}
	resp, err := c.post(ctx, remoteproto.JobPath(remoteproto.FailPath, id), body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return status(resp)
}
