# Remote encoder

`iglo-encoder` runs on a Linux PC with an NVIDIA GPU such as an RTX 4070.
It downloads a source, runs FFmpeg and uploads one candidate file. The
[Video tools worker](video-tools.md) verifies the result and replaces the
original. The PC builds its own FFmpeg arguments and needs no NAS access.

## Set up the PC

Use a Linux amd64 PC on the same LAN as the Video tools container. Give
the container a stable address. Install the NVIDIA driver with NVENC and
`nvidia-smi`. Upscale also needs the NVIDIA Vulkan driver. Check that
`tar` supports xz and that `loginctl` and `busctl` are available.

Reserve space in `~/.cache/iglo-encoder` for the largest source and its
result. Shrink needs twice the source size plus 2 GiB. Upscale needs three
times the source size plus 2 GiB.

From this repository on the build machine, run `make encoder`. Copy the
resulting `dist/iglo-encoder-<version>-linux-amd64/` folder to the PC.
Run these commands inside that folder as your desktop user.

```sh
install -d ~/.local/bin ~/.config/systemd/user
install -m 0755 iglo-encoder ~/.local/bin/
install -m 0644 iglo-encoder.service ~/.config/systemd/user/
export PATH="$HOME/.local/bin:$PATH"
iglo-encoder setup
iglo-encoder status
```

Setup downloads Jellyfin FFmpeg 7.1.4-3, checks its SHA-256 digest and
extracts it under `~/.local/share/iglo-encoder/`. The encoder keeps this
version across system updates. Status shows the local pairing, FFmpeg,
mode and GPU checks. It can report an unpaired PC at this point.

## Pair and start

In Iglo-OS, choose **Add encoder** on Shrink or Upscale. Run the displayed
command on the PC. It supplies the worker URL, the SHA-256 fingerprint of
its TLS certificate and a single use code. For example, with those values
in shell variables, you can also give the PC a name.

```sh
iglo-encoder pair -url "$WORKER_URL" -fingerprint "$FINGERPRINT" -code "$CODE" -name "Home PC"
systemctl --user daemon-reload
systemctl --user enable --now iglo-encoder
journalctl --user -u iglo-encoder -f
```

The code expires after ten minutes or five wrong attempts. Pairing pins the
certificate and replaces any previous encoder. Keep the token in
`~/.config/iglo-encoder/config.json` private. The worker stores its hash.
The config, data and cache paths follow the XDG settings.

The service runs while you are logged in. To run it at the login screen
too, use `loginctl enable-linger`. See the
[Iglo-OS manager guide](https://github.com/NickBevers/iglo-os/blob/main/docs/library-shrink.md#remote-encoder)
for queue controls and removing a pairing.

## When jobs run

In the default `idle` mode, the encoder waits for a locked screen, no active
desktop session or ten minutes without input. It asks the desktop over
D-Bus and falls back to the idle hint from logind. On KDE Plasma 6 with
Wayland the desktop may only report a locked screen. Enable automatic
locking or let the encoder run while you work.

```sh
iglo-encoder mode in-use
systemctl --user restart iglo-encoder
```

Use `iglo-encoder mode idle` and restart again to switch back. Both modes
wait when GPU use exceeds 30%. During an upscale the encoder checks other
programs with `nvidia-smi pmon` since scaling itself uses the GPU. If that
check is unavailable, the upscale continues.

The encoder checks for work once a minute while waiting. During a job it
checks desktop and GPU activity every ten seconds. When it steps aside it
stops FFmpeg and releases the job. A later lease for the same job resumes
the download. A different lease clears old downloads. The encoder also
clears downloads older than two days.

Shrink uses HEVC Main10 with NVENC, preset p7 and VBR. Standard uses CQ 28,
High uses CQ 26 and Ultra uses CQ 24. Only the PC runs Ultra: on 4K HDR
samples of Suzume, CQ 24 scored 98.7 to 99.7 in VMAF 4K against 98.1 to
99.4 for CQ 26, at 25 to 30% more size (16 December 2026). No matching QSV
setting was measured. Upscale uses CQ 26 after scaling with libplacebo on
Vulkan. The binary includes the Anime4K shaders for anime.

## Protocol

The worker listens on HTTPS port 8790 with TLS 1.3. The encoder pins the certificate
when it pairs. Every request after pairing sends the returned token in
`Authorization: Bearer <token>`. The JSON types and paths live in
[`remoteproto`](../remoteproto). The
[fixtures](../remoteproto/testdata) show each JSON body.

| Route | Request | Success |
|---|---|---|
| `POST /remote/pair` | JSON with `code` and `name` | 200 with `token` |
| `POST /remote/lease` | Headers only | 200 with `id`, `name`, `kind`, `profile` and `sourceBytes`, or 204 if no job matches |
| `GET /remote/jobs/{id}/source` | Optional `Range` header | 200 with the MKV file or 206 with a byte range |
| `PUT /remote/jobs/{id}/result` | MKV bytes | 204 once the worker has the file for verification |
| `POST /remote/jobs/{id}/progress` | JSON with `progress` from 0 to 1 | 204 and keeps the lease alive |
| `POST /remote/jobs/{id}/fail` | JSON with `error` or `notSmaller` set to true | 204 and ends the job |
| `POST /remote/jobs/{id}/release` | Empty | 204 and puts the job back in the queue |

Protocol 1 adds three headers to each lease request. The request body
stays empty.

| Header | Value |
|---|---|
| `Iglo-Encoder-Protocol` | Protocol number, currently `1` |
| `Iglo-Encoder-Version` | Encoder build version, or `dev` for a local build |
| `Iglo-Encoder-Profiles` | Comma-separated profile names, currently `standard,high,ultra,upscale` |

The worker treats a request as legacy only when all three headers are
absent. An older encoder can run exactly `standard`, `high` and `upscale`.
Ultra jobs wait for an encoder that names `ultra`.
An older worker ignores the headers and offers the first waiting remote
job. The encoder still checks the job before downloading it.

If any of the three headers is present, the worker returns HTTP 400 for
any of these errors. The encoder logs the plain text explanation and the
queue stays unchanged.

- The protocol number is missing, repeated, outside the supported range
  or not a positive integer. Update Video tools before installing an
  encoder that requires a newer protocol.
- The profile list is missing, empty or contains no known profile.
- The optional build version is repeated, exceeds 256 bytes or contains
  a control character.

The worker combines repeated profile lists, trims spaces around each
name and ignores unknown names. It leases the first waiting remote job
with a matching profile. Other jobs keep their place.

With no remote job waiting, an encoder that sends the protocol header also
borrows the first queued local job with a matching profile. While such an
encoder is available, the PC takes the local jobs first: the Elite Mini
waits and runs only jobs sent to it with **Run on Elite Mini** or handed
back by the PC. Available means it works on a borrowed job or asked for
work in the last 150 seconds. During a 4K or upscale job, which can take
hours, the Elite Mini keeps working through the local jobs. An encoder asks only while it may encode, so when the PC
is off, in use or busy, the Elite Mini takes over within that time. After a
worker restart the Elite Mini also waits 150 seconds for the PC to ask. Iglo-OS shows a borrowed job under the PC
while it runs. If it comes back unfinished, through a release, a lost
lease or a worker restart, it returns to the local queue. If the PC fails
it, or its result is not smaller, the job gets one try on the local GPU
before the outcome counts. A legacy encoder
without the headers only takes remote jobs. Upscale jobs are always remote.

The worker records
the protocol and build version with the pairing. The UI does not show
them yet.

The encoder sends progress every 30 seconds. Progress and bytes in transit
keep the lease alive. Two minutes without either return the job to the queue.
The worker accepts a single result per lease. A successful upload means
verification can start. Check the final job state in Iglo-OS.

## Troubleshooting

| Symptom | What to check |
| --- | --- |
| The service keeps restarting | Run `iglo-encoder status` as the service user. Run `iglo-encoder setup` if FFmpeg is missing. |
| The worker is unreachable | Confirm the container address and check `iglo-videotools-remote.socket` on port 8790 in the container. |
| The fingerprint changed | Verify the address and certificate in Iglo-OS. Check whether the worker lost its saved certificate before pairing again. |
| Pairing returns 403 or a lease returns 401 | Get a fresh code and pair again. Restart the user service so it loads the new token. |
| Jobs stay queued | Check the queue pause setting and the job profile. Check `may encode` and `gpu busy` in the status output. Run `nvidia-smi` as the same user. |
| FFmpeg fails during Upscale | Check the Vulkan driver and the service journal. Avoid colons and quotes in the cache path for anime shaders. |
| A job returns to the queue | Check free cache space and the journal for a transfer error or a change in desktop or GPU activity. |
