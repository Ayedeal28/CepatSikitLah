# CepatSikitLah Downloader

A lite, fast, open-source download manager. "Cepat sikit lah!" is Malaysian slang for "hurry up a bit!"

One small app. Paste a link, a magnet link or a `.torrent` file, and it downloads. With the
browser extension, clicking a download in your browser sends it to the app automatically.

## Features

- **Fast:** each file is split into parts downloaded over several connections at once. When a
  connection finishes early it takes over half of the slowest remaining part, so the end of a
  download doesn't crawl.
- **Pause and resume:** even after closing the app or a crash. Stalled connections are retried.
- **Torrents and magnet links** in the same list as normal downloads. Untick the files you
  don't want (they take no disk space). Optionally keep sharing until a ratio you choose.
- **Runs in the tray:** closing the window keeps downloading. Use *Quit* in the tray menu to exit.
- **Queue, speed limit and schedule:** choose how many downloads run at once, cap the total
  speed, or only download at night on chosen weekdays.
- **Retries by itself:** a dropped Wi-Fi or a busy server is retried automatically.
- **New link for an expired download:** paste a fresh link and it continues where it stopped.
- **Batch downloads:** `https://site/photo[001-100].jpg` adds all 100 files.
- **Sorts into folders** (Video, Music, Documents, Programs, Compressed, Images) if you want.
- **When all done:** put the PC to sleep or shut it down, with a 60-second cancel.
- **Notifications** when a download finishes, and an *Open file* button.
- **Catches copied links:** copy a link to a file or a magnet link and the app offers to download it.
- **Starts with Windows** (optional), quietly in the tray.
- **Proxy:** uses the Windows proxy, including automatic setup scripts (PAC), or one you set
  (HTTP or SOCKS5).
- **Logged-in downloads resume after a restart:** the site's cookies are kept encrypted
  (Windows DPAPI) until the download finishes.
- **Live speedometer and graphs:** your download speed, plus This PC's internet use from all apps
  (real network adapters only, so a VPN isn't counted twice).
- **Browser extension** for Chrome, Edge and Firefox. Small files (under 5 MB, adjustable) stay in
  the browser; Incognito downloads are never sent to the app.
- **Never overwrites your files:** a name that's taken becomes `file (1).zip`.
- **Download dialog:** each new download shows its name, size and folder first; rename it,
  pick another folder, then *Start*, *Download later* or *Cancel*.
- **Per-download speed limit** on top of the overall one.
- **Video downloads (YouTube and other sites)** with [yt-dlp](https://github.com/yt-dlp/yt-dlp):
  paste a video page link, or right-click it in the browser. One button in Settings installs
  yt-dlp and ffmpeg with winget. Only download videos you have the right to: that's your
  responsibility.
- **Right-click "Download with CepatSikitLah"** in the browser, on links, videos and pages.
- **Checksum check:** paste a site's SHA-256 and the finished file is verified, so corruption
  or tampering is caught.
- **Virus scan:** finished downloads are scanned with Microsoft Defender (can be turned off).
- **Start all / Pause all / Clear finished / Remove all**, and **import links** from a text file.

## Install the app (Windows)

Download `CepatSikitLah.exe` from the
[latest release](https://github.com/Ayedeal28/CepatSikitLah/releases/latest) and run it. The
window offers to **install** it: it copies itself to your user Programs folder, adds a Start
menu shortcut and an entry in Windows' *Installed apps* (where *Uninstall* removes it cleanly).
No admin rights needed. It needs the Microsoft Edge WebView2 runtime, which comes with
Windows 10 and 11. The app tells you when a newer version is out.

Or build it yourself (needs [Go](https://go.dev/dl/) 1.27+ and `make`; no C compiler needed):

```bash
make
```

Without `make`, run the same command it does:
`go build -tags desktop,production -ldflags "-H windowsgui -s -w" -o CepatSikitLah.exe .`

## Install the browser extension

The extension isn't in the browser stores yet. From the latest release:

- **Chrome / Edge:** unzip `CepatSikitLah-extension-chrome.zip` (or use this repo's
  `extension` folder), open `chrome://extensions` (or `edge://extensions`), turn on
  *Developer mode*, click *Load unpacked*, and pick the folder.
- **Firefox:** unzip `CepatSikitLah-extension-firefox.zip`, open
  `about:debugging#/runtime/this-firefox`, click *Load Temporary Add-on*, and pick its
  `manifest.json`. (Temporary add-ons are removed when Firefox restarts.) From this repo
  instead, copy the `extension` folder and rename `manifest.firefox.json` to `manifest.json`.

Click the extension icon to check that it says *Connected to the app*. When the app isn't
running, your browser just downloads as usual.

## Using it

- **Paste** a link or magnet into the top box and press *GO*, or **drag** a link or
  `.torrent` file onto the window.
- Each row has **pause/resume**, **show in folder** and **remove** (keep or delete the file).
  Torrents with several files also have **choose files**.
- **Settings** (cog icon): download folder, connections per download, downloads at once,
  speed limit (KB/s, 0 = none), an optional download schedule, the download dialog, virus
  scanning, video tools, proxy and torrent sharing.
- **Video downloads:** Settings, *Video downloads*, *Install yt-dlp and ffmpeg* (a window opens
  that installs them with winget). Then paste a YouTube link. Without ffmpeg you get the best
  single-file quality (often 720p); with it, the best available.

## Command-line version

```bash
make cli
./csl.exe -n 8 https://example.com/big-file.iso
```

`-n` connections (default 8), `-o` output file, `-ua` User-Agent. Ctrl+C pauses; run the same
command again to resume.

## Where things are kept

- Downloads go to your `Downloads` folder (change it in Settings).
- The download list, settings and `app.log` are in `%APPDATA%\CepatSikitLah`.

## Security

- The app listens only on `127.0.0.1:52880`, so nothing on your network can reach it.
- Web pages you visit can't control it: requests from web page origins, requests addressed to
  any other host name, and requests without the app's own header are refused.
- That port only offers *ping* and *add a link*. Settings, opening files, deleting, your
  download history and shutdown work only inside the app window, so another extension or
  program can't use the port to change where files go or read what you downloaded.
- Downloaded files get Windows' "Mark of the Web", like browsers do, so SmartScreen checks
  downloaded programs and Office opens downloaded documents in Protected View.
- Links can't silently switch from `https` to `http`, login pages aren't saved as your file,
  and the disk space is checked before a download starts.
- File names from servers and torrents are cleaned so they can't write outside your download
  folder. "Delete file" only ever deletes inside the download folder.
- Cookies the extension sends (so logged-in downloads work) are saved only encrypted with
  Windows DPAPI, readable only by your Windows account on this PC, and deleted when the
  download finishes. Incognito downloads are never sent to the app.
- Progress is written to disk before it is recorded, so a power cut can't leave a download
  claiming bytes it doesn't have.
- The update check only shows a link to this repo's releases page. Nothing is downloaded or
  installed automatically.
- See [PRIVACY.md](PRIVACY.md).

## Known limits (on purpose or outside our control)

- **Form downloads (POST) stay in the browser.** Sending a form again can repeat what it does
  (a payment, a one-time code), so the app checks first and leaves those to the browser rather
  than risk it.
- **Torrent connections to other people don't go through the proxy**; only trackers do. The
  torrent library can't proxy peer connections.
- **Windows only** for now: macOS and Linux builds need a C compiler for the window library.
- **Video sites change often.** When a site breaks downloads, update yt-dlp (Settings, *Update
  yt-dlp and ffmpeg*, or `winget upgrade yt-dlp.yt-dlp`). Per-download speed limits don't
  apply to torrents (the overall limit does).
- **The .exe isn't code-signed** (that needs a paid certificate), so Windows SmartScreen may say
  "unknown publisher" the first time.

## Making a release

Tag a version and push the tag. GitHub builds the app, the CLI and the Chrome and Firefox extension zips and
publishes them on the Releases page:

```bash
git tag v1.0.0
git push origin v1.0.0
```

## Publishing the extension to the stores

The release zip is what the stores want. You need your own developer account:
[Chrome Web Store](https://chrome.google.com/webstore/devconsole) (one-time US$5 fee),
[Edge Add-ons](https://partner.microsoft.com/dashboard/microsoftedge) (free) and
[Firefox Add-ons](https://addons.mozilla.org/developers/) (free). The listing needs the 128px
icon (`extension/icons/icon128.png`), a screenshot, and a privacy policy link: use
[PRIVACY.md](PRIVACY.md). Explain the *all sites* permission as "reads the cookies of the file
you download so logged-in downloads work; they're sent only to the app on your computer".

## Project layout

```
main.go            desktop app (window, tray, clipboard, update check, loopback API)
frontend/          the window's HTML, CSS and JS
internal/engine    multi-connection HTTP downloader
internal/manager   queue, persistence, speed limit, schedule, torrents
internal/api       JSON API and its security checks
cmd/csl            command-line version
extension/         browser extension
build/             icons; `make icons` redraws them
.github/workflows  tests on every push, releases on tags
```

## Contributing

Pull requests welcome. Run `make test` before sending one.

## License

MIT. Please only download content you have the right to download.
