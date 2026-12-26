package desktopseed

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/limaembed"
	"github.com/Lee-xeo/Claude-Cage/internal/templatestore"
)

type Builder struct {
	Runtime, Common string
	OpenTransport   func(context.Context) (http.RoundTripper, error)
	Log             io.Writer
	agent           []byte
	dir             string
}

func Revision(common string) [32]byte {
	return sha256.Sum256([]byte(guest + packages + nodeKey + common))
}

func (b *Builder) Close() {
	if b.dir != "" {
		os.RemoveAll(b.dir)
	}
}

func (b *Builder) Build(ctx context.Context, r templatestore.Recipe, target string) error {
	if r.Builder != Revision(b.Common) || b.dir != "" || !filepath.IsAbs(b.Runtime) || b.OpenTransport == nil {
		return templatestore.ErrInvalid
	}
	source, pin, err := limaembed.TemplateInputs()
	if err != nil || source != r.SourceSHA512 || pin != r.Agent {
		return templatestore.ErrInvalid
	}
	store := filepath.Dir(filepath.Dir(target))
	if n, ok := host.FreeGiB(store); !ok || n < 16 {
		return errors.New("公共模板所在磁盘需预留 16 GiB 可用空间")
	}
	b.dir, err = os.MkdirTemp(store, ".desktop-")
	if err != nil {
		return err
	}
	if err = host.EnsurePrivateDir(b.dir); err != nil {
		return err
	}
	location, agent, err := limaembed.TemplateSource()
	if err != nil {
		return err
	}
	b.agent = agent
	tr, err := b.OpenTransport(ctx)
	if err != nil {
		return err
	}
	defer (&http.Client{Transport: tr}).CloseIdleConnections()
	fmt.Fprintln(b.Log, "Downloading verified desktop inputs...")
	if err = b.download(ctx, tr, append(inputs(), asset{"source.qcow2", location, fmt.Sprintf("%x", r.SourceSHA512)})); err != nil {
		return err
	}
	for n, s := range map[string]string{"packages.sh": packages, "common.sh": b.Common} {
		if err = os.WriteFile(filepath.Join(b.dir, "files", n), []byte(strings.ReplaceAll(s, "\r\n", "\n")), 0600); err != nil {
			return err
		}
	}
	data, err := b.run(ctx, "resolve", "", "")
	if err != nil {
		return err
	}
	files, err := dependencies(data)
	if err != nil {
		return err
	}
	if err = b.download(ctx, tr, files); err != nil {
		return err
	}
	return b.install(ctx, target)
}

func (b *Builder) install(ctx context.Context, target string) error {
	src, err := os.Open(filepath.Join(b.dir, "source.qcow2"))
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(target, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	if err = errors.Join(err, dst.Close()); err != nil {
		return err
	}
	if err = b.command(ctx, "qemu-img", "resize", "-f", "qcow2", target, "9G").Run(); err != nil {
		return err
	}
	_, err = b.run(ctx, "build", target, "")
	return err
}

func (b *Builder) Audit(ctx context.Context, r templatestore.Recipe, target, script string) error {
	if err := b.command(ctx, "qemu-img", "check", "-f", "qcow2", target).Run(); err != nil {
		return err
	}
	_, err := b.run(ctx, "audit", target, script)
	return err
}
