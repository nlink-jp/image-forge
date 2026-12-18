package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nlink-jp/image-forge/internal/download"
)

// placeFile decides where a downloaded file goes in dir and whether the bytes
// already there are that file. name is the name it would be stored under (the
// upstream basename, or the registry name for a single-file model).
//
// Upstream basenames are not unique: ae.safetensors is the FLUX.1 VAE in one
// repository and the FLUX.2 VAE in another, and diffusion_pytorch_model
// .safetensors is whatever a diffusers folder holds. A file found under the
// name is therefore reused only when it is the one the source describes (its
// SHA-256, and its size when the source gives one). Otherwise the file is
// stored beside it as <stem>-<first 12 hex of its SHA-256><ext>, which names
// those bytes and nothing else.
//
// A source that gives no SHA-256 (a small file kept in git, a plain URL)
// leaves nothing to compare: a file under the name is reused as before.
// sum hashes a file; it is a parameter so tests need not hash real weights.
func placeFile(dir, name string, want download.Want, sum func(string) (string, error)) (dest string, have bool, err error) {
	primary := filepath.Join(dir, name)
	if !haveFile(primary) {
		return primary, false, nil
	}
	if !want.Known() {
		return primary, true, nil
	}
	ok, err := isWanted(primary, want, sum)
	if err != nil || ok {
		return primary, ok, err
	}
	ext := filepath.Ext(name)
	alt := filepath.Join(dir, strings.TrimSuffix(name, ext)+"-"+want.SHA256[:12]+ext)
	if haveFile(alt) {
		ok, err := isWanted(alt, want, sum)
		if err != nil {
			return "", false, err
		}
		if ok {
			return alt, true, nil
		}
	}
	return alt, false, nil
}

// isWanted reports whether the file at p is the one want describes. A size
// that differs settles it without reading the file.
func isWanted(p string, want download.Want, sum func(string) (string, error)) (bool, error) {
	if want.Size > 0 {
		fi, err := os.Stat(p)
		if err != nil {
			return false, err
		}
		if fi.Size() != want.Size {
			return false, nil
		}
	}
	fmt.Fprintf(os.Stderr, "checking %s against the source\n", filepath.Base(p))
	got, err := sum(p)
	if err != nil {
		return false, err
	}
	return got == want.SHA256, nil
}
