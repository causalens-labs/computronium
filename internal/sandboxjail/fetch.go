package sandboxjail

import (
	"archive/tar"
	"cmp"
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
	"time"
)

// imageRef is a parsed OCI reference: registry host, repository and tag or digest.
type imageRef struct{ host, repo, ref string }

// parseRef applies docker's defaults: docker.io, library/ for single names, tag latest.
func parseRef(s string) imageRef {
	r := imageRef{host: "registry-1.docker.io", repo: s, ref: "latest"}
	if i := strings.Index(s, "/"); i > 0 && (strings.ContainsAny(s[:i], ".:") || s[:i] == "localhost") {
		r.host, r.repo = s[:i], s[i+1:]
		if r.host == "docker.io" {
			r.host = "registry-1.docker.io"
		}
	}
	if i := strings.Index(r.repo, "@"); i > 0 {
		r.repo, r.ref = r.repo[:i], r.repo[i+1:]
	} else if i := strings.LastIndex(r.repo, ":"); i > 0 {
		r.repo, r.ref = r.repo[:i], r.repo[i+1:]
	}
	if r.host == "registry-1.docker.io" && !strings.Contains(r.repo, "/") {
		r.repo = "library/" + r.repo
	}
	return r
}

// registry pulls anonymously from one repository.
type registry struct {
	ref    imageRef
	token  string
	client *http.Client
}

// get fetches a registry path, answering one Bearer challenge with an anonymous token and backing off on 429 and 5xx,
// as public registries limit anonymous pulls.
func (g *registry) get(ctx context.Context, path, accept string) (*http.Response, error) {
	backoff := time.Second
	for range 8 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+g.ref.host+"/v2/"+g.ref.repo+path, nil)
		if err != nil {
			return nil, fmt.Errorf("new request: %w", err)
		}
		req.Header.Set("Accept", accept)
		if g.token != "" {
			req.Header.Set("Authorization", "Bearer "+g.token)
		}
		resp, err := g.client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("GET %s: %w", path, err)
		}
		if resp.StatusCode == http.StatusUnauthorized && g.token == "" {
			challenge := resp.Header.Get("Www-Authenticate")
			resp.Body.Close() //nolint:errcheck,gosec // nothing was read
			if err = g.auth(ctx, challenge); err != nil {
				return nil, err
			}
			continue
		}
		if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500) && backoff < time.Minute {
			resp.Body.Close() //nolint:errcheck,gosec // nothing was read
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return nil, fmt.Errorf("GET %s: %w", path, ctx.Err())
			}
			backoff *= 2
			continue
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close() //nolint:errcheck,gosec // nothing was read
			return nil, fmt.Errorf("GET %s: %s", path, resp.Status)
		}
		return resp, nil
	}
	return nil, fmt.Errorf("GET %s: gave up", path)
}

// auth parses `Bearer realm="...",service="...",scope="..."` and fetches an anonymous pull token.
func (g *registry) auth(ctx context.Context, challenge string) error {
	params := map[string]string{}
	for kv := range strings.SplitSeq(strings.TrimPrefix(challenge, "Bearer "), ",") {
		k, v, _ := strings.Cut(kv, "=")
		params[strings.TrimSpace(k)] = strings.Trim(v, `"`)
	}
	q := url.Values{"service": {params["service"]}, "scope": {"repository:" + g.ref.repo + ":pull"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, params["realm"]+"?"+q.Encode(), nil)
	if err != nil {
		return fmt.Errorf("token request: %w", err)
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return fmt.Errorf("get token: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // read-only
	var tok struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&tok); err != nil {
		return fmt.Errorf("decode token: %w", err)
	}
	g.token = cmp.Or(tok.Token, tok.AccessToken)
	return nil
}

const acceptManifests = "application/vnd.oci.image.index.v1+json,application/vnd.docker.distribution.manifest.list.v2+json," +
	"application/vnd.oci.image.manifest.v1+json,application/vnd.docker.distribution.manifest.v2+json"

// manifest is an image index (Manifests) or an image manifest (Layers).
type manifest struct {
	Manifests []struct {
		Digest   string `json:"digest"`
		Platform struct {
			OS           string `json:"os"`
			Architecture string `json:"architecture"`
		} `json:"platform"`
	} `json:"manifests"`
	Layers []struct {
		Digest string `json:"digest"`
	} `json:"layers"`
}

func (g *registry) manifest(ctx context.Context, ref string) (manifest, error) {
	var m manifest
	resp, err := g.get(ctx, "/manifests/"+ref, acceptManifests)
	if err != nil {
		return m, err
	}
	defer resp.Body.Close() //nolint:errcheck // read-only
	if err = json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return m, fmt.Errorf("decode manifest: %w", err)
	}
	return m, nil
}

// Fetch extracts the linux/amd64 image of ref into dir, layer by layer with whiteouts, keeping owners (needs root).
func Fetch(ctx context.Context, ref, dir string) error {
	g := &registry{ref: parseRef(ref), token: "", client: &http.Client{}} //nolint:exhaustruct_v5,gocritic // stdlib leaf; ctx bounds it.
	m, err := g.manifest(ctx, g.ref.ref)
	if err != nil {
		return err
	}
	if len(m.Manifests) > 0 {
		digest := ""
		for _, d := range m.Manifests {
			if d.Platform.OS == "linux" && d.Platform.Architecture == "amd64" {
				digest = d.Digest
				break
			}
		}
		if digest == "" {
			return errors.New("no linux/amd64 manifest")
		}
		if m, err = g.manifest(ctx, digest); err != nil {
			return err
		}
	}
	if err = os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- a root filesystem's /.
		return fmt.Errorf("create root: %w", err)
	}
	// Resolved, as inside compares resolved paths.
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return fmt.Errorf("resolve root: %w", err)
	}
	for _, l := range m.Layers {
		resp, err := g.get(ctx, "/blobs/"+l.Digest, "*/*")
		if err != nil {
			return err
		}
		err = extractLayer(resp.Body, dir)
		resp.Body.Close() //nolint:errcheck,gosec // read to the end or failed already
		if err != nil {
			return fmt.Errorf("layer %s: %w", l.Digest, err)
		}
	}
	return nil
}

// inside resolves path's deepest existing parent and refuses it unless it stays under dir, so a symlink in a layer
// cannot redirect writes.
func inside(dir, path string) error {
	parent := filepath.Dir(path)
	for parent != dir && parent != "/" {
		if _, err := os.Lstat(parent); err == nil {
			break
		}
		parent = filepath.Dir(parent)
	}
	parent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", path, err)
	}
	if parent != dir && !strings.HasPrefix(parent, dir+"/") {
		return fmt.Errorf("%s leaves the root", path)
	}
	return nil
}

// extractLayer applies one gzip'd layer tar over dir, keeping owners and modes; device nodes and fifos are skipped.
func extractLayer(r io.Reader, dir string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("gunzip: %w", err)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read tar: %w", err)
		}
		if err = extractEntry(tr, h, dir); err != nil {
			return fmt.Errorf("%s: %w", h.Name, err)
		}
	}
}

// extractEntry applies one entry; os errors name their path and extractLayer adds the entry's.
//
//nolint:wrapcheck // see above
func extractEntry(tr *tar.Reader, h *tar.Header, dir string) error {
	name := filepath.Clean("/" + h.Name)
	if name == "/" {
		return nil
	}
	target := filepath.Join(dir, name)
	if err := inside(dir, target); err != nil {
		return err
	}
	base := filepath.Base(name)
	if base == ".wh..wh..opq" {
		entries, err := os.ReadDir(filepath.Dir(target))
		for _, e := range entries {
			err = errors.Join(err, os.RemoveAll(filepath.Join(filepath.Dir(target), e.Name())))
		}
		return err
	}
	if hidden, ok := strings.CutPrefix(base, ".wh."); ok {
		if hidden == "." || hidden == ".." {
			return errors.New("bad whiteout")
		}
		return os.RemoveAll(filepath.Join(filepath.Dir(target), hidden))
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil { // #nosec G301 -- a missing parent, as the image would have it.
		return err
	}
	// Replace anything but a real dir, so a dir entry never follows an image's symlink, as docker does.
	if fi, err := os.Lstat(target); err == nil && (h.Typeflag != tar.TypeDir || !fi.IsDir()) {
		if err := os.RemoveAll(target); err != nil {
			return err
		}
	}
	switch h.Typeflag {
	case tar.TypeDir:
		if err := os.MkdirAll(target, 0o700); err != nil {
			return err
		}
	case tar.TypeReg:
		f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304 -- checked inside the root.
		if err != nil {
			return err
		}
		if _, err = io.Copy(f, tr); err != nil { // #nosec G110 -- a registry's layer, sized by its manifest.
			return errors.Join(err, f.Close())
		}
		if err = f.Close(); err != nil {
			return err
		}
	case tar.TypeSymlink:
		if err := os.Symlink(h.Linkname, target); err != nil {
			return err
		}
		return os.Lchown(target, h.Uid, h.Gid)
	case tar.TypeLink:
		src := filepath.Join(dir, filepath.Clean("/"+h.Linkname))
		if err := inside(dir, src); err != nil {
			return err
		}
		return os.Link(src, target)
	default:
		return nil
	}
	if err := os.Lchown(target, h.Uid, h.Gid); err != nil {
		return err
	}
	// After chown, which clears setuid bits.
	return os.Chmod(target, h.FileInfo().Mode()&(fs.ModePerm|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky))
}
