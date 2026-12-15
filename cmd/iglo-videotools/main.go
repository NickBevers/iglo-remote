package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/NickBevers/iglo-remote/importer"
	"github.com/NickBevers/iglo-remote/shrink"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	service, err := importer.New("/var/lib/iglo-videotools/worker", "/data/inbox", "/data/videos/home-videos")
	if err != nil {
		log.Fatal(err)
	}
	service.AdmissionDir = "/var/lib/iglo-videotools/admission"
	library, err := shrink.New("/var/lib/iglo-videotools/worker/shrink", "/data/videos")
	if err != nil {
		log.Fatal(err)
	}
	library.AdmissionDir = service.AdmissionDir
	encoder := shrink.NewEncoder()
	encoder.DetectGPU(ctx)
	library.Inspect, library.Encode = encoder.Probe, encoder.Encode
	gate := make(chan struct{}, 1)
	library.Gate = gate
	convert := service.Execute
	service.Execute = func(ctx context.Context, source, stage, profile string) (string, error) {
		select {
		case gate <- struct{}{}:
			defer func() { <-gate }()
		case <-ctx.Done():
			return "", ctx.Err()
		}
		return convert(ctx, source, stage, profile)
	}
	service.LibraryShrink = library
	go library.Run(ctx)
	go service.Run(ctx)
	server := &http.Server{Addr: "127.0.0.1:8789", Handler: service.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	// The paired remote encoder reaches the worker on the LAN, over TLS with
	// a self-signed certificate it pinned when it paired. Uploads of 4K
	// results take minutes, so each transfer moves its own deadline on.
	cert, _, err := library.RemoteCertificate()
	if err != nil {
		log.Fatal(err)
	}
	listener, err := remoteListener()
	if err != nil {
		log.Fatal(err)
	}
	remote := &http.Server{
		Handler:           library.RemoteHandler(),
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13},
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	go func() {
		if err := remote.ServeTLS(listener, "", ""); err != nil && err != http.ErrServerClosed {
			log.Printf("remote encoder listener: %v", err)
		}
	}()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		server.Shutdown(shutdown)
		remote.Shutdown(shutdown)
	}()
	if err = server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

// remoteListener takes port 8790 from systemd's iglo-videotools-remote.socket. Its
// access list lets the LAN in, while this worker and FFmpeg keep localhost
// only (systemd 257, systemd.resource-control(5), checked 3 December 2026).
// Without the socket it listens itself, and the unit's localhost-only list
// then keeps the LAN out.
func remoteListener() (net.Listener, error) {
	if os.Getenv("LISTEN_PID") == strconv.Itoa(os.Getpid()) {
		if n, _ := strconv.Atoi(os.Getenv("LISTEN_FDS")); n >= 1 {
			os.Unsetenv("LISTEN_PID")
			os.Unsetenv("LISTEN_FDS")
			os.Unsetenv("LISTEN_FDNAMES")
			f := os.NewFile(3, "iglo-videotools-remote.socket")
			defer f.Close()
			return net.FileListener(f)
		}
	}
	return net.Listen("tcp", fmt.Sprintf(":%d", shrink.RemotePort))
}
