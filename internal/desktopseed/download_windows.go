package desktopseed

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"golang.org/x/sync/errgroup"
)

const nodeKey = "b42e0321dabdc24e892115da705cf061167eac12a317f23d329862d0aa0a271d"

type asset struct{ name, url, digest string }

func origin(name string) string {
	if strings.HasPrefix(name, "node_24.x/") {
		return "https://deb.nodesource.com/"
	}
	return "https://deb.debian.org/"
}

func inputs() []asset {
	pins := map[string]string{}
	for line := range strings.SplitSeq(cage.PublicToolPins(), "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		pins[k] = v
	}
	gh, cs, mise := pins["CAGE_GH_VERSION"], pins["CAGE_CODE_SERVER_VERSION"], pins["CAGE_MISE_VERSION"]
	files := []asset{
		{"gh.deb", "https://github.com/cli/cli/releases/download/v" + gh + "/gh_" + gh + "_linux_amd64.deb", pins["CAGE_GH_AMD64_SHA256"]},
		{"editor.deb", "https://github.com/coder/code-server/releases/download/v" + cs + "/code-server_" + cs + "_amd64.deb", pins["CAGE_CODE_SERVER_AMD64_SHA256"]},
		{"mise.tar.gz", "https://github.com/jdx/mise/releases/download/v" + mise + "/mise-v" + mise + "-linux-x64.tar.gz", pins["CAGE_MISE_AMD64_SHA256"]},
		{"nodesource.asc", "https://deb.nodesource.com/gpgkey/nodesource-repo.gpg.key", nodeKey},
	}
	// InRelease signatures and index digests are checked by APT in both guests.
	for _, r := range []string{"debian/dists/trixie", "debian-security/dists/trixie-security", "node_24.x/dists/nodistro"} {
		ext := "xz"
		if strings.HasPrefix(r, "node_") {
			ext = "gz"
		}
		for _, n := range []string{r + "/InRelease", r + "/main/binary-amd64/Packages." + ext} {
			files = append(files, asset{n, origin(n) + n, ""})
		}
	}
	return files
}

var poolName = regexp.MustCompile(`^(debian|debian-security|node_24\.x)/pool/([A-Za-z0-9+_~-][A-Za-z0-9+_.~-]*/)+[A-Za-z0-9][A-Za-z0-9+_.~-]*\.deb$`)

func dependencies(data []byte) ([]asset, error) {
	var result []asset
	seen := map[string]bool{}
	for line := range strings.SplitSeq(string(data), "\n") {
		if !strings.HasPrefix(line, "NEED ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return nil, errors.New("invalid package list")
		}
		n, err := url.PathUnescape(fields[1])
		sha, e := hex.DecodeString(fields[2])
		key := strings.ToLower(n)
		if strings.HasPrefix(n, "node_24.x/") && !strings.HasPrefix(n, "node_24.x/pool/main/n/nodejs/nodejs_24.") {
			return nil, errors.New("unexpected NodeSource package")
		}
		if err != nil || e != nil || len(sha) != 32 || !poolName.MatchString(n) || !filepath.IsLocal(filepath.FromSlash(n)) || seen[key] || len(result) >= 1200 {
			return nil, errors.New("invalid package request")
		}
		seen[key] = true
		result = append(result, asset{n, origin(n) + n, fields[2]})
	}
	if len(result) == 0 {
		return nil, errors.New("公共软件依赖列表为空")
	}
	return result, nil
}

func fetch(ctx context.Context, c *http.Client, dst string, a asset) error {
	var h hash.Hash = sha256.New()
	limit := int64(384 << 20)
	switch len(a.digest) {
	case 128:
		h = sha512.New()
		limit = 1 << 30
	case 64:
	case 0:
		if !strings.Contains(a.name, "/dists/") {
			return errors.New("missing checksum")
		}
		limit = 24 << 20
	default:
		return errors.New("invalid checksum")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", a.url, nil)
	if err != nil {
		return err
	}
	res, err := c.Do(req)
	if err != nil {
		return errors.New("公共软件下载失败，请检查项目代理")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	n, err := io.Copy(io.MultiWriter(h, f), io.LimitReader(res.Body, limit+1))
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if n == 0 || n > limit || a.digest != "" && a.digest != hex.EncodeToString(h.Sum(nil)) {
		return errors.New("公共软件大小或摘要不匹配")
	}
	return nil
}

func checkRedirect(r *http.Request, via []*http.Request) error {
	if len(via) > 0 && len(via) <= 3 && r.URL.Scheme == "https" && r.URL.User == nil {
		from, to := via[0].URL, r.URL
		switch from.Host {
		case "cloud.debian.org":
			// The pinned Debian cloud image is served by a mirror via HTTP 302.
			// Keep the exact image path and digest, without admitting other URLs.
			if (to.Host == from.Host || to.Host == "gemmei.ftp.acc.umu.se") && to.EscapedPath() == from.EscapedPath() && to.RawQuery == from.RawQuery {
				return nil
			}
		case "github.com":
			if to.Host == from.Host || to.Host == "release-assets.githubusercontent.com" {
				return nil
			}
		default:
			if to.Host == from.Host {
				return nil
			}
		}
	}
	return errors.New("unexpected redirect")
}

func (b *Builder) download(ctx context.Context, tr http.RoundTripper, files []asset) error {
	if tr == nil {
		return errors.New("missing download transport")
	}
	c := &http.Client{Transport: tr, Timeout: 10 * time.Minute, CheckRedirect: checkRedirect}
	var mu sync.Mutex
	count := 0
	g, work := errgroup.WithContext(ctx)
	g.SetLimit(6)
	for _, a := range files {
		if work.Err() != nil {
			break
		}
		g.Go(func() error {
			path := filepath.Join(b.dir, "files", a.name)
			if a.name == "source.qcow2" {
				path = filepath.Join(b.dir, a.name)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return err
			}
			var err error
			for attempt := 0; attempt < 3; attempt++ {
				if err = work.Err(); err != nil {
					return err
				}
				if err = fetch(work, c, path, a); err == nil {
					mu.Lock()
					count++
					if count%50 == 0 {
						fmt.Fprintf(b.Log, "Desktop packages: %d/%d\n", count, len(files))
					}
					mu.Unlock()
					return nil
				}
			}
			return fmt.Errorf("公共软件 %s: %w", filepath.Base(path), err)
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	return ctx.Err()
}
