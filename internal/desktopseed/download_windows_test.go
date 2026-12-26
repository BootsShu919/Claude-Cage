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
