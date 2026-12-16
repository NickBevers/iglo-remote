package shrink

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// borrowQueue pairs an encoder and queues one 1080p job for the local GPU,
// plus a 4K job when with4K is set.
func borrowQueue(t *testing.T, with4K bool) (*Service, *fakeClock, string, Job) {
	t.Helper()
	s, small := fixture(t)
	clock := &fakeClock{now: time.Now()}
	s.now = clock.Now
	s.leaseCheck = 10 * time.Millisecond
	cleanupLease(t, s)
	pairing, err := s.StartPairing()
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.Pair(pairing.Code, "Test PC")
	if err != nil {
		t.Fatal(err)
	}
	const hd, uhdPath = "series/Show/hd.mkv", "series/Show/uhd.mkv"
	writeSource(t, s.Root, hd)
	writeSource(t, s.Root, uhdPath)
	s.state.Cache = map[string]cached{}
	s.Inspect = func(_ context.Context, file *os.File) (Probe, error) {
		switch {
		case file.Name() == small:
			return shortSource(), nil
		case strings.HasSuffix(file.Name(), "uhd.mkv"):
			return uhd(sourceProbe()), nil
		}
		return sourceProbe(), nil
	}
	if err := s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	local := submitPath(t, s, hd)
	if local.Encoder != "" {
		t.Fatalf("1080p job: %+v", local)
	}
	if with4K {
		if job := submitPath(t, s, uhdPath); job.Encoder != "remote" {
			t.Fatalf("4K job: %+v", job)
		}
	}
	if err := s.Settings(false); err != nil {
		t.Fatal(err)
	}
	return s, clock, token, local
}

func submitPath(t *testing.T, s *Service, p string) Job {
	t.Helper()
	jobs, err := s.Submit(Input{Paths: []string{p}, Profile: "high", Confirm: "replace-originals"})
	if err != nil || len(jobs) != 1 {
		t.Fatalf("submit %s: %v %v", p, jobs, err)
	}
	return jobs[0]
}

func jobByID(t *testing.T, s *Service, id string) Job {
	t.Helper()
	for _, j := range s.Status().Jobs {
		if j.ID == id {
			return j
		}
	}
	t.Fatalf("no job %s", id)
	return Job{}
}

func TestLeaseBorrowsLocalJob(t *testing.T) {
	s, _, token, local := borrowQueue(t, false)
	w := requestLease(s, token, "1", "standard,high")
	var leased RemoteJob
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &leased) != nil || leased.ID != local.ID {
		t.Fatalf("lease: %d %s", w.Code, w.Body)
	}
	if j := jobByID(t, s, local.ID); j.State != "running" || j.Encoder != "remote" || !j.Borrowed {
		t.Fatalf("borrowed job: %+v", j)
	}
}

func TestLeaseTakes4KBeforeLocalJob(t *testing.T) {
	s, _, token, local := borrowQueue(t, true)
	w := requestLease(s, token, "1", "standard,high")
	var leased RemoteJob
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &leased) != nil || leased.ID == local.ID {
		t.Fatalf("lease: %d %s", w.Code, w.Body)
	}
	if j := jobByID(t, s, local.ID); j.State != "queued" || j.Encoder != "" || j.Borrowed {
		t.Fatalf("local job: %+v", j)
	}
}

func TestLegacyEncoderLeavesLocalJobs(t *testing.T) {
	s, _, token, local := borrowQueue(t, false)
	if w := requestLease(s, token, "", ""); w.Code != 204 {
		t.Fatalf("legacy lease: %d %s", w.Code, w.Body)
	}
	if j := jobByID(t, s, local.ID); j.State != "queued" || j.Encoder != "" {
		t.Fatalf("local job: %+v", j)
	}
}

func TestLeaseLeavesLocalJobsOfOtherProfiles(t *testing.T) {
	s, _, token, local := borrowQueue(t, false)
	if w := requestLease(s, token, "1", "standard"); w.Code != 204 {
		t.Fatalf("lease: %d %s", w.Code, w.Body)
	}
	if j := jobByID(t, s, local.ID); j.State != "queued" || j.Encoder != "" {
		t.Fatalf("local job: %+v", j)
	}
}

func TestLostBorrowedJobGoesBackToLocalQueue(t *testing.T) {
	s, clock, token, local := borrowQueue(t, false)
	if w := requestLease(s, token, "1", "standard,high"); w.Code != 200 {
		t.Fatalf("lease: %d %s", w.Code, w.Body)
	}
	clock.Add(remoteLeaseTimeout + time.Second)
	deadline := time.Now().Add(5 * time.Second)
	for {
		j := jobByID(t, s, local.ID)
		if j.State == "queued" {
			if j.Encoder != "" || j.Borrowed {
				t.Fatalf("returned job: %+v", j)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job never came back: %+v", j)
		}
		time.Sleep(5 * time.Millisecond)
	}
	// A legacy encoder no longer sees it.
	if w := requestLease(s, token, "", ""); w.Code != 204 {
		t.Fatalf("legacy lease after return: %d %s", w.Code, w.Body)
	}
}

func TestBorrowedJobIsLocalAfterRestart(t *testing.T) {
	s, _, token, local := borrowQueue(t, false)
	if w := requestLease(s, token, "1", "standard,high"); w.Code != 200 {
		t.Fatalf("lease: %d %s", w.Code, w.Body)
	}
	restarted, err := New(s.Dir, s.Root)
	if err != nil {
		t.Fatal(err)
	}
	if j := jobByID(t, restarted, local.ID); j.State != "queued" || j.Encoder != "" || j.Borrowed {
		t.Fatalf("job after restart: %+v", j)
	}
}

func postFail(t *testing.T, s *Service, token, id, body string) {
	t.Helper()
	req := httptest.NewRequest("POST", "/remote/jobs/"+id+"/fail", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.RemoteHandler().ServeHTTP(w, req)
	if w.Code != 204 {
		t.Fatalf("fail: %d %s", w.Code, w.Body)
	}
}

func waitJob(t *testing.T, s *Service, id string, done func(Job) bool) Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		j := jobByID(t, s, id)
		if done(j) {
			return j
		}
		if time.Now().After(deadline) {
			t.Fatalf("job never settled: %+v", j)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestFailedBorrowedJobGetsALocalTry(t *testing.T) {
	for name, body := range map[string]string{"failed": `{"error":"nvenc broke"}`, "not smaller": `{"notSmaller":true}`} {
		t.Run(name, func(t *testing.T) {
			s, _, token, local := borrowQueue(t, false)
			if w := requestLease(s, token, "1", "standard,high"); w.Code != 200 {
				t.Fatalf("lease: %d %s", w.Code, w.Body)
			}
			postFail(t, s, token, local.ID, body)
			j := waitJob(t, s, local.ID, func(j Job) bool { return j.State != "running" })
			if j.State != "queued" || j.Encoder != "local" || j.Borrowed || j.Error != "" || !j.FinishedAt.IsZero() {
				t.Fatalf("job after the PC failed it: %+v", j)
			}
			// The PC doesn't borrow it a second time.
			if w := requestLease(s, token, "1", "standard,high"); w.Code != 204 {
				t.Fatalf("second lease: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestCancelBorrowedJob(t *testing.T) {
	s, _, token, local := borrowQueue(t, false)
	if w := requestLease(s, token, "1", "standard,high"); w.Code != 200 {
		t.Fatalf("lease: %d %s", w.Code, w.Body)
	}
	if err := s.Cancel(local.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if j := jobByID(t, s, local.ID); j.State != "cancelled" {
		t.Fatalf("cancelled job: %+v", j)
	}
	if w := requestLease(s, token, "1", "standard,high"); w.Code != 204 {
		t.Fatalf("lease after cancel: %d %s", w.Code, w.Body)
	}
}

func TestBorrowRollsBackWhenSaveFails(t *testing.T) {
	s, _, token, local := borrowQueue(t, false)
	s.saveFault = func() error { return errors.New("disk full") }
	if w := requestLease(s, token, "1", "standard,high"); w.Code < 500 {
		t.Fatalf("lease with a failing save: %d %s", w.Code, w.Body)
	}
	s.saveFault = nil
	if j := jobByID(t, s, local.ID); j.State != "queued" || j.Encoder != "" || j.Borrowed {
		t.Fatalf("job after a failed save: %+v", j)
	}
}
