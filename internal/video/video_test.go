package video

import "testing"

func TestIsVideoPage(t *testing.T) {
	for link, want := range map[string]bool{
		"https://www.youtube.com/watch?v=dQw4w9WgXcQ": true,
		"https://youtu.be/dQw4w9WgXcQ":                true,
		"https://m.youtube.com/watch?v=abc":           true,
		"https://music.youtube.com/watch?v=abc":       true,
		"https://vimeo.com/123456":                    true,
		"https://www.youtube.com/":                    false, // the home page
		"https://example.com/video.mp4":               false, // a plain file: the normal engine
		"https://notyoutube.com/watch?v=1":            false,
		"ftp://youtube.com/watch?v=1":                 false,
	} {
		if got := IsVideoPage(link); got != want {
			t.Errorf("IsVideoPage(%q) = %v, want %v", link, got, want)
		}
	}
}

func TestParseProgress(t *testing.T) {
	d, s, sp := parseProgress("1048576 10485760 524288.5")
	if d != 1048576 || s != 10485760 || sp != 524288 {
		t.Fatalf("got %d %d %d", d, s, sp)
	}
	d, s, sp = parseProgress("2048 NA NA") // yt-dlp writes NA for unknowns
	if d != 2048 || s != -1 || sp != 0 {
		t.Fatalf("NA: got %d %d %d", d, s, sp)
	}
}

func TestTemporaryErrors(t *testing.T) {
	for msg, want := range map[string]bool{
		"unable to download video data: HTTP Error 403: Forbidden": true,
		"Read timed out.":                       true,
		"[youtube] abc: Video unavailable":      false,
		"Unsupported URL: https://example.com/": false,
	} {
		if got := temporary(msg); got != want {
			t.Errorf("temporary(%q) = %v, want %v", msg, got, want)
		}
	}
}

func TestFriendlyErrors(t *testing.T) {
	if got := friendly("[youtube] abc: Sign in to confirm you're not a bot"); got == "" || got[:4] == "yt-d" {
		t.Errorf("sign-in error not explained: %q", got)
	}
	if got := friendly("something new"); got != "yt-dlp: something new" {
		t.Errorf("unknown error: %q", got)
	}
}
