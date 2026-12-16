package shrink

// A remote encoder is a paired machine on the LAN, like the home PC with an
// RTX 4070. It takes the 4K jobs, and borrows local jobs when none wait: it
// leases one, downloads the source this worker opened, encodes it and
// uploads the result into the staging folder.
// Verification, the swap, recovery and the media rescans stay here, in
// process(). The encoder never sees the NAS and gets no command line: it
// builds its own FFmpeg arguments from the kind and profile.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/sys/unix"

	"github.com/NickBevers/iglo-remote/encode"
	"github.com/NickBevers/iglo-remote/remoteproto"
)

const (
	// RemotePort is where the worker listens on the LAN for the encoder.
	RemotePort = 8790
	// remoteLeaseTimeout is how long a lease lives without word from the
	// encoder: a game starting, a reboot or a pulled cable.
	remoteLeaseTimeout = 2 * time.Minute
	pairingValid       = 10 * time.Minute
	pairingAttempts    = 5
	pairingAlphabet    = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
)

// leaseCheckEvery is how often a lease checks for word from the encoder.
const leaseCheckEvery = 5 * time.Second

var (
	ErrNoEncoder      = errors.New("no encoder is paired")
	errLeaseLost      = errors.New("the encoder stopped reporting")
	errLeaseReleased  = errors.New("the encoder gave the job back")
	errLeaseCancelled = errors.New("the job was cancelled")
	errNoLease        = errors.New("this lease has ended")
	errResultIn       = errors.New("the result is already in")
)

type pairedEncoder struct {
	Name      string    `json:"name"`
	TokenHash string    `json:"tokenHash"`
	PairedAt  time.Time `json:"pairedAt"`
	Protocol  int       `json:"protocol,omitempty"`
	Version   string    `json:"version,omitempty"`
}

type pendingPairing struct {
	code     string
	expires  time.Time
	attempts int
}

// EncoderView is the paired encoder as the manager shows it.
type EncoderView struct {
	Name     string    `json:"name"`
	PairedAt time.Time `json:"pairedAt"`
	LastSeen time.Time `json:"lastSeen,omitzero"`
	// Job is the ID of the job it works on, if any.
	Job      string  `json:"job,omitempty"`
	Progress float64 `json:"progress,omitempty"`
}

// Pairing is a one-time code for `iglo-encoder pair`. The fingerprint lets
// the encoder pin this worker's certificate.
type Pairing struct {
	Code        string    `json:"code"`
	ExpiresAt   time.Time `json:"expiresAt"`
	Fingerprint string    `json:"fingerprint"`
	Port        int       `json:"port"`
}

type RemoteJob = remoteproto.RemoteJob

type lease struct {
	job      Job
	ctx      context.Context
	cancel   context.CancelCauseFunc
	ready    chan struct{}
	uploaded chan error

	mu    sync.Mutex
	input *os.File
	size  int64
	// limit is the largest result the worker takes: the source's size for a
	// shrink, twice that for an upscale.
	limit    int64
	tooBig   error
	modified time.Time
	out      string
	// stage and base name the staging file through the directory process()
	// pinned, so an upload can't follow a symlink or a renamed folder.
	stage    *os.File
	base     string
	progress func(float64)
	beat     time.Time
	value    float64
	upload   bool
	// received is set once the result is in. From then on the worker
	// verifies and swaps on its own, so the lease can't be lost or released.
	received bool
	now      func() time.Time
}

// setStage is called by process() before the encode.
func (l *lease) setStage(stage *os.File, base string) {
	l.mu.Lock()
	l.stage, l.base = stage, base
	l.mu.Unlock()
}

// end stops the lease, unless its result is already in: from then on the
// worker verifies and swaps on its own.
func (l *lease) end(cause error) bool {
	l.mu.Lock()
	received := l.received
	l.mu.Unlock()
	if !received {
		l.cancel(cause)
	}
	return !received
}

func (l *lease) touch() {
	l.mu.Lock()
	l.beat = l.now()
	l.mu.Unlock()
}

// encode is process()'s encoder for a remote job: it offers the opened
// source and waits for the upload.
func (l *lease) encode(ctx context.Context, input *os.File, out string, _ Probe, _, profile string, progress func(float64)) error {
	info, err := input.Stat()
	if err != nil {
		return err
	}
	l.mu.Lock()
	l.input, l.size, l.modified, l.out, l.progress = input, info.Size(), info.ModTime(), out, progress
	l.limit, l.tooBig = info.Size(), ErrNotSmaller
	if profile == Upscale {
		l.limit, l.tooBig = 2*info.Size(), ErrTooBig
	}
	l.mu.Unlock()
	close(l.ready)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-l.uploaded:
		return err
	}
}

// encoderViewLocked needs s.mu.
func (s *Service) encoderViewLocked() EncoderView {
	view := EncoderView{Name: s.state.Encoder.Name, PairedAt: s.state.Encoder.PairedAt, LastSeen: s.lastSeen}
	if s.lease != nil {
		view.Job = s.lease.job.ID
		s.lease.mu.Lock()
		view.Progress = s.lease.value
		s.lease.mu.Unlock()
	}
	return view
}

// Encoder returns the paired encoder, or ErrNoEncoder.
func (s *Service) Encoder() (EncoderView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Encoder == nil {
		return EncoderView{}, ErrNoEncoder
	}
	return s.encoderViewLocked(), nil
}

// StartPairing makes a one-time code, valid for 10 minutes. A new code
// replaces an old one.
func (s *Service) StartPairing() (Pairing, error) {
	_, fingerprint, err := s.RemoteCertificate()
	if err != nil {
		return Pairing{}, err
	}
	b := make([]byte, 10)
	if _, err := rand.Read(b); err != nil {
		return Pairing{}, err
	}
	code := make([]byte, len(b))
	for i, v := range b {
		code[i] = pairingAlphabet[int(v)%len(pairingAlphabet)]
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pairing = &pendingPairing{code: string(code), expires: s.now().Add(pairingValid)}
	return Pairing{Code: string(code), ExpiresAt: s.pairing.expires, Fingerprint: fingerprint, Port: RemotePort}, nil
}

// Pair trades a pairing code for a token. Only the token's hash is kept. A
// new pairing replaces the old encoder.
func (s *Service) Pair(code, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 || strings.ContainsFunc(name, unicode.IsControl) {
		return "", ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pairing
	if p == nil || s.now().After(p.expires) {
		s.pairing = nil
		return "", errors.New("no pairing code is active")
	}
	if subtle.ConstantTimeCompare([]byte(strings.ToUpper(code)), []byte(p.code)) != 1 {
		p.attempts++
		if p.attempts >= pairingAttempts {
			s.pairing = nil
		}
		return "", errors.New("wrong pairing code")
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := hex.EncodeToString(b)
	hash := sha256.Sum256([]byte(token))
	old := s.state.Encoder
	s.state.Encoder = &pairedEncoder{Name: name, TokenHash: hex.EncodeToString(hash[:]), PairedAt: s.now()}
	if err := s.save(); err != nil {
		s.state.Encoder = old
		return "", err
	}
	s.pairing = nil
	s.lastSeen = time.Time{}
	s.lastAsk = time.Time{}
	if s.lease != nil {
		s.lease.end(errLeaseReleased)
	}
	s.emit("shrink")
	s.RequestScan()
	return token, nil
}

// Unpair forgets the encoder. Its waiting jobs stay queued until it pairs
// again or they are sent to the local GPU.
func (s *Service) Unpair() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Encoder == nil {
		return ErrNoEncoder
	}
	old := s.state.Encoder
	s.state.Encoder = nil
	if err := s.save(); err != nil {
		s.state.Encoder = old
		return err
	}
	if s.lease != nil {
		s.lease.end(errLeaseReleased)
	}
	s.emit("shrink")
	s.RequestScan()
	return nil
}

// RunLocal sends a waiting remote job to the local GPU.
func (s *Service) RunLocal(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Upscaling needs the paired encoder's GPU, so those jobs stay with it.
	i := slices.IndexFunc(s.state.Jobs, func(j Job) bool {
		return j.ID == id && j.State == "queued" && j.Encoder == "remote" && !RemoteOnly(j.Profile)
	})
	if i < 0 {
		return ErrInvalid
	}
	s.state.Jobs[i].Encoder = "local"
	if err := s.save(); err != nil {
		s.state.Jobs[i].Encoder = "remote"
		return err
	}
	s.emit("shrink")
	signal(s.wake)
	return nil
}

// authorized checks the encoder's bearer token.
func (s *Service) authorized(r *http.Request) *pairedEncoder {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return nil
	}
	hash := sha256.Sum256([]byte(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Encoder == nil {
		return nil
	}
	want, err := hex.DecodeString(s.state.Encoder.TokenHash)
	if err != nil || subtle.ConstantTimeCompare(hash[:], want) != 1 {
		return nil
	}
	s.lastSeen = s.now()
	return s.state.Encoder
}

type capabilities struct {
	protocol int
	version  string
	profiles map[string]bool
}

func leaseCapabilities(h http.Header) (capabilities, error) {
	protocols := h.Values(remoteproto.HeaderProtocol)
	profiles := h.Values(remoteproto.HeaderProfiles)
	versions := h.Values(remoteproto.HeaderVersion)
	if len(protocols) == 0 && len(profiles) == 0 && len(versions) == 0 {
		// Keep the legacy list fixed when a future encoder adds a profile.
		return capabilities{profiles: map[string]bool{encode.Standard: true, encode.High: true, encode.Upscale: true}}, nil
	}
	n, err := strconv.Atoi(h.Get(remoteproto.HeaderProtocol))
	if len(protocols) != 1 || err != nil || n < 1 {
		return capabilities{}, errors.New("give one positive encoder protocol number")
	}
	if n > remoteproto.ProtocolVersion {
		return capabilities{}, fmt.Errorf("encoder protocol %d is too new for this worker (maximum %d). Update Video tools", n, remoteproto.ProtocolVersion)
	}
	if len(versions) > 1 {
		return capabilities{}, errors.New("give at most one encoder version")
	}
	version := h.Get(remoteproto.HeaderVersion)
	if len(version) > 256 || strings.ContainsFunc(version, unicode.IsControl) {
		return capabilities{}, errors.New("invalid encoder version")
	}
	c := capabilities{protocol: n, version: version, profiles: make(map[string]bool)}
	for _, list := range profiles {
		for profile := range strings.SplitSeq(list, ",") {
			if p := strings.TrimSpace(profile); ValidProfile(p) {
				c.profiles[p] = true
			}
		}
	}
	if len(c.profiles) == 0 {
		return capabilities{}, errors.New("give at least one known encoder profile")
	}
	return c, nil
}

// availableFor is how long after its last ask the paired encoder still
// counts as free. It asks once a minute while it waits.
const availableFor = 150 * time.Second

// encoderAvailableLocked reports whether the paired encoder can take local
// jobs: it works on a borrowed job or asked for work recently. An encoder
// that is in use, busy or off stops asking, and the local GPU takes over.
// A 4K or upscale job can run for hours, so the local GPU keeps going then.
func (s *Service) encoderAvailableLocked() bool {
	e := s.state.Encoder
	if e == nil || e.Protocol < 1 {
		return false
	}
	if s.lease != nil {
		return s.lease.job.Borrowed
	}
	return !s.lastAsk.IsZero() && s.now().Sub(s.lastAsk) < availableFor
}

func (s *Service) leaseLocked(paired *pairedEncoder, c capabilities) (RemoteJob, bool, error) {
	// Pairing can change between authentication and taking the queue lock.
	if paired == nil || paired != s.state.Encoder {
		return RemoteJob{}, false, ErrNoEncoder
	}
	if c.protocol > 0 {
		s.lastAsk, s.askProfiles = s.now(), c.profiles
	}
	i := -1
	borrow := false
	if s.lease == nil && !s.state.Paused {
		i = slices.IndexFunc(s.state.Jobs, func(j Job) bool {
			return j.State == "queued" && j.Encoder == "remote" && c.profiles[j.Profile]
		})
		// With no 4K job waiting, an encoder that names its protocol also
		// takes local jobs, so both GPUs work through the queue. A legacy
		// encoder stays on 4K jobs.
		if i < 0 && c.protocol > 0 {
			i = slices.IndexFunc(s.state.Jobs, func(j Job) bool {
				return j.State == "queued" && j.Encoder == "" && j.Profile != Upscale && c.profiles[j.Profile]
			})
			borrow = i >= 0
		}
	}
	changed := paired.Protocol != c.protocol || paired.Version != c.version
	if i < 0 && !changed {
		return RemoteJob{}, false, nil
	}
	// Save a new build even on an empty queue, but only once per change.
	oldProtocol, oldVersion := paired.Protocol, paired.Version
	paired.Protocol, paired.Version = c.protocol, c.version
	if i >= 0 {
		s.state.Jobs[i].State = "running"
		if borrow {
			s.state.Jobs[i].Encoder, s.state.Jobs[i].Borrowed = "remote", true
		}
	}
	if err := s.save(); err != nil {
		paired.Protocol, paired.Version = oldProtocol, oldVersion
		if i >= 0 {
			s.state.Jobs[i].State = "queued"
			s.state.Jobs[i].giveBack()
		}
		return RemoteJob{}, false, err
	}
	if i < 0 {
		return RemoteJob{}, false, nil
	}
	job := s.state.Jobs[i]
	parent := s.runCtx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancelCause(parent)
	l := &lease{job: job, ctx: ctx, cancel: cancel, ready: make(chan struct{}), uploaded: make(chan error, 1), now: s.now}
	l.beat = s.now()
	s.lease = l
	s.emit("shrink")
	go s.runRemote(l)
	return RemoteJob{ID: job.ID, Name: path.Base(job.Path), Kind: strings.Split(job.Path, "/")[0], Profile: job.Profile, SourceBytes: job.SourceBytes}, true, nil
}

func (s *Service) runRemote(l *lease) {
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		ticker := time.NewTicker(s.leaseCheck)
		defer ticker.Stop()
		for {
			select {
			case <-l.ctx.Done():
				return
			case <-ticker.C:
				l.mu.Lock()
				lost := !l.received && s.now().Sub(l.beat) > remoteLeaseTimeout
				l.mu.Unlock()
				if lost {
					l.cancel(errLeaseLost)
					return
				}
			}
		}
	}()
	result, err := s.process(l.ctx, l.job, l)
	cause := context.Cause(l.ctx)
	if l.ctx.Err() != nil && !errors.Is(cause, errLeaseCancelled) {
		// A lost or released lease waits for the encoder again.
		err = context.Canceled
		s.logf("shrink %s: back to waiting: %v", l.job.ID, cause)
	}
	l.cancel(errNoLease)
	<-watchDone
	s.mu.Lock()
	ctx := s.runCtx
	s.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	// The lease ends only after its outcome is saved, so the encoder can't
	// lease the same job while it is still being recorded.
	s.finish(ctx, l.job, result, err)
	s.mu.Lock()
	if s.lease == l {
		s.lease = nil
		if l.job.Borrowed {
			// The encoder asks again right after a job. Count the end as
			// an ask, so the local GPU doesn't take a job in between.
			s.lastAsk = s.now()
		}
	}
	s.mu.Unlock()
}

// currentLease returns the lease of job id, once its source is open.
func (s *Service) currentLease(ctx context.Context, id string) (*lease, error) {
	s.mu.Lock()
	l := s.lease
	s.mu.Unlock()
	if l == nil || l.job.ID != id {
		return nil, errNoLease
	}
	// An open source answers at once. Only a lease whose source is still
	// being opened waits, for at most 2 minutes.
	wait := time.NewTimer(remoteLeaseTimeout)
	defer wait.Stop()
	select {
	case <-l.ready:
	default:
		select {
		case <-l.ready:
		case <-l.ctx.Done():
			return nil, errNoLease
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-wait.C:
			return nil, errors.New("the source is not open yet")
		}
	}
	if l.ctx.Err() != nil {
		return nil, errNoLease
	}
	l.touch()
	return l, nil
}

// beatingReader keeps a lease alive while bytes move. extend moves the
// connection's deadline on, so a transfer that stalls for 2 minutes ends
// instead of hanging on to its goroutine and file.
type beatingReader struct {
	io.ReadSeeker
	l      *lease
	extend func()
	count  int64
}

func (b *beatingReader) Read(p []byte) (int, error) {
	if err := context.Cause(b.l.ctx); err != nil {
		return 0, err
	}
	n, err := b.ReadSeeker.Read(p)
	b.count += int64(n)
	if b.count >= 16<<20 {
		b.count = 0
		b.l.touch()
		if b.extend != nil {
			b.extend()
		}
	}
	return n, err
}

// receive writes the encoder's result to the staging file process() expects.
// There is one upload per lease: once a result is in, it is verified and no
// later upload can change it.
func (l *lease) receive(body io.Reader, extend func()) (int64, error) {
	l.mu.Lock()
	switch {
	case l.received:
		l.mu.Unlock()
		return 0, errResultIn
	case l.upload:
		l.mu.Unlock()
		return 0, errors.New("an upload is already running")
	}
	l.upload = true
	stage, base, out, limit, tooBig := l.stage, l.base, l.out, l.limit, l.tooBig
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.upload = false
		l.mu.Unlock()
	}()
	fd, err := unix.Openat(int(stage.Fd()), base, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o664)
	if err != nil {
		return 0, err
	}
	f := os.NewFile(uintptr(fd), out)
	reader := &beatingReader{ReadSeeker: readSeeker{io.LimitReader(body, limit+1)}, l: l, extend: extend}
	n, err := io.Copy(f, reader)
	if err == nil && n > limit {
		err = tooBig
	}
	if err == nil {
		err = f.Sync()
	}
	if err != nil {
		// Remove only this upload's file. If the lease ended meanwhile, a
		// later try at the job may own a new file with the same name.
		var mine, named unix.Stat_t
		if unix.Fstat(fd, &mine) == nil && unix.Fstatat(int(stage.Fd()), base, &named, unix.AT_SYMLINK_NOFOLLOW) == nil && mine.Ino == named.Ino && mine.Dev == named.Dev {
			unix.Unlinkat(int(stage.Fd()), base, 0)
		}
		f.Close()
		return n, err
	}
	if err := f.Close(); err != nil {
		return n, err
	}
	l.mu.Lock()
	if l.received || l.ctx.Err() != nil {
		l.mu.Unlock()
		return n, errNoLease
	}
	l.received = true
	l.mu.Unlock()
	l.uploaded <- nil
	return n, nil
}

// readSeeker lets beatingReader wrap a plain reader for uploads.
type readSeeker struct{ io.Reader }

func (readSeeker) Seek(int64, int) (int64, error) { return 0, errors.New("not seekable") }

// RemoteHandler serves the encoder on the LAN. Every route but pairing needs
// the encoder's token.
func (s *Service) RemoteHandler() http.Handler {
	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("POST "+remoteproto.PairPath, func(w http.ResponseWriter, r *http.Request) {
		var in remoteproto.PairRequest
		if s.readSmall(w, r, 1024, &in) != nil {
			http.Error(w, "give code and name", 400)
			return
		}
		token, err := s.Pair(in.Code, in.Name)
		if errors.Is(err, ErrInvalid) {
			http.Error(w, "give a name of at most 64 characters", 400)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), 403)
			return
		}
		writeJSON(w, 200, remoteproto.PairResponse{Token: token})
	})
	auth := func(next func(http.ResponseWriter, *http.Request, *pairedEncoder)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			paired := s.authorized(r)
			if paired == nil {
				http.Error(w, "not paired", 401)
				return
			}
			next(w, r, paired)
		}
	}
	mux.HandleFunc("POST "+remoteproto.LeasePath, auth(func(w http.ResponseWriter, r *http.Request, paired *pairedEncoder) {
		c, err := leaseCapabilities(r.Header)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		job, ok, err := s.leaseLocked(paired, c)
		s.mu.Unlock()
		switch {
		case errors.Is(err, ErrNoEncoder):
			http.Error(w, "not paired", 401)
		case err != nil:
			http.Error(w, err.Error(), 500)
		case !ok:
			w.WriteHeader(204)
		default:
			writeJSON(w, 200, job)
		}
	}))
	leased := func(next func(http.ResponseWriter, *http.Request, *lease)) http.HandlerFunc {
		return auth(func(w http.ResponseWriter, r *http.Request, _ *pairedEncoder) {
			id := r.PathValue("id")
			if !validID(id) {
				http.Error(w, "invalid job", 400)
				return
			}
			l, err := s.currentLease(r.Context(), id)
			if err != nil {
				http.Error(w, err.Error(), 410)
				return
			}
			next(w, r, l)
		})
	}
	mux.HandleFunc("GET "+remoteproto.SourcePath, leased(func(w http.ResponseWriter, r *http.Request, l *lease) {
		l.mu.Lock()
		section := io.NewSectionReader(l.input, 0, l.size)
		modified := l.modified
		l.mu.Unlock()
		rc := http.NewResponseController(w)
		extend := func() { rc.SetWriteDeadline(time.Now().Add(remoteLeaseTimeout)) }
		extend()
		defer rc.SetWriteDeadline(time.Time{})
		w.Header().Set("Content-Type", "video/x-matroska")
		http.ServeContent(w, r, "", modified, &beatingReader{ReadSeeker: section, l: l, extend: extend})
	}))
	mux.HandleFunc("PUT "+remoteproto.ResultPath, leased(func(w http.ResponseWriter, r *http.Request, l *lease) {
		l.mu.Lock()
		limit, tooBig := l.limit, l.tooBig
		l.mu.Unlock()
		if r.ContentLength > limit {
			http.Error(w, tooBig.Error(), 413)
			return
		}
		rc := http.NewResponseController(w)
		extend := func() { rc.SetReadDeadline(time.Now().Add(remoteLeaseTimeout)) }
		extend()
		defer rc.SetReadDeadline(time.Time{})
		if _, err := l.receive(r.Body, extend); err != nil {
			code := 500
			switch {
			case errors.Is(err, ErrNotSmaller), errors.Is(err, ErrTooBig):
				code = 413
			case errors.Is(err, errResultIn):
				code = 409
			case errors.Is(err, errNoLease):
				code = 410
			}
			http.Error(w, err.Error(), code)
			return
		}
		w.WriteHeader(204)
	}))
	mux.HandleFunc("POST "+remoteproto.ProgressPath, leased(func(w http.ResponseWriter, r *http.Request, l *lease) {
		var in remoteproto.ProgressRequest
		if s.readSmall(w, r, 256, &in) != nil || in.Progress < 0 || in.Progress > 1 {
			http.Error(w, "give progress from 0 to 1", 400)
			return
		}
		l.mu.Lock()
		l.value = in.Progress
		progress := l.progress
		l.mu.Unlock()
		if progress != nil {
			progress(min(in.Progress, 0.99))
		}
		w.WriteHeader(204)
	}))
	// fail ends a job the encoder can't finish, so it is not offered again
	// and again. A result that is not 10% smaller counts as not smaller.
	mux.HandleFunc("POST "+remoteproto.FailPath, leased(func(w http.ResponseWriter, r *http.Request, l *lease) {
		var in remoteproto.FailRequest
		if s.readSmall(w, r, 2048, &in) != nil {
			http.Error(w, "give error or notSmaller", 400)
			return
		}
		err := ErrNotSmaller
		if !in.NotSmaller {
			message := strings.TrimSpace(strings.Map(func(r rune) rune {
				if unicode.IsControl(r) {
					return ' '
				}
				return r
			}, in.Error))
			if message == "" || len(message) > 500 {
				http.Error(w, "give an error of at most 500 characters", 400)
				return
			}
			err = fmt.Errorf("remote encoder: %s", message)
		}
		l.mu.Lock()
		if l.received || l.upload {
			l.mu.Unlock()
			http.Error(w, "the result is already in", 409)
			return
		}
		l.received = true
		l.mu.Unlock()
		l.uploaded <- err
		w.WriteHeader(204)
	}))
	mux.HandleFunc("POST "+remoteproto.ReleasePath, leased(func(w http.ResponseWriter, r *http.Request, l *lease) {
		if !l.end(errLeaseReleased) {
			http.Error(w, "the result is already in", 409)
			return
		}
		w.WriteHeader(204)
	}))
	return mux
}

// readSmall reads a small JSON body within the request deadline, then lifts
// the deadline again. A read deadline left on the connection fires later in
// the server's background read, which cancels the connection's context and
// fails every later request on it with "context canceled" (Go 1.27
// net/http, seen on the home PC on 3 December 2026). Headers stay limited by
// the server's ReadHeaderTimeout.
func (s *Service) readSmall(w http.ResponseWriter, r *http.Request, limit int64, v any) error {
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Now().Add(s.requestDeadline))
	defer rc.SetReadDeadline(time.Time{})
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(v)
}

// RemoteCertificate loads the worker's TLS certificate, or makes a
// self-signed one. The encoder pins its SHA-256 fingerprint when it pairs,
// so no certificate authority is involved.
func (s *Service) RemoteCertificate() (tls.Certificate, string, error) {
	file := filepath.Join(s.Dir, "remote-tls.pem")
	data, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		data, err = newRemoteCertificate()
		if err == nil {
			err = writeFileSynced(file, data)
		}
	}
	if err != nil {
		return tls.Certificate{}, "", err
	}
	cert, err := tls.X509KeyPair(data, data)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("remote certificate: %w", err)
	}
	sum := sha256.Sum256(cert.Certificate[0])
	return cert, hex.EncodeToString(sum[:]), nil
}

func newRemoteCertificate() ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "iglo-video-tools"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.AddDate(20, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	out := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return append(out, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})...), nil
}

// writeFileSynced writes a file whole or not at all, so a crash can't leave a
// torn certificate that stops the worker from starting.
func writeFileSynced(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
