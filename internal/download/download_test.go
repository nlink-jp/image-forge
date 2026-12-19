package download

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCivitaiTokenURL(t *testing.T) {
	base := "https://civitai.com/api/download/models/123"
	if got := civitaiTokenURL(base, "abc"); got != base+"?token=abc" {
		t.Errorf("token append: got %q", got)
	}
	if got := civitaiTokenURL("https://x/y?a=1", "t k"); got != "https://x/y?a=1&token=t+k" {
		t.Errorf("existing query: got %q", got)
	}
	if got := civitaiTokenURL(base, ""); got != base {
		t.Errorf("no token should be unchanged: got %q", got)
	}
}

func TestRedactURL(t *testing.T) {
	if got := redactURL("https://civitai.com/api/download/models/1?token=secret"); got != "https://civitai.com/api/download/models/1?…" {
		t.Errorf("token not redacted: got %q", got)
	}
	if got := redactURL("https://hf.co/x/y"); got != "https://hf.co/x/y" {
		t.Errorf("no-query url should be unchanged: got %q", got)
	}
}

func TestPickCivitaiFile(t *testing.T) {
	files := []civitaiFile{
		{Name: "vae.safetensors", Type: "VAE", DownloadURL: "u1"},
		{Name: "model.safetensors", Type: "Model", Primary: true, DownloadURL: "u2"},
	}
	if f := pickCivitaiFile(files); f == nil || f.Name != "model.safetensors" {
		t.Errorf("expected primary model, got %+v", f)
	}
	// falls back to Model type when nothing is primary
	files[1].Primary = false
	if f := pickCivitaiFile(files); f == nil || f.Type != "Model" {
		t.Errorf("expected Model-type fallback, got %+v", f)
	}
	if f := pickCivitaiFile(nil); f != nil {
		t.Error("expected nil for no files")
	}
}

func TestResolve(t *testing.T) {
	cases := []struct {
		ref      string
		wantURL  string
		wantName string
		wantErr  bool
	}{
		{
			ref:      "hf:second-state/stable-diffusion-v1-5-GGUF/model-Q8_0.gguf",
			wantURL:  "https://huggingface.co/second-state/stable-diffusion-v1-5-GGUF/resolve/main/model-Q8_0.gguf",
			wantName: "model-Q8_0.gguf",
		},
		{
			ref:      "hf:owner/repo/sub/dir/file.safetensors",
			wantURL:  "https://huggingface.co/owner/repo/resolve/main/sub/dir/file.safetensors",
			wantName: "file.safetensors",
		},
		{
			ref:      "https://example.com/a/model.safetensors",
			wantURL:  "https://example.com/a/model.safetensors",
			wantName: "model.safetensors",
		},
		{ref: "hf:owner/repo", wantErr: true}, // missing file
		{ref: "civitai:12345", wantErr: true}, // unsupported
		{ref: "just-a-name", wantErr: true},
	}
	for _, c := range cases {
		url, name, err := Resolve(c.ref)
		if c.wantErr {
			if err == nil {
				t.Errorf("%q: expected error", c.ref)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: unexpected error: %v", c.ref, err)
			continue
		}
		if url != c.wantURL || name != c.wantName {
			t.Errorf("%q: got (%q,%q), want (%q,%q)", c.ref, url, name, c.wantURL, c.wantName)
		}
	}
}

func TestNormSHA256(t *testing.T) {
	sum := "868FE7B343CC8F3A19DBCFCAFBC3D5F888802BE3F89BD81B65B3621A066CE8F3"
	if got := normSHA256(`"` + sum + `"`); got != strings.ToLower(sum) {
		t.Errorf("quoted upper-case sha256: got %q", got)
	}
	for _, bad := range []string{"", `"3d4abc01afb763dfa4a07acb64107a80f90e0527"`, `W/"abc"`, sum + "00"} {
		if got := normSHA256(bad); got != "" {
			t.Errorf("%q: got %q, want empty", bad, got)
		}
	}
}

func TestHFWant(t *testing.T) {
	const sum = "868fe7b343cc8f3a19dbcfcafbc3d5f888802be3f89bd81b65b3621a066ce8f3"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("method %s: HFWant must not download", r.Method)
		}
		switch r.URL.Path {
		case "/old/repo/resolve/main/ae.safetensors": // a renamed repository
			w.Header().Set("Location", "/new/repo/resolve/main/ae.safetensors")
			w.WriteHeader(http.StatusTemporaryRedirect)
		case "/new/repo/resolve/main/ae.safetensors": // LFS: headers on the CDN redirect
			w.Header().Set("X-Linked-Etag", `"`+sum+`"`)
			w.Header().Set("X-Linked-Size", "336211292")
			w.Header().Set("Location", "https://cdn.example/blob")
			w.WriteHeader(http.StatusFound)
		case "/new/repo/resolve/main/README.md": // kept in git: a sha1
			w.Header().Set("X-Linked-Etag", `"3d4abc01afb763dfa4a07acb64107a80f90e0527"`)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	got, err := HFWant(srv.URL+"/old/repo/resolve/main/ae.safetensors", "")
	if err != nil || got != (Want{SHA256: sum, Size: 336211292}) {
		t.Errorf("LFS via rename: got %+v err=%v", got, err)
	}
	got, err = HFWant(srv.URL+"/new/repo/resolve/main/README.md", "")
	if err != nil || got.Known() {
		t.Errorf("git file: got %+v err=%v, want unknown", got, err)
	}
	if _, err = HFWant(srv.URL+"/missing", ""); err == nil {
		t.Error("404: want an error")
	}
}

func TestFetchVerifies(t *testing.T) {
	body := []byte("weights")
	h := sha256.Sum256(body)
	sum := hex.EncodeToString(h[:])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(body)
	}))
	defer srv.Close()
	dir := t.TempDir()

	dest := filepath.Join(dir, "ok.safetensors")
	if err := Fetch(srv.URL, dest, "", Want{SHA256: sum, Size: int64(len(body))}, nil); err != nil {
		t.Fatalf("matching file: %v", err)
	}
	if b, _ := os.ReadFile(dest); string(b) != "weights" {
		t.Errorf("dest holds %q", b)
	}

	bad := filepath.Join(dir, "bad.safetensors")
	other := strings.Repeat("0", 64)
	err := Fetch(srv.URL, bad, "", Want{SHA256: other}, nil)
	if !errors.Is(err, ErrMismatch) {
		t.Fatalf("mismatch: err=%v", err)
	}
	for _, p := range []string{bad, bad + ".part"} {
		if _, serr := os.Stat(p); !os.IsNotExist(serr) {
			t.Errorf("%s left behind after a mismatch", filepath.Base(p))
		}
	}
	if err := Fetch(srv.URL, filepath.Join(dir, "size.safetensors"), "", Want{SHA256: sum, Size: 99}, nil); !errors.Is(err, ErrMismatch) {
		t.Errorf("size mismatch: err=%v", err)
	}
}

// A .part as long as the file (its check was interrupted) is checked and
// kept without asking the server for anything past its end; one that is the
// right length but the wrong bytes, or longer, is dropped and fetched again.
func TestFetchFinishesAWholePart(t *testing.T) {
	body := []byte("weights")
	h := sha256.Sum256(body)
	want := Want{SHA256: hex.EncodeToString(h[:]), Size: int64(len(body))}
	var ranged int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			ranged++
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Write(body)
	}))
	defer srv.Close()
	dir := t.TempDir()

	for _, c := range []struct{ name, part string }{
		{"whole", "weights"},
		{"same length, other bytes", "WEIGHTS"},
		{"longer", "weights and more"},
	} {
		dest := filepath.Join(dir, "m.safetensors")
		os.Remove(dest)
		if err := os.WriteFile(dest+".part", []byte(c.part), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := Fetch(srv.URL, dest, "", want, nil); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if b, _ := os.ReadFile(dest); string(b) != "weights" {
			t.Errorf("%s: dest holds %q", c.name, b)
		}
		if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
			t.Errorf("%s: .part left behind", c.name)
		}
	}
	if ranged != 0 {
		t.Errorf("asked the server for a range %d times", ranged)
	}
}

// Without a size to check against, a 416 drops the .part so the next attempt
// starts over instead of failing the same way every time.
func TestFetchStartsOverOn416(t *testing.T) {
	body := []byte("weights")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Write(body)
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "m.safetensors")
	if err := os.WriteFile(dest+".part", []byte("weights"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Fetch(srv.URL, dest, "", Want{}, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dest); string(b) != "weights" {
		t.Errorf("dest holds %q", b)
	}
}

// A whole .part from a source that gives only a hash (Civitai) is kept on
// the 416 its range request gets, not downloaded again.
func TestFetchKeepsAWholePartKnownByHashOnly(t *testing.T) {
	body := []byte("weights")
	h := sha256.Sum256(body)
	var full int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		full++
		w.Write(body)
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "m.safetensors")
	if err := os.WriteFile(dest+".part", body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Fetch(srv.URL, dest, "", Want{SHA256: hex.EncodeToString(h[:])}, nil); err != nil {
		t.Fatal(err)
	}
	if full != 0 {
		t.Errorf("downloaded the file again %d times", full)
	}
	if b, _ := os.ReadFile(dest); string(b) != "weights" {
		t.Errorf("dest holds %q", b)
	}
}
