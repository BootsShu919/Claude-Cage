package desktopseed

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

type response string

func TestReleaseRedirects(t *testing.T) {
	req := func(url string) *http.Request {
		r, err := http.NewRequest("GET", url, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	const image = "/images/cloud/trixie/pinned.qcow2"
	source := req("https://cloud.debian.org" + image)
	mirror := req("https://gemmei.ftp.acc.umu.se" + image)
	if checkRedirect(mirror, []*http.Request{source}) != nil || checkRedirect(req("https://release-assets.githubusercontent.com/file?sig=1"), []*http.Request{req("https://github.com/download")}) != nil {
		t.Fatal("release redirect blocked")
	}
	for _, bad := range []string{"http://gemmei.ftp.acc.umu.se" + image, mirror.URL.String() + "?url=other", mirror.URL.String() + ".other", "https://user@gemmei.ftp.acc.umu.se" + image, "https://gemmei.ftp.acc.umu.se.example.net" + image, "https://gemmei.ftp.acc.umu.se:8080" + image, "https://127.0.0.1" + image} {
		if checkRedirect(req(bad), []*http.Request{source}) == nil {
			t.Fatal("unexpected redirect", bad)
		}
	}
	if checkRedirect(mirror, []*http.Request{req("https://deb.debian.org" + image)}) == nil || checkRedirect(mirror, []*http.Request{source, source, source, source}) == nil {
		t.Fatal("invalid origin or excessive redirects")
	}
}

func (s response) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(s)))}, nil
}

func TestPackageBoundary(t *testing.T) {
	sha := fmt.Sprintf("%x", sha256.Sum256([]byte("valid")))
	line := func(path string) string { return "NEED " + path + " " + sha + "\r\n" }
	ok := line("debian/pool/main/g/git/git_1%2b1%7eu1.deb")
	files, err := dependencies([]byte(ok))
	if err != nil || len(files) != 1 || files[0].url != "https://deb.debian.org/debian/pool/main/g/git/git_1+1~u1.deb" {
		t.Fatal(files, err)
	}
	for _, bad := range []string{"", ok + ok, ok[:len(ok)-4], line("debian/pool/main/%2e%2e/a.deb"), line("debian/pool/main/evil%5cname.deb"), line("debian/pool/main/a.deb:stream.deb"), line("node_24.x/pool/main/g/git/git.deb"), line("https://example.org/a.deb")} {
		if _, err = dependencies([]byte(bad)); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	dst := t.TempDir() + "/download"
	for _, s := range []response{"valid", "wrong", ""} {
		err = fetch(t.Context(), &http.Client{Transport: s}, dst, files[0])
		if (err == nil) != (s == "valid") {
			t.Fatal(s, err)
		}
	}
	for _, f := range inputs() {
		if !strings.HasPrefix(f.url, "https://") || !strings.Contains(f.name, "/dists/") && len(f.digest) != 64 {
			t.Fatal(f.name)
		}
	}
}
