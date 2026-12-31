# teams-recap-downloader

Save a Teams meeting recording **and its transcript** to your PC — from the same
link you use to watch it.

```text
Paste link  ─▶  Edge signs you in  ─▶  <your folder>\<meeting title>\
                                          ├─ <meeting title>.mp4   video + audio
                                          ├─ <meeting title>.txt   transcript: [HH:MM:SS] speaker: text
                                          └─ <meeting title>.vtt   subtitles (open alongside the .mp4)
```

It works for recordings you can **play** in your browser, even when Teams does
not offer you a download. It does not give you access to
recordings you cannot already watch.

## Download

Get `teams-recap-dl.exe` from the
[latest release](https://github.com/samsun-amd/teams-recap-downloader/releases/latest).
It is a single file; no installation needed.

Windows may warn about an unrecognized app because the file is not code-signed:

- Edge download warning: open the download's **…** menu and choose **Keep**
  (confirm with **Keep anyway** if asked)
- SmartScreen dialog on first run: **More info** → **Run anyway**

## Requirements

- Windows 11 with **Microsoft Edge** (Windows 10 is untested)
- **ffmpeg** (to assemble the video; not needed for transcript-only). Install once:

  ```powershell
  winget install Gyan.FFmpeg
  ```

  Then open a new terminal so `ffmpeg` is on `PATH`.

## Quick start

1. Copy the recording link. Either kind works:
   - the Teams meeting **Recap** link (`https://teams.microsoft.com/l/meetingrecap?...`)
   - the recording's SharePoint / Stream link (`https://<company>-my.sharepoint.com/:v:/...`)
2. Double-click `teams-recap-dl.exe`.
3. Paste the link and press **Enter**.
4. Choose where to save in the folder dialog.
5. An **Edge window opens** and plays the recording muted. **Leave it open.**
   - On a company-managed PC you are usually signed in automatically.
   - Otherwise sign in (and complete MFA) in that window; it is remembered for next time.
6. Wait for `Saved video: ...`. The tool then asks for the next link, so you can
   paste another one right away (the folder from step 4 is reused). Type `q`
   and press **Enter** to quit.

A 25-minute meeting typically takes a few minutes. While downloading, one status line updates every second:
`video 1203/2401 (50%)  in flight 4/4  3.2 seg/s  2.4 MB/s  ETA 6m12s`. **in flight x/y** is how many segments are being fetched
right now out of how many are allowed (`(slowed)` after the server pushed back, with the reason printed above), and
`waiting Ns for the next segment` appears when nothing has arrived for 5 s or more.

If a download fails partway (network error, `HTTP 401`, window closed), the segments
already downloaded are kept in `%LOCALAPPDATA%\teams-recap-dl\partial`. Paste the same
link again and the tool resumes where it stopped. Transient errors are also retried
automatically; it gives up after 3 rounds in a row with no new segment.

## Command line

```powershell
teams-recap-dl.exe -out D:\recordings '<link>'       # video + transcript
teams-recap-dl.exe -transcript-only '<link>'        # transcript only (fast, no ffmpeg)
teams-recap-dl.exe -no-transcript '<link>'          # video only
```

Put the link in **single quotes** — it contains `&` characters.
Without `-out`, files go to your `Downloads` folder.

| Option | Meaning |
|---|---|
| `-out <dir>` | Where to create the meeting folder |
| `-segments <n>` | Segments downloaded at the same time, 1-8 (default 4); 1 downloads one by one |
| `-urls-file <file>` | Download every link in a list file (`-` = standard input); see "Many recordings at once" |
| `-skip-existing=false` | In a list run, download recordings again even if an earlier run saved them |
| `-transcript-only` / `-no-transcript` | Download only one part |
| `-wait <min>` | How long to wait for sign-in and the player (default 10) |
| `-ffmpeg <path>` | ffmpeg location if it is not on `PATH` |
| `-browser <path>` | `msedge.exe` location if Edge is not found |
| `-profile <dir>` | Browser profile to use (default `%LOCALAPPDATA%\teams-recap-dl\profile`) |
| `-debug` | Print network diagnostics (contains file IDs — do not share publicly) |
| `-launcher` | Set by the meeting site's batch file: do not ask about the site and do not wait for Enter at the end |
| `-register` | Register `meeting-dl://` links for this user (see "Use with a meeting site") and exit |
| `-version` / `-v` | Print the version (in the interactive prompt type `v`, `-v` or `version`; the version is also shown when it starts) |

If a folder with the same name exists, ` (1)`, ` (2)`, ... is added — nothing is overwritten.

## Many recordings at once

Give several links, or a list file. The tool opens Edge once (one sign-in), downloads the recordings one after
another, and keeps going when one of them fails.

```powershell
teams-recap-dl.exe -out D:\recaps '<link 1>' '<link 2>' '<link 3>'
teams-recap-dl.exe -urls-file recaps.txt        # a list file (format below)
Get-Content recaps.txt | teams-recap-dl.exe -urls-file -   # list from standard input
```

Double-clicked, paste one link or several at the prompt and press **Enter**: links that arrive together (a multi-line paste, or
several links on one line separated by spaces) are taken as one list, a single link starts after a moment. Type `v` for the version.

### List file format

Plain text, one thing per line, UTF-8 (a BOM is fine). Lines starting with `#` and empty lines are ignored.

```text
# recaps.txt
out: D:\recaps                # where to save; a relative path is relative to this file's folder
segments: 4                   # optional
skip-existing: yes            # optional; yes is the default

https://teams.microsoft.com/l/meetingrecap?driveId=...&driveItemId=...&fileUrl=...
https://teams.microsoft.com/l/meetingrecap?...   title="EAM Bring Up 12-06"   date=2026-12-06
https://contoso-my.sharepoint.com/:v:/g/personal/...   series="EAM Bring Up at Wistron"
```

- **Settings** (`name: value`, one per line, only before the first link, each at most once): `out`, `segments`
  (1-8), `skip-existing` (`yes`/`no`), `ffmpeg`, `browser`. A command-line option beats the file, the file beats the default.
- **Links** are `https` links to `teams.microsoft.com` or `*.sharepoint.com`, one per line. After the link, optional
  `key=value` pairs (put a value with spaces in double quotes): `title` names the folder instead of the Teams page title,
  `date` (`YYYY-MM-DD`) is appended to the folder name unless it already contains it, `series` saves into
  `<out>\<series>\`.
- **The whole file is checked before anything is downloaded.** Every bad line is listed with its line number; if there is
  any, nothing is downloaded (exit code 2).

### Results

- Next to the list file (or in the output folder when the links came from the command line) the tool writes
  `<name>.results.json` (per link: status `done`, `skipped`, `failed` or `not-run`, the folder, the error) and, when
  something did not finish, `<name>.failed.txt`. That file is a list file with the same settings, so
  `teams-recap-dl.exe -urls-file recaps.failed.txt` retries exactly those.
- Recordings already downloaded by an earlier run are skipped (`.teams-recap-done.json` in the output folder remembers
  them; a deleted folder is downloaded again). `-skip-existing=false` downloads everything again.
- Exit code: `0` all done or skipped, `1` some did not finish, `2` the list is invalid, `3` the meeting site no longer accepts the link.

## Use with a meeting site

A meeting-service web page can hand a Teams recording to this tool so the site can summarize it. The
recording is still downloaded on your PC with your own sign-in; the site never gets your credentials.

1. On the meeting site, paste the Teams link and create the job. The page saves a batch file (`.cmd`); open it. It gets this
   tool from the site by itself, offers to install ffmpeg when it is missing, runs the download, and deletes itself when that worked.
2. Only when the tool gets a `meeting-dl://` link without the batch file: the first time a site is used, it shows the address and
   asks `Upload there? [y/N]`. Answer `y` only for your team's site; the answer is remembered in
   `%LOCALAPPDATA%\teams-recap-dl\trusted-servers.txt` (delete a line to forget a site).
3. The tool downloads as usual into `%LOCALAPPDATA%\teams-recap-dl\service\<job>`
   (`service\batch-<batch>\<job>` for a batch), uploads the video, the transcript and the time the
   recording started to that job, reports progress to the page, and deletes the local copy after the upload. If the upload fails, the files are
   kept there and the path is printed.

A `meeting-dl://` link can also be passed as the only argument, or opened from anywhere after `-register` (no admin rights).

The link carries a one-time token for that one job; it stops working after the upload or when the page
issues a new batch file.

### A whole batch

For many recordings the site can create a batch from a list (the format above) and give one
batch file for all of it. The tool asks the site what is
still waiting, then for each recording in the site's order: downloads it with your Edge sign-in (one Edge window for the whole
batch), uploads it to its job, reports progress to the page and deletes the local copy. A recording that fails is reported on
the page and the run goes on; the summary at the end lists them, and **opening the same batch file again does only the
recordings that are still waiting**; a download that stopped partway resumes from its saved segments. The batch token works for that batch only, for 7 days, and stops when the batch is stopped
on the site. Keep the PC awake and the window open until it says `Finished`.

## Troubleshooting

| Message / symptom | What to do |
|---|---|
| `ffmpeg not found` | Install it (see Requirements) and open a new terminal, or pass `-ffmpeg <path>` |
| `Still waiting for the player...` | Click **Play** in the Edge window; finish sign-in if a login page is shown |
| `timed out waiting for the player` | Check that you can play the recording in Edge yourself |
| `WARN: no transcript found` | The recording has no transcript; only the video is saved. If you know it has one, update to v1.2.1 or later (v1.2.0 and earlier saved only the video when the Edge window was minimized) |
| `Edge failed to start` | Close any Edge window opened by the tool, then run again. Make sure you are on v1.0.1 or later (v1.0.0 failed this way when started by double-click) |
| `Closing a previous Edge window...` | Normal: an Edge from an earlier run was still open and is closed first |
| `The authorization expired; reopening the recording and continuing (n/3)...` | Normal on long recordings: `HTTP 401` means Teams' token went stale, so the page is opened again for a fresh one and the saved segments are continued (up to 3 times in a row) |
| `... (progress saved; run again with the same URL to resume)` | Paste the same link again; the download continues from the saved segments |
| Signed in with the wrong account, or stuck at login | Close the tool, delete `%LOCALAPPDATA%\teams-recap-dl\profile`, run again |

Pressing **Ctrl+C** stops the download and closes the Edge window cleanly.

## Privacy

- The tool only talks to Microsoft (Teams / SharePoint). The one exception is a `meeting-dl://` link you
  open from a meeting site: the recording and transcript are then uploaded to that site. The site's batch
  file starts this directly; with a link from anywhere else you confirm the site's address once.
- `%LOCALAPPDATA%\teams-recap-dl\profile` holds your sign-in session. Do not copy or share it.
- `%LOCALAPPDATA%\teams-recap-dl\partial` holds decrypted video segments of an unfinished
  download (meeting content). It is removed after a successful download; delete it
  yourself if you abandon a download.
- Links, tokens and keys are never printed. The saved files contain meeting content —
  share them only with people who could already watch the recording.

---

## How it works

1. A Teams recap link is reduced to its `fileUrl` (the SharePoint player link).
2. Edge opens it with a dedicated profile. On an Entra-joined PC sign-in is
   silent (Primary Refresh Token); otherwise the user signs in in the window.
3. Over CDP the tool captures the player's DASH manifest (`videomanifest`) and
   transcript (`cdnmedia/transcripts`) responses. Browser cache is disabled so
   these always reach the Network events, and the window is 1600×1000 so the
   transcript pane (which triggers the transcript request) is not collapsed. Focus
   emulation (`Emulation.setFocusEmulationEnabled`) keeps the page visible and focused
   even when the window is minimized; a hidden page never requests the transcript.
4. Both are SEA AES-128-CBC encrypted with the player's CDN key
   (`g_streamBootstrapContent.dashConfig.cdnDecryptionKey`, falling back to the
   manifest `keyUriTemplate`).
5. Segments are fetched with the browser's cookies and the player's live request
   headers (`X-Spopactoken`), decrypted, and muxed with `ffmpeg -c copy`. Up to
   `-segments` (default 4) segments are fetched at the same time but decrypted and
   written in order, so the checkpoint below counts segments written in a row. After an
   `HTTP 429` or a round without progress, the rest of that recording is fetched one at a time.
   Each track is written to `partial\<key>\<kind>.mp4` (`<key>` is derived from the
   drive item in the segment URL path, not the per-session query string) with a
   `<kind>.mp4.state` checkpoint (`<segment count> <segments written> <file size>`)
   every 10 segments and on failure. A rerun truncates the file to the checkpoint
   size and continues from there. Network/auth failures are retried while progress
   is made (up to 3 rounds in a row without a new segment); the folder is removed
   after the mux succeeds.
6. Edge is always closed gracefully (`Browser.close`, also on Ctrl+C / console
   close), so it never offers to "restore pages" on the next run. Before launch,
   an Edge still holding the profile `lockfile` is closed and a profile marked
   as crashed is reset. Edge is started with `--edge-skip-compat-layer-relaunch`:
   when the tool is launched from Explorer, Edge can otherwise relaunch itself
   and the process the tool started exits, which looks like a failed start.

## Build

Any OS with Go 1.26+ can build the Windows binary:

```bash
go test ./...
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o teams-recap-dl.exe .
```

`chromedp` is pinned to v0.16.0; v0.24.0 uses a different (generic) API and does
not build with this code. Windows `go.exe` cannot build from a `\\wsl.localhost`
path (file locking fails); build inside WSL instead.
