package sandboxagent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// DefaultLayersPath is where the host copies a build's layers file, root-only as headers hold secrets.
const DefaultLayersPath = "/tmp/sandbox-layers.json"

// Layer is one tar.gz a build unpacks: its root/ over the root, the rest into Dir, an absolute path that must not exist yet
// or be an empty dir (a build on a previous pack finds the runtime's).
// Headers (secrets, e.g. a token) go with its GET.
type Layer struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	Dir     string            `json:"dir"`
}

// ValidDir reports whether dir is a clean absolute path other than /.
func ValidDir(dir string) bool {
	return filepath.IsAbs(dir) && filepath.Clean(dir) == dir && dir != "/"
}

// ReadLayers reads and deletes the layers file before parsing it, so its secrets leave the disk even when it is invalid.
func ReadLayers(path string) ([]Layer, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- the host chooses the layers path.
	if err != nil {
		return nil, fmt.Errorf("read layers: %w", err)
	}
	if err = os.Remove(path); err != nil {
		return nil, fmt.Errorf("delete layers file: %w", err)
	}
	var layers []Layer
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&layers); err != nil {
		return nil, fmt.Errorf("parse layers: %w", err)
	}
	return layers, nil
}

// Unpack GETs each layer in order with its headers and extracts its root/ over root, later layers overwriting earlier ones,
// and the rest into its fresh Dir under root, every entry owned by the caller (root in the build VM). ctx bounds it all.
// Errors name the layer's index and URL, never its headers.
func Unpack(ctx context.Context, layers []Layer, root string) error {
	// A redirect answers as itself, so headers never follow it to another host.
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client := &http.Client{Transport: nil, CheckRedirect: noRedirect, Jar: nil, Timeout: 0} //nolint:gocritic // not webclient: the agent stays a stdlib leaf, and layers pass its body cap.
	for i, l := range layers {
		u, err := url.Parse(l.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("layer %d: not an http(s) URL", i)
		}
		if !ValidDir(l.Dir) {
			return fmt.Errorf("layer %d: dir must be a clean absolute path other than /", i)
		}
		if err = unpackLayer(ctx, client, l, root); err != nil {
			return fmt.Errorf("layer %d (%s): %w", i, u.Redacted(), err)
		}
	}
	return nil
}

func unpackLayer(ctx context.Context, client *http.Client, l Layer, root string) (err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.URL, nil)
	if err != nil {
		return fmt.Errorf("new request: %w", err)
	}
	for k, v := range l.Headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		// The client's error names the URL, which may hold credentials; the caller names it redacted.
		if uerr, ok := errors.AsType[*url.Error](err); ok {
			return fmt.Errorf("get: %w", uerr.Err)
		}
		return fmt.Errorf("get: %w", err)
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("get answered %s", resp.Status)
	}
	// A fresh or empty dir, so a layer never overwrites one already there.
	dir := filepath.Join(root, l.Dir)
	if !emptyOrMissing(dir) {
		return fmt.Errorf("dir %s already exists: %w", l.Dir, fs.ErrExist)
	}
	if err = os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- a layer's dir is world-readable.
		return fmt.Errorf("create dir %s: %w", l.Dir, err)
	}
	if err = os.Chmod(dir, 0o755); err != nil { // #nosec G302 -- as above, whatever the umask.
		return fmt.Errorf("set dir %s mode: %w", l.Dir, err)
	}
	gz, err := gzip.NewReader(resp.Body)
	if err != nil {
		return fmt.Errorf("read gzip: %w", err)
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			// Reading gzip to its end checks its checksum.
			if _, err = io.Copy(io.Discard, gz); err != nil { // #nosec G110 -- the layer is the build's own content.
				return fmt.Errorf("read gzip: %w", err)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("read tar: %w", err)
		}
		if err = extract(tr, hdr, root, dir); err != nil {
			return fmt.Errorf("extract %q: %w", hdr.Name, err)
		}
	}
}

// emptyOrMissing reports whether path does not exist or is an empty dir, not a link to one.
func emptyOrMissing(path string) bool {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil || !fi.IsDir() {
		return false
	}
	entries, err := os.ReadDir(path)
	return err == nil && len(entries) == 0
}

// place maps a tar path to its host path: under root/ over root, anything else into dir; a path leaving either is refused.
func place(root, dir, name string) (string, error) {
	clean := filepath.Clean(name)
	if rest, ok := strings.CutPrefix(clean, "root"); ok && (rest == "" || rest[0] == '/') {
		clean, dir = "."+rest, root
	}
	clean = filepath.Clean(clean)
	if clean != "." && !filepath.IsLocal(clean) {
		return "", errors.New("path escapes the root")
	}
	return filepath.Join(dir, clean), nil
}

// extract writes one entry; an existing non-directory at its path is replaced, so a symlink there is never written through.
func extract(tr *tar.Reader, hdr *tar.Header, root, dir string) error {
	target, err := place(root, dir, hdr.Name)
	if err != nil {
		return err
	}
	if hdr.Typeflag == tar.TypeXGlobalHeader {
		return nil
	}
	if err = os.MkdirAll(filepath.Dir(target), 0o755); err != nil { // #nosec G301 -- parents a layer does not list get the usual mode.
		return fmt.Errorf("create parent: %w", err)
	}
	switch hdr.Typeflag {
	case tar.TypeDir:
		// An existing dir, or a symlink to one (/bin on merged usr), keeps its mode: a layer never loosens / or /tmp.
		if info, serr := os.Stat(target); serr == nil && info.IsDir() {
			return nil
		}
		if err = os.MkdirAll(target, 0o700); err != nil {
			return fmt.Errorf("create dir: %w", err)
		}
	case tar.TypeReg:
		if err = replace(target); err != nil {
			return err
		}
		if err = writeFile(target, tr); err != nil {
			return err
		}
	case tar.TypeSymlink:
		if err = replace(target); err != nil {
			return err
		}
		if err = os.Symlink(hdr.Linkname, target); err != nil {
			return fmt.Errorf("create symlink: %w", err)
		}
	case tar.TypeLink:
		old, lerr := place(root, dir, hdr.Linkname)
		if lerr != nil {
			return errors.New("hard link target escapes the root")
		}
		if err = replace(target); err != nil {
			return err
		}
		// A hard link shares its target's inode, so its mode and owner are already set.
		if err = os.Link(old, target); err != nil {
			return fmt.Errorf("create hard link: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("unsupported entry type %q", hdr.Typeflag)
	}
	if hdr.Typeflag == tar.TypeSymlink {
		return nil
	}
	mode := hdr.FileInfo().Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
	if err = os.Chmod(target, mode); err != nil {
		return fmt.Errorf("set mode: %w", err)
	}
	return nil
}

// replace removes a non-directory at path, so the entry takes its place; a directory there makes the write fail.
func replace(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat existing: %w", err)
	}
	if info.IsDir() {
		return errors.New("a directory is in the way")
	}
	if err = os.Remove(path); err != nil {
		return fmt.Errorf("remove existing: %w", err)
	}
	return nil
}

func writeFile(path string, r io.Reader) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- inside the root.
	if err != nil {
		return fmt.Errorf("create file: %w", err)
	}
	if _, err = io.Copy(f, r); err != nil { // #nosec G110 -- the layer is the build's own content.
		return errors.Join(fmt.Errorf("write file: %w", err), f.Close())
	}
	if err = f.Close(); err != nil {
		return fmt.Errorf("close file: %w", err)
	}
	return nil
}
