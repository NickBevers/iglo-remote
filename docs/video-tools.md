# Video tools

`iglo-videotools` runs in a Proxmox container. The Iglo-OS host agent
reaches its HTTP API at `127.0.0.1:8789`. The [paired PC](remote-encoder.md)
uses a separate TLS 1.3 listener on port 8790. The worker takes that socket
from `iglo-videotools-remote.socket`. Iglo-OS installs both the socket and
`iglo-videotools.service`.

**Import keeps the source. Shrink and Upscale replace it.** Keep a separate
backup before you confirm any replacements.

## Queues and admission

Import has its own queue. Shrink and Upscale share another. Both start
paused. The agent can read them with `GET /jobs` and `GET /shrink`.
`GET /events` sends the names `jobs`, `library` and `shrink` so clients
know what to refresh.

Only one local conversion runs at a time. The agent writes a Unix time
to `admission/admit-until` to allow local work until that time. A missing,
unreadable, zero or expired value holds work. A value of `-1` leaves the
decision to the worker. A lease never overrides a manual pause.

A pause or hold lets an active Import job finish. It interrupts a local
Shrink encode and returns it to the queue. The PC can take one remote job
alongside a local conversion. Its leases are independent of local admission.
Pausing the shared queue stops new remote leases. Once a result arrives,
the worker can finish verifying and installing it.

## Import

Mount the Inbox share read only at `/data/inbox` and the Videos share at
`/data/videos`. The worker checks both CIFS mounts. Choose a profile before
resuming the queue.

* **Original codecs** (`preserve`, the default) copies video, audio,
  subtitles, chapters and metadata. MP4, M4V and MOV keep their containers.
  Other inputs produce Matroska.
* **Playback** (`compatible`) writes 8-bit H.264 MP4 at the same resolution.
  It copies compatible streams and uses AAC when audio needs conversion.
  Video conversion uses VAAPI when available and falls back to the CPU.
  Choose Original codecs for subtitles or HDR that needs conversion.

The first timed scan runs when work can start. Later scans run at most
every 30 minutes under a manager lease or every six hours under native
control. `POST /scan` requests a scan even while paused. A scan walks up to
5,000 entries. Hidden paths and symlinks are excluded.

Files must be stable for 30 seconds, have one primary video stream and fit
within four hours and 16 GiB. Allow SSD space for the source plus 16 GiB
of output and 4 GiB of headroom. The worker uses Debian FFmpeg and FFprobe
to check the output and read its video and audio packets. It publishes
through a hidden temporary path to a unique file in
`/data/videos/home-videos`. A fingerprint of path, size and modification
time prevents duplicate imports after jobs leave the 100 entry history.

## Shrink

The worker scans `anime`, `anime-movies`, `movies` and `series` under
`/data/videos`. It excludes Home Videos. Use `POST /library/scan` to request
a scan and `GET /library` to read the results. Only explicit file paths
are accepted. Submit up to 100 per request to `POST /shrink` with a profile
and `"confirm": "replace-originals"`.

Shrink accepts ready MKV files of at least 300 MB that have stayed unchanged
for 30 minutes. It skips unsupported streams and previous results. It checks
HDR10 and HLG metadata.

Dolby Vision and HDR10+ are dynamic layers on top of an HDR10 picture, and
a re-encode drops them. Files with HDR10+, or with Dolby Vision profile 8.1,
whose base layer is a full HDR10 picture, show as ready with `dynamicHDR`
naming the layers. A submission queues them only with
`"dropDynamicHDR": true`. The result must then be plain HDR10 with the
source's static metadata. Players without Dolby Vision, like the Pi 4,
show the same picture as before. Other Dolby Vision profiles stay skipped,
because they have no HDR10 picture to fall back on. HEVC and AV1 files
close to the Standard estimate may already count as small.

Standard, High and Ultra use HEVC Main10. Only the paired PC runs Ultra,
like Upscale, and the automatic pass never uses it. Local jobs use Jellyfin FFmpeg 7
with Intel QSV if the startup check succeeds, otherwise libx265. Files
wider than 1920 or taller than 1080 require a paired PC for selection.
A waiting 4K Shrink job can be sent back to the local encoder.

Anime keeps only the Japanese audio tracks when present. Otherwise all
tracks stay. Shrink converts lossless audio to Opus. It keeps subtitles,
attachments and chapters. The result must be smaller than 90% of the
source. A `not-smaller` or `changed` outcome leaves the original in place.

## Upscale

Only the PC can run the `upscale` profile. Start from an original SDR MKV
up to 1920 by 1080. The same size and age minimums apply. The estimated
output must fit within the source size. The actual result may be up to
twice the source size.

The PC fits the picture within 3840 by 2160 and keeps its aspect ratio.
It uses Anime4K for anime and Lanczos scaling for live action. It copies
the audio tracks selected by the same language rules as Shrink. The worker
records the completed profile. The encoder also writes the Matroska tag
`IGLO_PROFILE=upscale` so a scan can recognise the result after cache loss.

## State files

Paths below are relative to `/var/lib/iglo-videotools`.

| Path | Contents |
| --- | --- |
| `admission/admit-until` | Local work lease written by the host agent |
| `worker/queue.json` | Import settings, jobs and source fingerprints |
| `worker/staging/<id>/` | Temporary Import source and output on the SSD |
| `worker/shrink/queue.json` | Library jobs, settings, probes, file identities, pending replacements and paired encoder token hash |
| `worker/shrink/remote-tls.pem` | Certificate pinned by the PC and its private key |

Keep the queues and certificate together when moving state. Stop the
service and socket first. Preserve ownership and permissions. Keep the
worker directory private and the certificate file at mode `0600`.

## Recovery

On restart, Import clears local staging and marks interrupted jobs failed.
Inspect Home Videos before retrying a job. A restart can happen just after
publication.

Library jobs stage on the Videos share in `<kind>/.iglo-shrink/`. Keep
that directory on the same writable mount as its library folder. The worker
checks the result's video, audio, chapters, attachments and subtitles, then
rechecks the original file's identity.

1. The worker saves a replacement record in the library queue. Cancellation
   ends here.
2. It moves the original to `backup-<id>` in staging and installs the
   verified file at the original name. Neither move overwrites a file.
3. It checks the installed file and saves the completed state before
   removing the backup.

On startup the worker replays pending replacements. It can restore a missing
original or finish recording an installed result. Interrupted encodes with
intact sources can queue again. If another file occupies the name or the
worker cannot identify a copy, it keeps the files and pauses the queue.

Leave the backup and temporary file in place. Check the job error and
`journalctl -u iglo-videotools`. Restore the share and its permissions.
While a replacement is pending the worker checks the mount every 30 seconds
at most. It retries when the mount returns, every ten minutes while mounted,
or on restart. The path stays blocked until recovery finishes. Review the
result before resuming the paused queue.

Clearing finished jobs affects both Shrink and Upscale. Jobs awaiting
recovery or a media rescan stay in the queue. See
[Iglo-OS](https://github.com/NickBevers/iglo-os/blob/main/docs/library-shrink.md)
for rescan and automatic Shrink settings.
