// Package download fetches model files from Hugging Face, Civitai, or direct
// URLs. Tokens are supplied by the caller (never stored here).
package download

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
)

// Want is what the source says a file is: its SHA-256 (lowercase hex) and its
// size in bytes. An empty SHA256 means the source did not say, and a Size of
// 0 means the size is unknown.
type Want struct {
	SHA256 string
	Size   int64
}

// Known reports whether the source gave a SHA-256 to check against.
func (w Want) Known() bool { return w.SHA256 != "" }

// ErrMismatch is returned when downloaded bytes are not the file the source
// described.
var ErrMismatch = errors.New("download does not match the source's SHA-256")

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// normSHA256 lowercases a SHA-256 written in hex and drops ETag quotes; it
// returns "" for anything that is not 64 hex digits (a git sha1 ETag, a weak
// ETag, an empty field).
func normSHA256(s string) string {
	s = strings.ToLower(strings.Trim(strings.TrimSpace(s), `"`))
	if !sha256Hex.MatchString(s) {
		return ""
	}
	return s
}

// HFWant asks Hugging Face what an LFS file is, without downloading it: a HEAD
// on the resolve URL answers with X-Linked-Etag (the file's SHA-256) and
// X-Linked-Size. A redirect within huggingface.co (a renamed repository) is
// followed; one to the storage CDN is not, since the headers are already on
// the redirect itself. A small file kept in git rather than LFS carries its
// git sha1 there instead, which is not a SHA-256: the result is then Want{}
// with no error, and the caller cannot check that file.
func HFWant(resolveURL, token string) (Want, error) {
	client := &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	u := resolveURL
	for hop := 0; hop < 5; hop++ {
		req, err := http.NewRequest(http.MethodHead, u, nil)
		if err != nil {
			return Want{}, err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err != nil {
			return Want{}, err
		}
		resp.Body.Close()
		if sum := normSHA256(resp.Header.Get("X-Linked-Etag")); sum != "" {
			var size int64
			fmt.Sscan(resp.Header.Get("X-Linked-Size"), &size)
			return Want{SHA256: sum, Size: size}, nil
		}
		if resp.StatusCode < 300 || resp.StatusCode >= 400 {
			if resp.StatusCode >= 400 {
				return Want{}, fmt.Errorf("download %s: HTTP %d", redactURL(u), resp.StatusCode)
			}
			return Want{}, nil
		}
		next, err := url.Parse(resp.Header.Get("Location"))
		if err != nil {
			return Want{}, err
		}
		base, _ := url.Parse(u)
		nu := base.ResolveReference(next)
		if nu.Host != base.Host {
			return Want{}, nil // to storage, without the headers: nothing to check
		}
		u = nu.String()
	}
	return Want{}, nil
}

// FileSHA256 returns the SHA-256 of the file at p, in lowercase hex.
func FileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Resolve converts a model reference into a download URL and a suggested
// filename. Supported forms:
//
//	hf:owner/repo/path/to/file   -> Hugging Face resolve URL
//	https://... or http://...    -> used as-is
func Resolve(ref string) (url, filename string, err error) {
	switch {
	case strings.HasPrefix(ref, "hf:"):
		spec := strings.TrimPrefix(ref, "hf:")
		parts := strings.SplitN(spec, "/", 3)
		if len(parts) < 3 || parts[2] == "" {
			return "", "", fmt.Errorf("hf ref must be owner/repo/file, got %q", ref)
		}
		owner, repo, file := parts[0], parts[1], parts[2]
		url = fmt.Sprintf("https://huggingface.co/%s/%s/resolve/main/%s", owner, repo, file)
		return url, path.Base(file), nil
	case strings.HasPrefix(ref, "https://"), strings.HasPrefix(ref, "http://"):
		return ref, path.Base(ref), nil
	default:
		return "", "", fmt.Errorf("unsupported model reference %q (use hf:owner/repo/file or a URL)", ref)
	}
}

type civitaiFile struct {
	Name        string  `json:"name"`
	Type        string  `json:"type"`
	Primary     bool    `json:"primary"`
	DownloadURL string  `json:"downloadUrl"`
	SizeKB      float64 `json:"sizeKB"`
	Hashes      struct {
		SHA256 string `json:"SHA256"`
	} `json:"hashes"`
}

type civitaiVersion struct {
	Files []civitaiFile `json:"files"`
}

// CivitaiResolve looks up a Civitai model-version by id and returns the primary
// file's download URL (with the token embedded, since Civitai downloads require
// auth), its filename and its SHA-256 as Civitai records it. The token is also
// sent for the metadata request so gated versions resolve. Civitai gives the
// size only in rounded kilobytes, so Want.Size stays 0 and the hash decides.
func CivitaiResolve(versionID, token string) (downloadURL, filename string, want Want, err error) {
	if strings.TrimSpace(versionID) == "" {
		return "", "", Want{}, errors.New("civitai: a model-version id is required")
	}
	api := "https://civitai.com/api/v1/model-versions/" + url.PathEscape(versionID)
	req, err := http.NewRequest(http.MethodGet, api, nil)
	if err != nil {
		return "", "", Want{}, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", Want{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", Want{}, fmt.Errorf("civitai: model-version %s: HTTP %d", versionID, resp.StatusCode)
	}
	var v civitaiVersion
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		return "", "", Want{}, fmt.Errorf("civitai: decode metadata: %w", err)
	}
	f := pickCivitaiFile(v.Files)
	if f == nil {
		return "", "", Want{}, fmt.Errorf("civitai: no downloadable file for version %s", versionID)
	}
	return civitaiTokenURL(f.DownloadURL, token), f.Name, Want{SHA256: normSHA256(f.Hashes.SHA256)}, nil
}

// pickCivitaiFile chooses the primary file, else the first Model-type file, else
// the first file with a download URL.
func pickCivitaiFile(files []civitaiFile) *civitaiFile {
	for i := range files {
		if files[i].Primary && files[i].DownloadURL != "" {
			return &files[i]
		}
	}
	for i := range files {
		if files[i].Type == "Model" && files[i].DownloadURL != "" {
			return &files[i]
		}
	}
	for i := range files {
		if files[i].DownloadURL != "" {
			return &files[i]
		}
	}
	return nil
}

// redactURL drops the query string so tokens (e.g. ?token=) never leak into logs
// or error messages.
func redactURL(u string) string {
	if i := strings.IndexByte(u, '?'); i >= 0 {
		return u[:i] + "?…"
	}
	return u
}

// civitaiTokenURL appends the API token as a query parameter — Civitai's download
// auth. (It processes the token before redirecting to a signed CDN URL.)
func civitaiTokenURL(base, token string) string {
	if token == "" {
		return base
	}
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	return base + sep + "token=" + url.QueryEscape(token)
}

// Fetch downloads url to dest atomically (via a .part file), resuming a partial
// .part with an HTTP Range request and retrying transient failures (large model
// downloads routinely hit dropped connections). progress is called with a 0..1
// fraction when the total size is known. token, if non-empty, is a bearer token.
// When want is known, the finished .part must have that size and SHA-256 before
// it becomes dest; otherwise the .part is removed and ErrMismatch returned, so
// a corrupt or substituted file is never installed (nor resumed from).
func Fetch(url, dest, token string, want Want, progress func(float64)) error {
	const maxAttempts = 5
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := fetchOnce(url, dest, token, want, progress); err != nil {
			if errors.Is(err, ErrMismatch) {
				return err // a retry would download the same bytes again
			}
			lastErr = err
			if attempt < maxAttempts {
				time.Sleep(time.Duration(attempt) * 2 * time.Second)
			}
			continue
		}
		return nil
	}
	return lastErr
}

func fetchOnce(url, dest, token string, want Want, progress func(float64)) error {
	tmp := dest + ".part"
	var start int64
	if fi, serr := os.Stat(tmp); serr == nil {
		start = fi.Size()
	}
	// A .part already as long as the file is one whose check was interrupted
	// (the hash of a multi-GB file takes a while): check it now rather than
	// ask the server for the bytes after its end, which it refuses with 416.
	// One that is longer, or fails the check, is not the file: start over.
	if want.Size > 0 && start >= want.Size {
		if start == want.Size && verify(tmp, want) == nil {
			return os.Rename(tmp, dest)
		}
		if err := os.Remove(tmp); err != nil {
			return err
		}
		start = 0
	}

	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if start > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", start))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	var (
		f            *os.File
		written, tot int64
	)
	switch resp.StatusCode {
	case http.StatusPartialContent: // resume from `start`
		f, err = os.OpenFile(tmp, os.O_APPEND|os.O_WRONLY, 0o644)
		written, tot = start, start+resp.ContentLength
	case http.StatusOK: // server ignored Range — download from scratch
		f, err = os.Create(tmp)
		written, tot = 0, resp.ContentLength
	case http.StatusRequestedRangeNotSatisfiable:
		// Nothing follows the .part: the source gave no size to compare it
		// with above (a Civitai file has only its hash), and it may be whole.
		// Kept if it is the file; otherwise dropped, so the retry starts over.
		if want.Known() && verify(tmp, want) == nil {
			return os.Rename(tmp, dest)
		}
		os.Remove(tmp)
		return fmt.Errorf("download %s: HTTP %d for a partial file, which was removed", redactURL(url), resp.StatusCode)
	default:
		return fmt.Errorf("download %s: HTTP %d", redactURL(url), resp.StatusCode)
	}
	if err != nil {
		return err
	}

	buf := make([]byte, 1<<20)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				return werr
			}
			written += int64(n)
			if progress != nil && tot > 0 {
				progress(float64(written) / float64(tot))
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			return rerr
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := verify(tmp, want); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dest)
}

// verify checks a finished file against what the source said it is. An
// unknown want passes: there is nothing to check against.
func verify(p string, want Want) error {
	if !want.Known() {
		return nil
	}
	if want.Size > 0 {
		fi, err := os.Stat(p)
		if err != nil {
			return err
		}
		if fi.Size() != want.Size {
			return fmt.Errorf("%w: %d bytes, the source says %d", ErrMismatch, fi.Size(), want.Size)
		}
	}
	got, err := FileSHA256(p)
	if err != nil {
		return err
	}
	if got != want.SHA256 {
		return fmt.Errorf("%w: got %s, the source says %s", ErrMismatch, got[:12], want.SHA256[:12])
	}
	return nil
}
