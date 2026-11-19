# CepatSikitLah

A lite, fast, open-source download manager. "Cepat sikit lah!" is Malaysian slang for "hurry up a bit!"

One small app. Paste a link, a magnet link or a `.torrent` file, and it downloads. With the
browser extension, clicking a download in your browser sends it to the app automatically.

## Features

- **Fast:** each file is split into parts downloaded over several connections at once. When a
  connection finishes early it takes over half of the slowest remaining part, so the end of a
  download doesn't crawl.
- **Pause and resume:** even after closing the app or a crash. Stalled connections are retried.
- **Torrents and magnet links** in the same list as normal downloads.
- **Queue:** choose how many downloads run at once.
- **Browser extension** for Chrome, Edge and Firefox.
- **Never overwrites your files:** a name that's taken becomes `file (1).zip`.

## Install the app (Windows)

Build it yourself (needs [Go](https://go.dev/dl/) 1.27+ and `make`; no C compiler needed):

```bash
make
```

Without `make`, run the same command it does:
`go build -tags desktop,production -ldflags "-H windowsgui -s -w" -o CepatSikitLah.exe .`

Then run `CepatSikitLah.exe`. It needs the Microsoft Edge WebView2 runtime, which comes with
Windows 10 and 11.

## Install the browser extension

The extension isn't in the browser stores yet, so load it from the `extension` folder:

- **Chrome / Edge:** open `chrome://extensions` (or `edge://extensions`), turn on
  *Developer mode*, click *Load unpacked*, and pick the `extension` folder.
- **Firefox:** open `about:debugging#/runtime/this-firefox`, click *Load Temporary Add-on*, and
  pick `extension/manifest.json`. (Temporary add-ons are removed when Firefox restarts.)

Click the extension icon to check that it says *Connected to the app*. When the app isn't
running, your browser just downloads as usual.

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
- File names from servers and torrents are cleaned so they can't write outside your download
  folder. "Delete file" only ever deletes inside the download folder.
- Cookies the extension sends (so logged-in downloads work) stay in memory and are never
  written to disk. Because of that, a download that needs a login can't resume after the app
  restarts; start it again from the browser.
- The extension needs access to all sites only to read the cookies for the file you're
  downloading. It sends them nowhere but the app on your own computer.

## Known limits

- Downloads from forms that send data (POST) can't be re-requested by the app. Turn off
  *Send downloads to the app* in the extension for those.
- Torrents stop sharing when they finish downloading.
- Closing the window stops downloads; they continue next time you open the app.

## Project layout

```
main.go            desktop app (window + loopback API for the extension)
frontend/          the window's HTML, CSS and JS
internal/engine    multi-connection HTTP downloader
internal/manager   queue, persistence, torrents
internal/api       JSON API and its security checks
cmd/csl            command-line version
extension/         browser extension
```

## Contributing

Pull requests welcome. Run `make test` before sending one.

## License

MIT. Please only download content you have the right to download.
