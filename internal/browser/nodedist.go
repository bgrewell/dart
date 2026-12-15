package browser

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// NodeDist is where Node's official builds are published.
const NodeDist = "https://nodejs.org/dist"

// maxNodeArchive bounds a Node download.
const maxNodeArchive = 512 << 20

// NodeRelease is an official Node build for one operating system and
// architecture.
type NodeRelease struct {
	Version string
	// File is the archive's name, such as node-v22.12.0-linux-x64.tar.gz.
	File string
	// SHA256 is its digest, from the release's SHASUMS256.txt.
	SHA256 string
	// URL is where it is downloaded from.
	URL string
}

// nodePlatform names goos/goarch as Node's builds do, with the archive
// type: tar.gz, or zip on Windows.
func nodePlatform(goos, goarch string) (string, string, error) {
	osName := map[string]string{"linux": "linux", "darwin": "darwin", "windows": "win", "aix": "aix"}[goos]
	arch := map[string]string{"amd64": "x64", "arm64": "arm64", "386": "x86", "arm": "armv7l", "ppc64le": "ppc64le", "s390x": "s390x", "ppc64": "ppc64"}[goarch]
	if osName == "" || arch == "" {
		return "", "", fmt.Errorf("no Node build is published for %s/%s", goos, goarch)
	}
	ext := "tar.gz"
	if goos == "windows" {
		ext = "zip"
	}
	return osName + "-" + arch, ext, nil
}

var (
	nodeFullVersion  = regexp.MustCompile(`^v?(\d+\.\d+\.\d+)$`)
	nodeMajorVersion = regexp.MustCompile(`^v?(\d+)(\.x)?$`)
)

// ValidNodeVersion reports whether v is a version --node takes: a full
// one, 22.12.0, or a major one, 22 or 22.x, for its latest release.
func ValidNodeVersion(v string) bool {
	return nodeFullVersion.MatchString(v) || nodeMajorVersion.MatchString(v)
}

// FindNodeRelease looks up the official build of Node version for
// goos/goarch in the release's SHASUMS256.txt, under dist. A major
// version, 22 or 22.x, means its latest release.
func FindNodeRelease(ctx context.Context, client *http.Client, dist, version, goos, goarch string) (*NodeRelease, error) {
	platform, ext, err := nodePlatform(goos, goarch)
	if err != nil {
		return nil, err
	}
	var dir string
	switch {
	case nodeFullVersion.MatchString(version):
		dir = "v" + nodeFullVersion.FindStringSubmatch(version)[1]
	case nodeMajorVersion.MatchString(version):
		dir = "latest-v" + nodeMajorVersion.FindStringSubmatch(version)[1] + ".x"
	default:
		return nil, fmt.Errorf("--node %q is not a Node version, such as 22.12.0, or 22 for the latest 22.x", version)
	}
	sums, err := fetch(ctx, client, strings.TrimSuffix(dist, "/")+"/"+dir+"/SHASUMS256.txt", 1<<20)
	if err != nil {
		return nil, fmt.Errorf("finding Node %s: %w", version, err)
	}
	want := regexp.MustCompile(`^node-v(\d+\.\d+\.\d+)-` + regexp.QuoteMeta(platform) + `\.` + regexp.QuoteMeta(ext) + `$`)
	s := bufio.NewScanner(bytes.NewReader(sums))
	for s.Scan() {
		fields := strings.Fields(s.Text())
		if len(fields) != 2 {
			continue
		}
		m := want.FindStringSubmatch(fields[1])
		if m == nil {
			continue
		}
		if len(fields[0]) != sha256.Size*2 {
			return nil, fmt.Errorf("the SHASUMS256.txt of Node %s has a malformed digest for %s", version, fields[1])
		}
		return &NodeRelease{Version: m[1], File: fields[1], SHA256: strings.ToLower(fields[0]),
			URL: strings.TrimSuffix(dist, "/") + "/v" + m[1] + "/" + fields[1]}, nil
	}
	return nil, fmt.Errorf("the SHASUMS256.txt of Node %s lists no %s build for %s", version, ext, platform)
}

// InstallNode downloads the release, checks it against its SHA-256, and
// unpacks it as dir, replacing whatever dir held; dir is left untouched
// when anything fails.
func InstallNode(ctx context.Context, client *http.Client, r *NodeRelease, dir string) error {
	data, err := fetch(ctx, client, r.URL, maxNodeArchive)
	if err != nil {
		return fmt.Errorf("downloading Node %s: %w", r.Version, err)
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != r.SHA256 {
		return fmt.Errorf("refusing Node %s: %s has SHA-256 %s, but SHASUMS256.txt says %s", r.Version, r.File, got, r.SHA256)
	}
	tmp := dir + ".new"
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if strings.HasSuffix(r.File, ".zip") {
		err = unzipStripped(data, tmp)
	} else {
		err = untarStripped(data, tmp)
	}
	if err != nil {
		_ = os.RemoveAll(tmp) // a partial unpack is of no use
		return fmt.Errorf("unpacking Node %s: %w", r.Version, err)
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return os.Rename(tmp, dir)
}

// fetch gets url, which must answer 200, reading at most limit bytes.
func fetch(ctx context.Context, client *http.Client, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }() // read in full below
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("GET %s: larger than %d bytes", url, limit)
	}
	return data, nil
}

// stripped is an archive entry's name without its first directory, as
// Node's archives put everything under node-v<version>-<platform>/, or
// "" for that directory itself. A name that would lead out of the
// destination is an error.
func stripped(name string) (string, error) {
	name = strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(name, "\\", "/")), "/")
	_, rest, _ := strings.Cut(name, "/")
	if rest == "" {
		return "", nil
	}
	if strings.HasPrefix(rest, "../") || rest == ".." {
		return "", fmt.Errorf("archive entry %s leads outside it", name)
	}
	return filepath.FromSlash(rest), nil
}

func untarStripped(data []byte, dest string) error {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		rel, err := stripped(h.Name)
		if err != nil {
			return err
		}
		if rel == "" {
			continue
		}
		target := filepath.Join(dest, rel)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := writeFileFrom(target, tr, os.FileMode(h.Mode)&0o777); err != nil {
				return err
			}
		case tar.TypeSymlink:
			// Node's own links, such as bin/npm, stay inside it
			if filepath.IsAbs(h.Linkname) || !insideDir(dest, filepath.Join(filepath.Dir(target), h.Linkname)) {
				return fmt.Errorf("archive link %s leads outside it", h.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(h.Linkname, target); err != nil {
				return err
			}
		}
	}
}

func unzipStripped(data []byte, dest string) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	for _, f := range zr.File {
		rel, err := stripped(f.Name)
		if err != nil {
			return err
		}
		if rel == "" {
			continue
		}
		target := filepath.Join(dest, rel)
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		err = writeFileFrom(target, rc, 0o755)
		_ = rc.Close() // read in full
		if err != nil {
			return err
		}
	}
	return nil
}

func writeFileFrom(target string, r io.Reader, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode|0o200)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close() // the copy's error says what failed
		return err
	}
	return f.Close()
}

// insideDir reports whether p is dir or below it.
func insideDir(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
