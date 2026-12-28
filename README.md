# CepatSikitLah

<img src="extension/icons/icon128.png" width="96" alt="CepatSikitLah icon">

"Cepat sikit lah!" is what a Malaysian says when you're too slow. It's also a free download manager for Windows, for people who are tired of IDM asking them to pay.

Paste a link, a magnet or a YouTube page and press GO. Files are split over several connections so they come down faster, and you can pause, close the app and carry on tomorrow.

It also does torrents, speed limits, night-time schedules, and shutting down the PC when everything is done. New downloads get scanned by Defender, and risky files ask you twice.

## Install

Grab `CepatSikitLah.exe` from [releases](https://github.com/Ayedeal28/CepatSikitLah/releases/latest) and run it. No admin needed. Windows may complain about an unknown publisher because the exe isn't signed (certificates cost money).

For YouTube and other video sites, go to Settings > Video downloads and press Install. That gets yt-dlp and ffmpeg. What you download is your own responsibility.

## Browser extension

It sends your browser's downloads to the app. Not in the stores yet, so load it by hand:

- Chrome/Edge: unzip `CepatSikitLah-extension-chrome.zip` from releases, open `chrome://extensions`, turn on Developer mode, click Load unpacked and pick the folder.
- Firefox: unzip the firefox one, open `about:debugging#/runtime/this-firefox`, click Load Temporary Add-on and pick `manifest.json`. Firefox forgets it when you restart.

Files under 5 MB and anything in Incognito stay in the browser.

## Build

You need Go 1.27+ and make.

```
make         # the app
make cli     # csl.exe, the command line version
make test
```

## Good to know

- Windows only for now.
- A proxy covers torrent trackers but not peers, so other peers still see your real IP.
- If YouTube suddenly stops working, update yt-dlp from Settings first. It's usually that.
- The app listens on `127.0.0.1:52880` for the extension. Websites can't use it, and all it can do is add a link.
- Something broke? Open an issue with the last few lines of `%APPDATA%\CepatSikitLah\app.log`.

No tracking, see [PRIVACY.md](PRIVACY.md). MIT license. Pull requests welcome.
