package browser

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type tarEntry struct {
	name, body, link string
	dir              bool
}

func nodeTarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o755}
		switch {
		case e.dir:
			h.Typeflag = tar.TypeDir
		case e.link != "":
			h.Typeflag, h.Linkname = tar.TypeSymlink, e.link
		default:
			h.Typeflag, h.Size = tar.TypeReg, int64(len(e.body))
		}
		require.NoError(t, tw.WriteHeader(h))
		if h.Typeflag == tar.TypeReg {
			_, err := tw.Write([]byte(e.body))
			require.NoError(t, err)
		}
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

func nodeZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, err = w.Write([]byte(body))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// distServer serves Node releases as nodejs.org lays them out:
// /v<version>/SHASUMS256.txt and the archives, and /latest-v22.x/.
func distServer(t *testing.T, files map[string][]byte, sums map[string]string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s, ok := sums[r.URL.Path]; ok {
			_, _ = fmt.Fprint(w, s)
			return
		}
		if b, ok := files[r.URL.Path]; ok {
			_, _ = w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFindNodeRelease(t *testing.T) {
	linux := nodeTarGz(t, []tarEntry{{name: "node-v22.1.0-linux-x64/bin/node", body: "node"}})
	sums := sha(linux) + "  node-v22.1.0-linux-x64.tar.gz\n" + sha([]byte("x")) + "  node-v22.1.0-linux-x64.tar.xz\n" +
		sha([]byte("w")) + "  node-v22.1.0-win-x64.zip\n" + sha([]byte("d")) + "  node-v22.1.0-darwin-arm64.tar.gz\n"
	srv := distServer(t, nil, map[string]string{"/v22.1.0/SHASUMS256.txt": sums, "/latest-v22.x/SHASUMS256.txt": sums,
		"/v22.2.0/SHASUMS256.txt": "zz  node-v22.2.0-linux-x64.tar.gz\n"})
	ctx := context.Background()
	tests := []struct {
		version, goos, goarch string
		file, digest, err     string
	}{
		{"22.1.0", "linux", "amd64", "node-v22.1.0-linux-x64.tar.gz", sha(linux), ""},
		{"v22.1.0", "linux", "amd64", "node-v22.1.0-linux-x64.tar.gz", sha(linux), ""},
		{"22", "linux", "amd64", "node-v22.1.0-linux-x64.tar.gz", sha(linux), ""},
		{"22.x", "darwin", "arm64", "node-v22.1.0-darwin-arm64.tar.gz", sha([]byte("d")), ""},
		{"22.1.0", "windows", "amd64", "node-v22.1.0-win-x64.zip", sha([]byte("w")), ""},
		{"22.1.0", "linux", "arm64", "", "", "the SHASUMS256.txt of Node 22.1.0 lists no tar.gz build for linux-arm64"},
		{"22.1.0", "plan9", "amd64", "", "", "no Node build is published for plan9/amd64"},
		{"23.0.0", "linux", "amd64", "", "", "finding Node 23.0.0: GET " + srv.URL + "/v23.0.0/SHASUMS256.txt: 404 Not Found"},
		{"22.2.0", "linux", "amd64", "", "", "the SHASUMS256.txt of Node 22.2.0 has a malformed digest for node-v22.2.0-linux-x64.tar.gz"},
		{"lts", "linux", "amd64", "", "", `--node "lts" is not a Node version, such as 22.12.0, or 22 for the latest 22.x`},
	}
	for _, tt := range tests {
		t.Run(tt.version+"/"+tt.goos+"/"+tt.goarch, func(t *testing.T) {
			r, err := FindNodeRelease(ctx, srv.Client(), srv.URL+"/", tt.version, tt.goos, tt.goarch)
			if tt.err != "" {
				assert.EqualError(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "22.1.0", r.Version)
			assert.Equal(t, tt.file, r.File)
			assert.Equal(t, tt.digest, r.SHA256)
			assert.Equal(t, srv.URL+"/v22.1.0/"+tt.file, r.URL)
		})
	}
	for _, v := range []string{"22.12.0", "v22.12.0", "22", "22.x", "v22"} {
		assert.True(t, ValidNodeVersion(v), v)
	}
	for _, v := range []string{"", "lts", "22.1", "22.1.0.1", "latest"} {
		assert.False(t, ValidNodeVersion(v), v)
	}
}

// Node is installed only when its archive matches SHASUMS256.txt: one
// that does not is refused, and the directory is left as it was.
func TestInstallNodeChecksum(t *testing.T) {
	archive := nodeTarGz(t, []tarEntry{
		{name: "node-v22.1.0-linux-x64/", dir: true},
		{name: "node-v22.1.0-linux-x64/bin/node", body: "#!/bin/sh\necho v22.1.0\n"},
		{name: "node-v22.1.0-linux-x64/lib/node_modules/npm/bin/npm-cli.js", body: "// npm"},
		{name: "node-v22.1.0-linux-x64/bin/npm", link: "../lib/node_modules/npm/bin/npm-cli.js"},
	})
	srv := distServer(t, map[string][]byte{"/v22.1.0/node-v22.1.0-linux-x64.tar.gz": archive}, nil)
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "node")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "old"), []byte("the old node"), 0o644))

	bad := &NodeRelease{Version: "22.1.0", File: "node-v22.1.0-linux-x64.tar.gz", SHA256: sha([]byte("something else")), URL: srv.URL + "/v22.1.0/node-v22.1.0-linux-x64.tar.gz"}
	err := InstallNode(ctx, srv.Client(), bad, dir)
	assert.EqualError(t, err, "refusing Node 22.1.0: node-v22.1.0-linux-x64.tar.gz has SHA-256 "+sha(archive)+", but SHASUMS256.txt says "+bad.SHA256)
	data, err := os.ReadFile(filepath.Join(dir, "old"))
	require.NoError(t, err)
	assert.Equal(t, "the old node", string(data), "a refused download changes nothing")

	good := *bad
	good.SHA256 = sha(archive)
	require.NoError(t, InstallNode(ctx, srv.Client(), &good, dir))
	data, err = os.ReadFile(filepath.Join(dir, "bin", "node"))
	require.NoError(t, err)
	assert.Equal(t, "#!/bin/sh\necho v22.1.0\n", string(data), "the archive's top directory is stripped")
	_, err = os.Stat(filepath.Join(dir, "old"))
	assert.True(t, os.IsNotExist(err), "it replaces the old node")
	if runtime.GOOS != "windows" {
		link, err := os.Readlink(filepath.Join(dir, "bin", "npm"))
		require.NoError(t, err)
		assert.Equal(t, "../lib/node_modules/npm/bin/npm-cli.js", link)
	}

	missing := good
	missing.URL = srv.URL + "/v22.1.0/gone.tar.gz"
	assert.ErrorContains(t, InstallNode(ctx, srv.Client(), &missing, dir), "downloading Node 22.1.0: GET "+missing.URL+": 404 Not Found")
}

// Entries that would land outside the directory are refused.
func TestInstallNodeRefusesEscapes(t *testing.T) {
	tests := map[string][]tarEntry{
		"an absolute link": {{name: "node-v1.0.0-linux-x64/bin/node", link: "/etc/passwd"}},
		"a link out":       {{name: "node-v1.0.0-linux-x64/bin/node", link: "../../../outside"}},
	}
	for name, entries := range tests {
		t.Run(name, func(t *testing.T) {
			archive := nodeTarGz(t, entries)
			srv := distServer(t, map[string][]byte{"/a.tar.gz": archive}, nil)
			dir := filepath.Join(t.TempDir(), "node")
			err := InstallNode(context.Background(), srv.Client(), &NodeRelease{Version: "1.0.0", File: "a.tar.gz", SHA256: sha(archive), URL: srv.URL + "/a.tar.gz"}, dir)
			assert.ErrorContains(t, err, "leads outside it")
			_, statErr := os.Stat(dir)
			assert.True(t, os.IsNotExist(statErr))
			_, statErr = os.Stat(dir + ".new")
			assert.True(t, os.IsNotExist(statErr), "the partial unpack is removed")
		})
	}
	// Names with .. are cleaned within the archive, never above it
	archive := nodeTarGz(t, []tarEntry{{name: "../../node-v1.0.0-linux-x64/bin/node", body: "n"}})
	srv := distServer(t, map[string][]byte{"/a.tar.gz": archive}, nil)
	dir := filepath.Join(t.TempDir(), "node")
	require.NoError(t, InstallNode(context.Background(), srv.Client(), &NodeRelease{Version: "1.0.0", File: "a.tar.gz", SHA256: sha(archive), URL: srv.URL + "/a.tar.gz"}, dir))
	_, err := os.Stat(filepath.Join(dir, "bin", "node"))
	assert.NoError(t, err)
}

// Windows builds are zip files, with node.exe at the top.
func TestInstallNodeZip(t *testing.T) {
	archive := nodeZip(t, map[string]string{"node-v22.1.0-win-x64/node.exe": "MZ", "node-v22.1.0-win-x64/node_modules/npm/bin/npm-cli.js": "// npm"})
	srv := distServer(t, map[string][]byte{"/v22.1.0/node-v22.1.0-win-x64.zip": archive}, nil)
	dir := filepath.Join(t.TempDir(), "node")
	require.NoError(t, InstallNode(context.Background(), srv.Client(), &NodeRelease{Version: "22.1.0", File: "node-v22.1.0-win-x64.zip", SHA256: sha(archive),
		URL: srv.URL + "/v22.1.0/node-v22.1.0-win-x64.zip"}, dir))
	data, err := os.ReadFile(filepath.Join(dir, "node.exe"))
	require.NoError(t, err)
	assert.Equal(t, "MZ", string(data))
	assert.Equal(t, filepath.Join("b", "node", "node.exe"), BundleNode("b", "windows"))
}
