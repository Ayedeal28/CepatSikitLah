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
  don't want.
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
- **Proxy:** uses the Windows proxy, or one you set (HTTP or SOCKS5).
- **Browser extension** for Chrome, Edge and Firefox. Small files (under 5 MB, adjustable) stay in
  the browser; Incognito downloads are never sent to the app.
- **Never overwrites your files:** a name that's taken becomes `file (1).zip`.

## Install the app (Windows)

Download `CepatSikitLah.exe` from the
[latest release](https://github.com/Ayedeal28/CepatSikitLah/releases/latest) and run it. It
needs the Microsoft Edge WebView2 runtime, which comes with Windows 10 and 11. The app tells you
when a newer version is out.

Or build it yourself (needs [Go](https://go.dev/dl/) 1.27+ and `make`; no C compiler needed):

```bash
make
```

Without `make`, run the same command it does:
`go build -tags desktop,production -ldflags "-H windowsgui -s -w" -o CepatSikitLah.exe .`

## Install the browser extension

The extension isn't in the browser stores yet. Download `CepatSikitLah-extension.zip` from the
latest release and unzip it (or use the `extension` folder of this repo), then:

- **Chrome / Edge:** open `chrome://extensions` (or `edge://extensions`), turn on
  *Developer mode*, click *Load unpacked*, and pick the folder.
- **Firefox:** open `about:debugging#/runtime/this-firefox`, click *Load Temporary Add-on*, and
  pick `manifest.json`. (Temporary add-ons are removed when Firefox restarts.)

Click the extension icon to check that it says *Connected to the app*. When the app isn't
running, your browser just downloads as usual.

## Using it

- **Paste** a link or magnet into the top box and press *Download*, or **drag** a link or
  `.torrent` file onto the window.
- Each row has **pause/resume**, **show in folder** and **remove** (keep or delete the file).
  Torrents with several files also have **choose files**.
- **Settings** (gear icon): download folder, connections per download, downloads at once,
  speed limit (KB/s, 0 = none) and an optional download schedule.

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
- Cookies the extension sends (so logged-in downloads work) stay in memory and are never
  written to disk. Because of that, a download that needs a login can't resume after the app
  restarts; start it again from the browser.
- The update check only shows a link to this repo's releases page. Nothing is downloaded or
  installed automatically.
- See [PRIVACY.md](PRIVACY.md).

## Known limits

- Downloads from forms that send data (POST) can't be re-requested by the app. Turn off
  *Send downloads to the app* in the extension for those.
- Torrents stop sharing when they finish downloading, don't use the proxy, aren't sorted into
  folders, and pick up a new download folder only after the app restarts.
- Automatic proxy scripts (PAC / "Use setup script") aren't supported; set the proxy by hand.
- Windows only for now (macOS and Linux builds need a C compiler for the window library).

## Making a release

Tag a version and push the tag. GitHub builds the app, the CLI and the extension zip and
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
