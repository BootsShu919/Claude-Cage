package limaembed

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strings"

	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
)

// TemplateSource returns only the embedded native, digest-pinned release.
func TemplateSource() (string, []byte, error) {
	img, err := nativeTemplate()
	if err != nil {
		return "", nil, err
	}
	payload, err := assets.ReadFile("assets/lima-guestagent.Linux-" + guestArch() + ".gz")
	if err != nil {
		return "", nil, err
	}
	reader, err := gzip.NewReader(bytes.NewReader(payload))
	if err != nil {
		return "", nil, err
	}
	defer reader.Close()
	agent, err := io.ReadAll(reader)
	return img.Location, agent, err
}

// TemplateInputs reads only the embedded, release-pinned native image and
// guest agent. Project YAML, download caches and environment overrides are
// not authorities for the contents of a common disk.
func nativeTemplate() (limatype.Image, error) {
	const path = "assets/templates/_images/debian-13.yaml"
	data, err := assets.ReadFile(path)
	if err != nil {
		return limatype.Image{}, err
	}
	var config limatype.LimaYAML
	if err = limayaml.Unmarshal(data, &config, path); err != nil {
		return limatype.Image{}, err
	}
	for _, img := range config.Images {
		if string(img.Arch) != guestArch() || img.Variant != "genericcloud" {
			continue
		}
		return img, nil
	}
	return limatype.Image{}, ErrNoAssets
}

func TemplateInputs() (source [64]byte, agent [32]byte, err error) {
	img, err := nativeTemplate()
	if err != nil {
		return source, agent, err
	}
	value, ok := strings.CutPrefix(string(img.Digest), "sha512:")
	digest, e := hex.DecodeString(value)
	if !ok || e != nil || len(digest) != len(source) {
		return source, agent, ErrNoAssets
	}
	payload, e := assets.ReadFile("assets/lima-guestagent.Linux-" + guestArch() + ".gz")
	return [64]byte(digest), sha256.Sum256(payload), e
}
