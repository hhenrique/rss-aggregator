package fetch

import (
	"net/url"
	"slices"
	"testing"
)

func TestIconLinks(t *testing.T) {
	base, err := url.Parse("https://site.example/news/")
	if err != nil {
		t.Fatal(err)
	}
	got := iconLinks([]byte(`<link rel="icon" href="/small.png" sizes="16x16"><link rel="icon" href="/logo.svg">
		<link rel="apple-touch-icon" href="touch.png"><link rel="icon" sizes="512x512" href="/huge.png">
		<link rel="stylesheet" href="/a.css"><link rel="icon" href="data:image/png;base64,AA">`), base)
	want := []string{"https://site.example/news/touch.png", "https://site.example/huge.png", "https://site.example/small.png"}
	if !slices.Equal(got, want) {
		t.Errorf("iconLinks = %q, want %q", got, want)
	}
}

func TestPublicOnly(t *testing.T) {
	for address, ok := range map[string]bool{
		"93.184.216.34:443": true, "[2606:2800:220:1::1]:443": true,
		"127.0.0.1:80": false, "[::1]:80": false, "192.168.1.1:80": false, "10.0.0.1:80": false,
		"169.254.169.254:80": false, "[::ffff:127.0.0.1]:80": false, "[fd00::1]:80": false, "0.0.0.0:80": false,
	} {
		if err := publicOnly("tcp", address, nil); (err == nil) != ok {
			t.Errorf("publicOnly(%s) = %v", address, err)
		}
	}
}
