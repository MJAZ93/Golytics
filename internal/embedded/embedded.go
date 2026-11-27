//go:build !linux

// Package embedded carries the Linux server binaries inside the binary used on the laptop,
// so `alwaysdevops install HOST` needs nothing else. The Linux build carries none.
package embedded

import "embed"

//go:embed bin/*
var files embed.FS

// Server returns the Linux binary for an architecture ("amd64", "arm64").
func Server(arch string) ([]byte, error) {
	return files.ReadFile("bin/alwaysdevops-linux-" + arch)
}
