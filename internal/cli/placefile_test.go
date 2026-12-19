package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nlink-jp/image-forge/internal/download"
)

// fakeSum hashes by content without SHA-256: tests name files by what they hold.
func fakeSum(calls *int) func(string) (string, error) {
	return func(p string) (string, error) {
		*calls++
		b, err := os.ReadFile(p)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
}

const (
	sumA = "aaaaaaaaaaaa0000000000000000000000000000000000000000000000000000"
	sumB = "bbbbbbbbbbbb0000000000000000000000000000000000000000000000000000"
)

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPlaceFile(t *testing.T) {
	t.Run("absent: stored under its name", func(t *testing.T) {
		dir := t.TempDir()
		var n int
		dest, have, err := placeFile(dir, "ae.safetensors", download.Want{SHA256: sumA}, fakeSum(&n))
		if err != nil || have || dest != filepath.Join(dir, "ae.safetensors") || n != 0 {
			t.Fatalf("got %q have=%v err=%v hashed=%d", dest, have, err, n)
		}
	})
	t.Run("same file under the name: reused", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "ae.safetensors"), sumA)
		var n int
		dest, have, err := placeFile(dir, "ae.safetensors", download.Want{SHA256: sumA}, fakeSum(&n))
		if err != nil || !have || dest != filepath.Join(dir, "ae.safetensors") {
			t.Fatalf("got %q have=%v err=%v", dest, have, err)
		}
	})
	t.Run("another file under the name: stored beside it", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "ae.safetensors"), sumA) // the FLUX.1 VAE
		var n int
		dest, have, err := placeFile(dir, "ae.safetensors", download.Want{SHA256: sumB}, fakeSum(&n))
		want := filepath.Join(dir, "ae-bbbbbbbbbbbb.safetensors")
		if err != nil || have || dest != want {
			t.Fatalf("got %q have=%v err=%v, want %q", dest, have, err, want)
		}
	})
	t.Run("the other file already beside it: reused", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "ae.safetensors"), sumA)
		writeFile(t, filepath.Join(dir, "ae-bbbbbbbbbbbb.safetensors"), sumB)
		var n int
		dest, have, err := placeFile(dir, "ae.safetensors", download.Want{SHA256: sumB}, fakeSum(&n))
		if err != nil || !have || dest != filepath.Join(dir, "ae-bbbbbbbbbbbb.safetensors") {
			t.Fatalf("got %q have=%v err=%v", dest, have, err)
		}
	})
	t.Run("size differs: decided without hashing", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "ae.safetensors"), sumA)
		var n int
		_, have, err := placeFile(dir, "ae.safetensors", download.Want{SHA256: sumA, Size: 1}, fakeSum(&n))
		if err != nil || have || n != 0 {
			t.Fatalf("have=%v err=%v hashed=%d", have, err, n)
		}
	})
	t.Run("source gives no hash: reused as before", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "model.safetensors"), "x")
		var n int
		dest, have, err := placeFile(dir, "model.safetensors", download.Want{}, fakeSum(&n))
		if err != nil || !have || dest != filepath.Join(dir, "model.safetensors") || n != 0 {
			t.Fatalf("got %q have=%v err=%v hashed=%d", dest, have, err, n)
		}
	})
	t.Run("hash error is reported", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "ae.safetensors"), sumA)
		boom := errors.New("boom")
		_, _, err := placeFile(dir, "ae.safetensors", download.Want{SHA256: sumA}, func(string) (string, error) { return "", boom })
		if !errors.Is(err, boom) {
			t.Fatalf("err=%v", err)
		}
	})
}

func TestWantOrLocal(t *testing.T) {
	dir := t.TempDir()
	have := filepath.Join(dir, "have.safetensors")
	if err := os.WriteFile(have, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	known := download.Want{SHA256: strings.Repeat("a", 64)}
	if w, err := wantOrLocal(known, nil, have); err != nil || w != known {
		t.Errorf("source answered: got %+v, %v", w, err)
	}
	offline := errors.New("offline")
	if w, err := wantOrLocal(download.Want{}, offline, have); err != nil || w.Known() {
		t.Errorf("file on disk: got %+v, %v; want an unknown want and no error", w, err)
	}
	if _, err := wantOrLocal(download.Want{}, offline, filepath.Join(dir, "missing.safetensors")); !errors.Is(err, offline) {
		t.Errorf("nothing on disk: got %v, want the source's error", err)
	}
}
