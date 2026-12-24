package desktopclient

import "github.com/Lee-xeo/Claude-Cage/internal/host"

func WritePrivate(path string, v any) error { return host.WritePrivateJSON(path, v) }
