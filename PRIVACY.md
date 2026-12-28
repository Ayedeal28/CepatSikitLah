# Privacy policy

CepatSikitLah (the app and the browser extension) collects no data and sends nothing to its
authors or to any third party.

- **The extension** sees the link of a download you start, the page it came from, and the
  cookies for that link, so downloads that need you to be logged in still work. It sends these
  only to the CepatSikitLah app on your own computer (`127.0.0.1`), never over the internet.
- **The app** keeps those cookies only while that download is unfinished, so it can resume after
  a restart. On disk they are encrypted with Windows DPAPI, which only your Windows account on
  this PC can decrypt, and they are deleted as soon as the download finishes or is removed.
  Downloads from Incognito/private windows are never sent to the app. Your download list and
  settings are stored on your computer in `%APPDATA%\CepatSikitLah`.
- **Update check:** once at startup, the app asks GitHub
  (`api.github.com/repos/Ayedeal28/CepatSikitLah/releases/latest`) whether a newer version
  exists. No personal information is sent with that request.
- **VirusTotal:** only when you press a file's shield button, the app opens VirusTotal in your
  browser with that file's SHA-256 fingerprint in the address. The file itself is never sent.
- **Downloads and torrents** connect to the servers and peers needed to download what you
  asked for. As with any torrent client, peers can see your IP address while a torrent runs.
