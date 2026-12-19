package xmedia

import "testing"

func TestXParsing(t *testing.T) {
	for _, s := range []string{"https://x.com.evil.site/name/status/1", "https://x.com/home", "file:///etc/shadow", "https://user@x.com/i/status/42"} {
		if _, ok := PostURL(s); ok {
			t.Fatal(s)
		}
	}
	link, ok := PostURL("https://www.twitter.com/name/status/42/video/1?s=23")
	if !ok || link != "https://x.com/i/status/42" {
		t.Fatal(link)
	}
	items := ParseGallery([]byte(`[[2,{}],[3,"https://pbs.twimg.com/media/abc?format=jpg",{"tweet_id":42}],[3,"https://video.twimg.com/clip.mp4",{}],[3,"https://pbs.twimg.com/avatar.jpg",{}],[3,"https://pbs.twimg.com/media/quote",{"tweet_id":11}],[3,"http://127.0.0.1/",{}]]`), link)
	if len(items) != 2 || !items[0].Photo || items[1].Photo {
		t.Fatal(items)
	}
}
