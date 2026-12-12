package cardurl

import "testing"

func TestRender_ValuesStayInTheirComponents(t *testing.T) {
	const pattern = "https://music.test/a/{album}?q={artist}&tag={track}#fixed"
	values := map[string]string{"album": "A/B", "artist": "a&b=c#d", "track": "{artist}"}
	if got, ok := Render(pattern, values); !ok || got != "https://music.test/a/A%2FB?q=a%26b%3Dc%23d&tag=%7Bartist%7D#fixed" {
		t.Fatalf("rendered reference: %q", got)
	}
}

func TestRender_PreservesStaticReferenceBytes(t *testing.T) {
	const ref = "HTTPS://music.test:00443/A%2fb?q=one%20two&signature=a%2B9%3d#cover"
	if got, ok := RenderHTTPS(ref, nil); !ok || got != ref {
		t.Fatalf("changed static reference: %q", got)
	}
}

func TestParseWeb_RejectsUnusablePorts(t *testing.T) {
	for _, raw := range []string{
		"https://music.test:65536/cover", "https://music.test:0/cover", "https://music.test:/cover",
		"https://[2001:db8::1]:notaport/cover",
	} {
		if _, ok := ParseWeb(raw); ok {
			t.Errorf("accepted %q", raw)
		}
	}
	if _, ok := ParseWeb("https://[2001:db8::1]:65535/cover"); !ok {
		t.Fatal("valid port rejected")
	}
}

func TestRender_RejectsBrokenReferences(t *testing.T) {
	values := map[string]string{"track": "2f", "album": ".."}
	for _, pattern := range []string{
		"https://{track}/", "https://u:p@music.test/x", "//music.test/x",
		"https://music.test/{missing}", "https://music.test/{album}",
		"https://music.test/x?{track}=x", "https://music.test/x?q=x;{track}=x",
		"https://music.test/x#{track}", "https://music.test/%{track}",
		"https://music.test/a\u00a0b", "https://music.test/a\x7fb", "https://music.test\\x",
	} {
		if got, ok := Render(pattern, values); ok || got != "" {
			t.Errorf("accepted %q: %q", pattern, got)
		}
	}
}
