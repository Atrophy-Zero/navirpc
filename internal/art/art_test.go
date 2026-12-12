package art

import "testing"

func TestTemplate(t *testing.T) {
	tp := Template{Pattern: "https://art/{albumid}.jpg"}
	if url, ok := tp.Resolve(Meta{AlbumID: "x"}, nil); !ok || url != "https://art/x.jpg" {
		t.Fatalf("template: ok=%v url=%q", ok, url)
	}
	if _, ok := tp.Resolve(Meta{}, nil); ok {
		t.Fatal("template should miss when a used placeholder has no value")
	}
}

type countProvider struct {
	url   string
	calls int
}

func (c *countProvider) Resolve(Meta, Getter) (string, bool) {
	c.calls++
	if c.url == "" {
		return "", false
	}
	return c.url, true
}

func TestChain_FirstHitWins(t *testing.T) {
	first := &countProvider{url: "a"}
	second := &countProvider{url: "b"}
	url, ok := Chain([]legacyProvider{first, second}, Meta{AlbumID: "id"}, nil)
	if !ok || url != "a" || second.calls != 0 {
		t.Fatalf("first hit should win and short-circuit: url=%q secondCalls=%d", url, second.calls)
	}
}

func TestKey(t *testing.T) {
	if k := Key(Meta{AlbumID: "al", RGID: "rg", Artist: "x", Album: "y"}); k != "al" {
		t.Fatalf("albumid should win, got %q", k)
	}
	if k := Key(Meta{RGID: "rg", Artist: "x", Album: "y"}); k != "rg" {
		t.Fatalf("rgid should beat the name fallback, got %q", k)
	}
	if k := Key(Meta{Artist: "x", Album: "y"}); k != "x - y" {
		t.Fatalf("name fallback should join artist and album, got %q", k)
	}
	if k := Key(Meta{}); k != "" {
		t.Fatalf("no usable identity should give no key, got %q", k)
	}
}
