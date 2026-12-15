# iglo-remote

<img src="docs/logo/iglo-remote-icon.svg" alt="The Iglo Remote logo" width="96">

This Go module runs video jobs for [Iglo-OS](https://github.com/NickBevers/iglo-os).

* [`iglo-videotools`](docs/video-tools.md) runs in a Proxmox container.
  Import copies home videos from the Inbox share. Shrink and Upscale replace
  selected library files after confirmation and verification.
* [`iglo-encoder`](docs/remote-encoder.md) runs on a Linux PC with an NVIDIA
  GPU. It takes one 4K Shrink or Upscale job at a time over HTTPS. The PC
  needs no NAS mount.

Iglo-OS owns the installer, systemd units for the container, host agent and
manager. It pins `github.com/NickBevers/iglo-remote` to share the worker API
types and run the services in its development mock.

| Package | Role |
| --- | --- |
| [importer](importer) | Home video queue and local HTTP API |
| [shrink](shrink) | Library scan, Shrink and Upscale queue, pairing and recovery |
| [worker](worker) | Queue storage, admission and file publication shared with Music |
| [encode](encode) | Shared media profiles, FFmpeg arguments and checks |
| [remoteproto](remoteproto) | HTTPS routes, headers and JSON types |
| [encoder](encoder) | PC client, idle checks and job runner |

## Build and test

Use Go 1.27.1 and Make. Both build targets produce Linux amd64 binaries.
Run these commands from the repository root.

```sh
make build
make encoder
make fmt-check vet
make test
make race
```

`make build` writes `dist/iglo-videotools` and `dist/iglo-encoder`.
`make encoder` puts the PC binary and its systemd user unit together in
`dist/iglo-encoder-<version>-linux-amd64/`. The version comes from
`git describe` and defaults to `dev` before the first commit.

`make test` runs `go test ./...`. Install FFmpeg and FFprobe for the media
tests. The TLS tests open loopback sockets. To check the Iglo-OS installer
too, pass the path to its worker unit beside `install.sh`.

```sh
go test ./shrink -run '^TestUnitKeepsEachKindOnOneWritableMount$' -args -worker-unit "$UNIT_PATH"
```

## Logo

The logo is in [docs/logo](docs/logo). `iglo-remote-icon.svg` is the app icon
on its dark square. `iglo-remote-mark.svg` is the mark alone, in the current
text colour.

## License

[MIT](LICENSE). The embedded [Anime4K shaders](encoder/anime4k) carry their
[own MIT notice](encoder/anime4k/LICENSE).
