package limaembed

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
)

// TemplateInputs reads only the embedded, release-pinned native image and
// guest agent. Project YAML, download caches and environment overrides are
// not authorities for the contents of a common disk.
func TemplateInputs() (source [64]byte, agent [32]byte, err error) {
	const path = "assets/templates/_images/debian-13.yaml"
	data, err := assets.ReadFile(path)
	if err != nil {
		return source, agent, err
	}
	var config limatype.LimaYAML
	if err = limayaml.Unmarshal(data, &config, path); err != nil {
		return source, agent, err
	}
	for _, img := range config.Images {
		if string(img.Arch) != guestArch() || img.Variant != "genericcloud" {
			continue
		}
		value, ok := strings.CutPrefix(string(img.Digest), "sha512:")
		digest, e := hex.DecodeString(value)
		if !ok || e != nil || len(digest) != len(source) {
			return source, agent, ErrNoAssets
		}
		payload, e := assets.ReadFile("assets/lima-guestagent.Linux-" + guestArch() + ".gz")
		return [64]byte(digest), sha256.Sum256(payload), e
	}
	return source, agent, ErrNoAssets
}
