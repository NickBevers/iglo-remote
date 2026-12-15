package shrink

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// uhd makes a probe 4K.
func uhd(p Probe) Probe {
	p.Streams[0].Width, p.Streams[0].Height = 3840, 2160
	return p
}

// remoteFixture is a library with one 4K file and a paired encoder behind a
// TLS listener.
type remoteFixture struct {
	s      *Service
	p      string
	srv    *httptest.Server
	token  string
	client *http.Client
	clock  *fakeClock
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}
func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newRemoteFixture(t *testing.T) *remoteFixture {
	t.Helper()
	s, p := fixture(t)
	s.Inspect = func(_ context.Context, f *os.File) (Probe, error) {
		info, _ := f.Stat()
		if info.Size() < 400000000 {
			return uhd(resultProbe()), nil
		}
		return uhd(sourceProbe()), nil
	}
	clock := &fakeClock{now: time.Now()}
	s.now = clock.Now
	s.leaseCheck = 10 * time.Millisecond
	cleanupLease(t, s)
	s.mu.Lock()
	s.state.Cache = map[string]cached{}
	s.mu.Unlock()
	if err := s.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f := s.files[p]; f.Status != "skipped" || f.Reason != "4K, not shrunk yet" {
		t.Fatalf("unpaired 4K file: %+v", f)
	}
	srv := httptest.NewTLSServer(s.RemoteHandler())
	t.Cleanup(srv.Close)
	f := &remoteFixture{s: s, p: p, srv: srv, client: srv.Client(), clock: clock}
	pairing, err := s.StartPairing()
	if err != nil {
		t.Fatal(err)
	}
	var out struct{ Token string }
	if code := f.call(t, "POST", "/remote/pair", map[string]string{"code": pairing.Code, "name": "home PC"}, &out); code != 200 || out.Token == "" {
		t.Fatalf("pair: %d", code)
	}
	f.token = out.Token
	if err := s.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if file := s.files[p]; file.Status != "ready" || file.Encoder != "remote" {
		t.Fatalf("paired 4K file: %+v", file)
	}
	return f
}

func cleanupLease(t *testing.T, s *Service) {
	t.Helper()
	// End a lease before the temp folders go, so its last save is done.
	t.Cleanup(func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			s.mu.Lock()
			l := s.lease
			s.mu.Unlock()
			if l == nil {
				return
			}
			l.cancel(errLeaseReleased)
			time.Sleep(5 * time.Millisecond)
		}
		t.Error("a lease did not end")
	})
}

func (f *remoteFixture) call(t *testing.T, method, path string, body any, out any) int {
	t.Helper()
	var reader io.Reader
	switch b := body.(type) {
	case nil:
	case io.Reader:
		reader = b
	default:
		data, _ := json.Marshal(b)
		reader = bytes.NewReader(data)
	}
	req, _ := http.NewRequest(method, f.srv.URL+path, reader)
	if f.token != "" {
		req.Header.Set("Authorization", "Bearer "+f.token)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode < 300 {
		if w, ok := out.(io.Writer); ok {
			io.Copy(w, resp.Body)
		} else {
			json.NewDecoder(resp.Body).Decode(out)
		}
	}
	return resp.StatusCode
}

// lease asks for work until it gets a job.
func (f *remoteFixture) lease(t *testing.T) RemoteJob {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var leased RemoteJob
		if code := f.call(t, "POST", "/remote/lease", nil, &leased); code == 200 {
			return leased
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("no lease")
	return RemoteJob{}
}

func (f *remoteFixture) job(t *testing.T) Job {
	t.Helper()
	return f.s.Status().Jobs[0]
}

func (f *remoteFixture) waitState(t *testing.T, state string) Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if j := f.job(t); j.State == state {
			return j
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("job stayed %+v", f.job(t))
	return Job{}
}

func TestRemoteJobEndToEnd(t *testing.T) {
	f := newRemoteFixture(t)
	job := submit(t, f.s, f.p)
	if job.Encoder != "remote" {
		t.Fatalf("4K job encoder = %q", job.Encoder)
	}
	f.s.Settings(false)
	// The local lane leaves a remote job alone.
	if f.s.step(context.Background()) {
		t.Fatal("local lane took the remote job")
	}
	var leased RemoteJob
	if code := f.call(t, "POST", "/remote/lease", nil, &leased); code != 200 || leased.ID != job.ID || leased.Kind != "anime" || leased.Profile != "standard" || leased.Name != "a.mkv" || leased.SourceBytes != 400000000 {
		t.Fatalf("lease: %d %+v", code, leased)
	}
	// One lease at a time.
	if code := f.call(t, "POST", "/remote/lease", nil, nil); code != 204 {
		t.Fatalf("second lease: %d", code)
	}
	// The source can be fetched in ranges, so a download can resume.
	req, _ := http.NewRequest("GET", f.srv.URL+"/remote/jobs/"+job.ID+"/source", nil)
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Range", "bytes=0-22")
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	head, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 206 || string(head) != "original library source" {
		t.Fatalf("source range: %d %q", resp.StatusCode, head)
	}
	if code := f.call(t, "POST", "/remote/jobs/"+job.ID+"/progress", map[string]float64{"progress": 0.5}, nil); code != 204 {
		t.Fatalf("progress: %d", code)
	}
	if view, _ := f.s.Encoder(); view.Job != job.ID || view.Progress != 0.5 || view.LastSeen.IsZero() {
		t.Fatalf("encoder view: %+v", view)
	}
	result := io.MultiReader(strings.NewReader("encoded library result"), io.LimitReader(zeros{}, 40000000-22))
	if code := f.call(t, "PUT", "/remote/jobs/"+job.ID+"/result", result, nil); code != 204 {
		t.Fatalf("upload: %d", code)
	}
	done := f.waitState(t, "done")
	if done.SavedBytes != 360000000 {
		t.Fatalf("done job: %+v", done)
	}
	data, _ := os.ReadFile(filepath.Join(f.s.Root, f.p))
	if len(data) != 40000000 || !strings.HasPrefix(string(data), "encoded library result") {
		t.Fatal("original not replaced by the upload")
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestRemoteLeaseLostGoesBackToWaiting(t *testing.T) {
	f := newRemoteFixture(t)
	job := submit(t, f.s, f.p)
	f.s.Settings(false)
	if code := f.call(t, "POST", "/remote/lease", nil, nil); code != 200 {
		t.Fatalf("lease: %d", code)
	}
	f.waitState(t, "running")
	f.clock.Add(remoteLeaseTimeout + time.Second)
	f.waitState(t, "queued")
	if code := f.call(t, "POST", "/remote/jobs/"+job.ID+"/progress", map[string]float64{"progress": 0.1}, nil); code != 410 {
		t.Fatalf("progress after loss: %d", code)
	}
	// The encoder can lease it again once the old lease has closed.
	if leased := f.lease(t); leased.ID != job.ID {
		t.Fatalf("lease again: %+v", leased)
	}
}

func TestRemoteReleaseAndCancel(t *testing.T) {
	f := newRemoteFixture(t)
	job := submit(t, f.s, f.p)
	f.s.Settings(false)
	f.call(t, "POST", "/remote/lease", nil, nil)
	f.waitState(t, "running")
	if code := f.call(t, "POST", "/remote/jobs/"+job.ID+"/release", nil, nil); code != 204 {
		t.Fatalf("release: %d", code)
	}
	f.waitState(t, "queued")
	f.lease(t)
	f.waitState(t, "running")
	if err := f.s.Cancel(job.ID); err != nil {
		t.Fatal(err)
	}
	f.waitState(t, "cancelled")
	if code := f.call(t, "POST", "/remote/lease", nil, nil); code != 204 {
		t.Fatalf("lease after cancel: %d", code)
	}
}

func TestRemoteRefusesALargerResult(t *testing.T) {
	f := newRemoteFixture(t)
	job := submit(t, f.s, f.p)
	f.s.Settings(false)
	f.call(t, "POST", "/remote/lease", nil, nil)
	f.waitState(t, "running")
	if code := f.call(t, "PUT", "/remote/jobs/"+job.ID+"/result", io.LimitReader(zeros{}, 400000001), nil); code != 413 {
		t.Fatalf("oversized upload: %d", code)
	}
	if j := f.job(t); j.State != "running" {
		t.Fatalf("job after refused upload: %+v", j)
	}
	data, _ := os.ReadFile(filepath.Join(f.s.Root, f.p))
	if !strings.HasPrefix(string(data), "original library source") {
		t.Fatal("original changed")
	}
}

func TestRemoteAuthAndPairing(t *testing.T) {
	f := newRemoteFixture(t)
	token := f.token
	f.token = "0000"
	if code := f.call(t, "POST", "/remote/lease", nil, nil); code != 401 {
		t.Fatalf("bad token: %d", code)
	}
	f.token = ""
	if code := f.call(t, "POST", "/remote/lease", nil, nil); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	// Five wrong codes end a pairing, even if the sixth is right.
	pairing, _ := f.s.StartPairing()
	for range pairingAttempts {
		if code := f.call(t, "POST", "/remote/pair", map[string]string{"code": "WRONGCODE1", "name": "x"}, nil); code != 403 {
			t.Fatalf("wrong code: %d", code)
		}
	}
	if code := f.call(t, "POST", "/remote/pair", map[string]string{"code": pairing.Code, "name": "x"}, nil); code != 403 {
		t.Fatalf("code after five misses: %d", code)
	}
	// An expired code is refused.
	pairing, _ = f.s.StartPairing()
	f.clock.Add(pairingValid + time.Second)
	if code := f.call(t, "POST", "/remote/pair", map[string]string{"code": pairing.Code, "name": "x"}, nil); code != 403 {
		t.Fatalf("expired code: %d", code)
	}
	// The old token still works, and only a hash of it is saved.
	f.token = token
	if code := f.call(t, "POST", "/remote/lease", nil, nil); code != 204 {
		t.Fatalf("paired token: %d", code)
	}
	saved, _ := os.ReadFile(filepath.Join(f.s.Dir, "queue.json"))
	if strings.Contains(string(saved), token) {
		t.Fatal("token saved in clear")
	}
}

func TestRunLocalAndUnpair(t *testing.T) {
	f := newRemoteFixture(t)
	job := submit(t, f.s, f.p)
	if err := f.s.RunLocal(job.ID); err != nil {
		t.Fatal(err)
	}
	f.s.Settings(false)
	if !f.s.step(context.Background()) {
		t.Fatal("local lane did not take the job sent to it")
	}
	if j := f.job(t); j.State != "done" || j.Encoder != "local" {
		t.Fatalf("local 4K job: %+v", j)
	}
	if err := f.s.Unpair(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Encoder(); err == nil {
		t.Fatal("encoder still paired")
	}
	if code := f.call(t, "POST", "/remote/lease", nil, nil); code != 401 {
		t.Fatalf("lease after unpair: %d", code)
	}
}

func TestRemoteCertificateIsKept(t *testing.T) {
	s, _ := fixture(t)
	cert, fingerprint, err := s.RemoteCertificate()
	if err != nil || len(fingerprint) != 64 {
		t.Fatalf("certificate: %v %q", err, fingerprint)
	}
	again, fingerprint2, err := s.RemoteCertificate()
	if err != nil || fingerprint2 != fingerprint || !bytes.Equal(again.Certificate[0], cert.Certificate[0]) {
		t.Fatal("certificate changed between loads")
	}
	info, _ := os.Stat(filepath.Join(s.Dir, "remote-tls.pem"))
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode %v", info.Mode())
	}
	_ = tls.Certificate{}
}

func TestRemoteFailEndsTheJob(t *testing.T) {
	for _, tc := range []struct {
		body  map[string]any
		state string
	}{
		{map[string]any{"error": "ffmpeg failed: exit status 1"}, "failed"},
		{map[string]any{"notSmaller": true}, "not-smaller"},
	} {
		f := newRemoteFixture(t)
		job := submit(t, f.s, f.p)
		f.s.Settings(false)
		f.lease(t)
		f.waitState(t, "running")
		if code := f.call(t, "POST", "/remote/jobs/"+job.ID+"/fail", tc.body, nil); code != 204 {
			t.Fatalf("fail: %d", code)
		}
		got := f.waitState(t, tc.state)
		if tc.state == "failed" && got.Error != "remote encoder: ffmpeg failed: exit status 1" {
			t.Fatalf("error = %q", got.Error)
		}
		// It is not offered again.
		if code := f.call(t, "POST", "/remote/lease", nil, nil); code != 204 {
			t.Fatalf("lease after fail: %d", code)
		}
		data, _ := os.ReadFile(filepath.Join(f.s.Root, f.p))
		if !strings.HasPrefix(string(data), "original library source") {
			t.Fatal("original changed")
		}
	}
}

func uploadResult(prefix string) io.Reader {
	return io.MultiReader(strings.NewReader(prefix), io.LimitReader(zeros{}, 40000000-int64(len(prefix))))
}

// Once a result is in, a second upload can't replace the verified file.
func TestRemoteSecondUploadIsRefused(t *testing.T) {
	f := newRemoteFixture(t)
	job := submit(t, f.s, f.p)
	var second atomic.Int32
	f.s.checkpoint = func(name string) {
		if name == "result-closed" {
			second.Store(int32(f.call(t, "PUT", "/remote/jobs/"+job.ID+"/result", uploadResult("second upload"), nil)))
		}
	}
	f.s.Settings(false)
	f.lease(t)
	f.waitState(t, "running")
	if code := f.call(t, "PUT", "/remote/jobs/"+job.ID+"/result", uploadResult("first upload"), nil); code != 204 {
		t.Fatalf("upload: %d", code)
	}
	f.waitState(t, "done")
	if second.Load() != 409 {
		t.Fatalf("second upload: %d", second.Load())
	}
	data, _ := os.ReadFile(filepath.Join(f.s.Root, f.p))
	if !strings.HasPrefix(string(data), "first upload") {
		t.Fatalf("installed %q", data[:13])
	}
}

// Pausing or unpairing stops new leases, but a result that is in finishes.
func TestRemoteResultFinishesAfterPauseAndUnpair(t *testing.T) {
	f := newRemoteFixture(t)
	job := submit(t, f.s, f.p)
	f.s.checkpoint = func(name string) {
		if name == "encoded" {
			f.s.Settings(true)
			f.s.Unpair()
		}
	}
	f.s.Settings(false)
	f.lease(t)
	f.waitState(t, "running")
	if code := f.call(t, "PUT", "/remote/jobs/"+job.ID+"/result", uploadResult("remote result"), nil); code != 204 {
		t.Fatalf("upload: %d", code)
	}
	f.waitState(t, "done")
}

// A failed upload removes only its own file, not one a later try made under
// the same name.
func TestFailedUploadKeepsANewerFile(t *testing.T) {
	stage := t.TempDir()
	dir, err := os.Open(stage)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	l := &lease{ctx: ctx, cancel: cancel, uploaded: make(chan error, 1), now: time.Now, size: 1 << 20, stage: dir, base: "iglo-x.mkv", out: filepath.Join(stage, "iglo-x.mkv")}
	body := readerFunc(func(p []byte) (int, error) {
		// Meanwhile the lease ended and a new try made its own file.
		os.Remove(filepath.Join(stage, "iglo-x.mkv"))
		os.WriteFile(filepath.Join(stage, "iglo-x.mkv"), []byte("newer try"), 0o600)
		return 0, io.ErrUnexpectedEOF
	})
	if _, err := l.receive(body, nil); err == nil {
		t.Fatal("broken upload accepted")
	}
	data, err := os.ReadFile(filepath.Join(stage, "iglo-x.mkv"))
	if err != nil || string(data) != "newer try" {
		t.Fatalf("newer file: %q %v", data, err)
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// A download that takes longer than the small-request deadline must not
// spoil the connection for the progress reports that follow on it. On the
// home PC on 3 December 2026 they got "context canceled" after an 8 GB
// download, and the job went back to waiting again and again.
func TestSlowDownloadKeepsTheConnectionUsable(t *testing.T) {
	f := newRemoteFixture(t)
	f.s.requestDeadline = 200 * time.Millisecond
	job := submit(t, f.s, f.p)
	f.s.Settings(false)
	f.lease(t)
	f.waitState(t, "running")
	// One connection for everything, like the encoder's keep-alive pool.
	transport := f.srv.Client().Transport.(*http.Transport).Clone()
	transport.MaxConnsPerHost = 1
	f.client = &http.Client{Transport: transport}
	req, _ := http.NewRequest("GET", f.srv.URL+"/remote/jobs/"+job.ID+"/source", nil)
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Range", "bytes=0-1048575")
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64<<10)
	for {
		time.Sleep(50 * time.Millisecond) // a slow reader: 1 MB in about 0.8 s
		if _, err := resp.Body.Read(buf); err != nil {
			break
		}
	}
	resp.Body.Close()
	for i := range 3 {
		if code := f.call(t, "POST", "/remote/jobs/"+job.ID+"/progress", map[string]float64{"progress": 0.1}, nil); code != 204 {
			t.Fatalf("progress %d after a slow download: %d", i, code)
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// A client that trickles a small body still gets cut off.
func TestSlowSmallBodyIsCutOff(t *testing.T) {
	f := newRemoteFixture(t)
	f.s.requestDeadline = 200 * time.Millisecond
	body := readerFunc(func(p []byte) (int, error) {
		time.Sleep(400 * time.Millisecond)
		return copy(p, `{"code":`), nil
	})
	if code := f.call(t, "POST", "/remote/pair", io.LimitReader(body, 64), nil); code != 400 {
		t.Fatalf("trickled pairing: %d", code)
	}
}

func TestRemoteCompletionDuringLibraryScan(t *testing.T) {
	f := newRemoteFixture(t)
	job := submit(t, f.s, f.p)
	f.s.Settings(false)
	verified, install := make(chan struct{}), make(chan struct{})
	scanning, publish := make(chan struct{}), make(chan struct{})
	unblockInstall := sync.OnceFunc(func() { close(install) })
	unblockPublish := sync.OnceFunc(func() { close(publish) })
	defer unblockInstall()
	defer unblockPublish()
	f.s.checkpoint = func(point string) {
		if point == "result-verified" {
			close(verified)
			<-install
		}
	}
	// The scan visits the original before probing a later library entry.
	const extra = "series/Later/episode.mkv"
	writeSource(t, f.s.Root, extra)
	originalInspect := f.s.Inspect
	var once sync.Once
	f.s.Inspect = func(ctx context.Context, file *os.File) (Probe, error) {
		if file.Name() == extra {
			once.Do(func() {
				close(scanning)
				<-publish
			})
		}
		return originalInspect(ctx, file)
	}
	wait := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for overlap")
		}
	}
	f.lease(t)
	payload := io.LimitReader(zeros{}, 40000000)
	if code := f.call(t, "PUT", "/remote/jobs/"+job.ID+"/result", payload, nil); code != 204 {
		t.Fatalf("upload: %d", code)
	}
	wait(verified)
	scanned := make(chan error, 1)
	go func() { scanned <- f.s.Scan(t.Context()) }()
	wait(scanning)
	unblockInstall()
	done := f.waitState(t, "done")
	unblockPublish()
	if err := <-scanned; err != nil {
		t.Fatal(err)
	}
	restart, err := New(f.s.Dir, f.s.Root)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(f.s.Root, f.p))
	if err != nil {
		t.Fatal(err)
	}
	entry := restart.state.Cache[f.p]
	if !entry.Done || entry.Profile != job.Profile || !entry.identity().same(identifyFile(info)) || done.ResultBytes != info.Size() {
		t.Fatal(entry, done, info)
	}
}
