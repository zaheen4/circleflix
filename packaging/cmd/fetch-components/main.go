// Command fetch-components stages the pinned third-party components
// (aria2c, mpv, ffmpeg, licenses) for packaging.
//
// It reads packaging/components.lock.json, downloads archives into
// packaging/.cache-components (verified against the recorded SHA256
// on every run; a mismatch aborts), and extracts runtime files into
// packaging/staging/:
//
//	aria2c/aria2c.exe       (+ license texts in licenses/)
//	mpv/                    (mpv.exe, mpv.com, d3dcompiler_43.dll, fonts.conf)
//	ffmpeg/                 (ffmpeg.exe + ffprobe.exe, Windows builds)
//	ffmpeg-linux/           (ffmpeg + ffprobe, Linux portable builds)
//	licenses/               (license texts + NOTICE.txt index)
//
// The mpv archive is .7z: extraction shells out to a system 7-Zip
// (7z/7za on PATH, or the standard Windows install location) because
// the stdlib has no 7z reader. Everything else is stdlib; xz uses
// github.com/ulikunitz/xz, the one justified third-party dependency
// (stdlib compress/ has no xz reader).
package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/ulikunitz/xz"
)

const downloadTimeout = 300 * time.Second

// Size bounds: pinned artifacts are tens to hundreds of MB; anything
// beyond these caps is a bad mirror or a corrupt lockfile, not a
// bigger real component.
const (
	maxArchiveBytes = 2 << 30
	maxMemberBytes  = 1 << 30
	maxTextBytes    = 16 << 20
	extractTimeout  = 10 * time.Minute
)

// containedJoin joins rel onto base, rejecting absolute paths and
// anything that would escape base via ".." segments.
func containedJoin(base, rel string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(rel))
	if filepath.IsAbs(clean) || filepath.VolumeName(clean) != "" ||
		strings.HasPrefix(clean, string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes %s", rel, base)
	}
	joined := filepath.Join(base, clean)
	r, err := filepath.Rel(base, joined)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes %s", rel, base)
	}
	return joined, nil
}

type archiveMembers struct {
	Binary   string   `json:"binary"`
	Licenses []string `json:"licenses"`
}

type component struct {
	File          string         `json:"file"`
	URL           string         `json:"url"`
	SHA256        string         `json:"sha256"`
	RuntimeFiles  []string       `json:"runtime_files"`
	LicenseFile   string         `json:"license_file"`
	ArchiveMember archiveMembers `json:"archive_members"`
}

type licenseText struct {
	Component string `json:"component"`
	Dest      string `json:"dest"`
	URL       string `json:"url"`
	SHA256    string `json:"sha256"`
}

type manifest struct {
	Aria2        component     `json:"aria2"`
	MPV          component     `json:"mpv"`
	FFmpeg       component     `json:"ffmpeg"`
	FFmpegLinux  component     `json:"ffmpeg_linux"`
	LicenseTexts []licenseText `json:"license_texts"`
}

func packagingDir() (string, error) {
	if v := os.Getenv("CIRCLEFLIX_PACKAGING_DIR"); v != "" {
		return v, nil
	}
	_, file, _, ok := runtime.Caller(0)
	if ok {
		// <root>/packaging/cmd/fetch-components/main.go -> <root>/packaging
		dir := filepath.Dir(file)
		if st, err := os.Stat(filepath.Join(dir, "..", "..", "components.lock.json")); err == nil && !st.IsDir() {
			return filepath.Clean(filepath.Join(dir, "..", "..")), nil
		}
	}
	if st, err := os.Stat(filepath.Join("packaging", "components.lock.json")); err == nil && !st.IsDir() {
		return "packaging", nil
	}
	return "", fmt.Errorf("cannot locate packaging/components.lock.json (set CIRCLEFLIX_PACKAGING_DIR)")
}

func sha256File(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash %s: %w", p, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func download(url, dest string) error {
	client := &http.Client{Timeout: downloadTimeout}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "CircleFlix-packaging")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: status %s", url, resp.Status)
	}
	tmp := dest + ".download"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(resp.Body, maxArchiveBytes+1))
	if err != nil {
		_ = out.Close()
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	if n > maxArchiveBytes {
		_ = out.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("download %s exceeds %d byte limit; refusing", url, maxArchiveBytes)
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		return fmt.Errorf("rename %s: %w", tmp, err)
	}
	return nil
}

func fetchVerified(url, dest, wantSHA string) error {
	if wantSHA == "" {
		return fmt.Errorf("component %s has no sha256 pin in components.lock.json; refusing to fetch", filepath.Base(dest))
	}
	if got, err := sha256File(dest); err == nil {
		if got == wantSHA {
			fmt.Printf("cache hit (verified): %s\n", filepath.Base(dest))
			return nil
		}
		fmt.Printf("cache hash mismatch, re-downloading: %s\n", filepath.Base(dest))
		if err := os.Remove(dest); err != nil {
			return fmt.Errorf("remove stale cache %s: %w", dest, err)
		}
	}
	fmt.Printf("downloading %s\n", url)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if err := download(url, dest); err != nil {
		return err
	}
	got, err := sha256File(dest)
	if err != nil {
		return err
	}
	if got != wantSHA {
		_ = os.Remove(dest)
		return fmt.Errorf("SHA256 mismatch for %s: expected %s, got %s; refusing to stage", filepath.Base(dest), wantSHA, got)
	}
	st, err := os.Stat(dest)
	if err != nil {
		return fmt.Errorf("stat %s: %w", dest, err)
	}
	fmt.Printf("downloaded and verified: %s (%d bytes)\n", filepath.Base(dest), st.Size())
	return nil
}

func fetchTextVerified(url, dest, wantSHA string) error {
	if wantSHA == "" {
		return fmt.Errorf("license text %s has no sha256 pin in components.lock.json; refusing to fetch", filepath.Base(dest))
	}
	client := &http.Client{Timeout: downloadTimeout}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "CircleFlix-packaging")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: status %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxTextBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxTextBytes {
		return fmt.Errorf("license text from %s exceeds %d byte limit; refusing", url, maxTextBytes)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return fmt.Errorf("empty license text downloaded from %s", url)
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != wantSHA {
		return fmt.Errorf("SHA256 mismatch for license text %s: expected %s, got %s; refusing to stage", filepath.Base(dest), wantSHA, got)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(dest, data, 0o644); err != nil {
		return err
	}
	fmt.Printf("fetched and verified license text: %s (%d bytes)\n", filepath.Base(dest), len(data))
	return nil
}

func find7z() (string, error) {
	for _, name := range []string{"7z", "7za"} {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}
	win := `C:\Program Files\7-Zip\7z.exe`
	if _, err := os.Stat(win); err == nil {
		return win, nil
	}
	return "", fmt.Errorf("7-Zip not found (looked for 7z/7za on PATH and %s); install p7zip/7-Zip to extract the mpv archive", win)
}

func readZipMembers(archive string) (map[string][]byte, error) {
	r, err := zip.OpenReader(archive)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", archive, err)
	}
	defer func() { _ = r.Close() }()
	out := map[string][]byte{}
	for _, f := range r.File {
		if f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(rc, maxMemberBytes+1))
		_ = rc.Close()
		if err != nil {
			return nil, err
		}
		if int64(len(data)) > maxMemberBytes {
			return nil, fmt.Errorf("%s: member %s exceeds %d byte limit", archive, f.Name, maxMemberBytes)
		}
		if prev, ok := out[f.Name]; ok && !bytes.Equal(prev, data) {
			return nil, fmt.Errorf("%s: duplicate member %s with differing content", archive, f.Name)
		}
		out[f.Name] = data
	}
	return out, nil
}

type memberPair struct {
	name string
	data []byte
}

// relativeMemberMap keys members by their path relative to the
// archive's top-level folder, rejecting conflicting duplicates.
func relativeMemberMap(named []memberPair) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, pair := range named {
		name := pair.name
		data := pair.data
		parts := strings.Split(filepath.ToSlash(name), "/")
		rel := name
		if len(parts) > 1 {
			rel = strings.Join(parts[1:], "/")
		}
		if prev, ok := out[rel]; ok && !bytes.Equal(prev, data) {
			return nil, fmt.Errorf("ffmpeg archive: duplicate member %s", rel)
		}
		out[rel] = data
	}
	return out, nil
}

func stageAria2(archive string, m component, staging string) ([]string, error) {
	members, err := readZipMembers(archive)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(members))
	for name := range members {
		names = append(names, name)
	}
	sort.Strings(names)
	byBase := map[string]string{}
	for _, name := range names {
		base := path.Base(filepath.ToSlash(name))
		if prev, dup := byBase[base]; dup && !bytes.Equal(members[prev], members[name]) {
			return nil, fmt.Errorf("%s: duplicate basename %s with differing content", filepath.Base(archive), base)
		}
		if _, dup := byBase[base]; !dup {
			byBase[base] = name
		}
	}
	binDir := filepath.Join(staging, "aria2c")
	licDir := filepath.Join(staging, "licenses")
	for _, d := range []string{binDir, licDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	var staged []string
	wanted := append([]string{m.ArchiveMember.Binary}, m.ArchiveMember.Licenses...)
	for _, w := range wanted {
		if w != path.Base(filepath.ToSlash(w)) || w == "." || w == ".." {
			return nil, fmt.Errorf("aria2 member name %q is not a plain basename", w)
		}
		member, ok := byBase[w]
		if !ok {
			return nil, fmt.Errorf("%s: member %s not found", filepath.Base(archive), w)
		}
		data := members[member]
		dest := filepath.Join(binDir, w)
		if w != m.ArchiveMember.Binary {
			dest = filepath.Join(licDir, "aria2-"+w)
		}
		if err := os.WriteFile(dest, data, 0o644); err != nil {
			return nil, err
		}
		rel, _ := filepath.Rel(staging, dest)
		fmt.Printf("staged %s (%d bytes)\n", rel, len(data))
		staged = append(staged, dest)
	}
	return staged, nil
}

// checkSevenZMembers rejects absolute or parent-escaping members in
// `7z l -slt` output. The first "Path =" line is the archive header
// (the archive's own path, absolute on Linux runners) and is skipped,
// as is any later line naming the archive itself.
func checkSevenZMembers(listOut, archive string) error {
	archiveNorm := path.Clean(strings.ReplaceAll(archive, "\\", "/"))
	seenHeader := false
	for _, line := range strings.Split(listOut, "\n") {
		if !strings.HasPrefix(line, "Path = ") {
			continue
		}
		member := strings.TrimSpace(strings.TrimPrefix(line, "Path = "))
		normalized := strings.ReplaceAll(member, "\\", "/")
		if !seenHeader {
			seenHeader = true
			continue
		}
		if path.Clean(normalized) == archiveNorm {
			continue
		}
		if path.IsAbs(normalized) || strings.HasPrefix(normalized, "/") ||
			strings.HasPrefix(normalized, "../") || normalized == ".." ||
			strings.Contains(normalized, "/../") || strings.HasSuffix(normalized, "/..") {
			return fmt.Errorf("archive member %q escapes the extraction directory; refusing to extract", member)
		}
	}
	return nil
}

func stageMPV(archive string, m component, staging string) error {
	sevenZ, err := find7z()
	if err != nil {
		return err
	}
	extractDir := filepath.Join(staging, ".mpv-extract")
	if err := os.RemoveAll(extractDir); err != nil {
		return err
	}
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(extractDir) }()
	fmt.Printf("extracting %s with %s\n", filepath.Base(archive), sevenZ)
	ctx, cancel := context.WithTimeout(context.Background(), extractTimeout)
	defer cancel()
	// Reject absolute or parent-escaping members before extraction:
	// 7z honors member paths, and the pinned hash is the only thing
	// standing between a hostile archive and writes outside the
	// extraction dir.
	listOut, err := exec.CommandContext(ctx, sevenZ, "l", "-slt", archive).Output()
	if err != nil {
		return fmt.Errorf("list archive %s: %w", archive, err)
	}
	if err := checkSevenZMembers(string(listOut), archive); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, sevenZ, "x", "-y", "-o"+extractDir, archive)
	cmd.Stdout = io.Discard
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("7z extract %s: %w (%s)", archive, err, strings.TrimSpace(stderr.String()))
	}
	destDir := filepath.Join(staging, "mpv")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	for _, rel := range m.RuntimeFiles {
		src, err := containedJoin(extractDir, rel)
		if err != nil {
			return err
		}
		st, err := os.Stat(src)
		if err != nil || st.IsDir() {
			return fmt.Errorf("%s: runtime file %s not found after extraction", filepath.Base(archive), rel)
		}
		dest := filepath.Join(destDir, path.Base(filepath.ToSlash(rel)))
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := os.WriteFile(dest, data, 0o644); err != nil {
			return err
		}
		r, _ := filepath.Rel(staging, dest)
		fmt.Printf("staged %s (%d bytes)\n", r, len(data))
	}
	return nil
}

func stageFFmpegMembers(members map[string][]byte, m component, staging, destName string) (string, error) {
	binDir := filepath.Join(staging, destName)
	licDir := filepath.Join(staging, "licenses")
	for _, d := range []string{binDir, licDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return "", err
		}
	}
	for _, rel := range m.RuntimeFiles {
		data, ok := members[rel]
		if !ok {
			return "", fmt.Errorf("ffmpeg archive: member %s not found", rel)
		}
		base := path.Base(filepath.ToSlash(rel))
		dest := filepath.Join(binDir, base)
		mode := os.FileMode(0o644)
		if !strings.HasSuffix(base, ".exe") {
			mode = 0o755
		}
		if err := os.WriteFile(dest, data, mode); err != nil {
			return "", err
		}
		r, _ := filepath.Rel(staging, dest)
		fmt.Printf("staged %s (%d bytes)\n", r, len(data))
	}
	licData, ok := members[m.LicenseFile]
	if !ok {
		return "", fmt.Errorf("ffmpeg archive: member %s not found", m.LicenseFile)
	}
	licDest := filepath.Join(licDir, "ffmpeg-binary-LICENSE.txt")
	if err := os.WriteFile(licDest, licData, 0o644); err != nil {
		return "", err
	}
	fmt.Printf("staged licenses/ffmpeg-binary-LICENSE.txt (%d bytes)\n", len(licData))
	return licDest, nil
}

func stageFFmpegZIP(archive string, m component, staging string) (string, error) {
	members, err := readZipMembers(archive)
	if err != nil {
		return "", err
	}
	named := make([]memberPair, 0, len(members))
	for name, data := range members {
		named = append(named, memberPair{name, data})
	}
	rel, err := relativeMemberMap(named)
	if err != nil {
		return "", err
	}
	return stageFFmpegMembers(rel, m, staging, "ffmpeg")
}

func stageFFmpegTarXZ(archive string, m component, staging string) (string, error) {
	f, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	// The pinned ffmpeg tar.xz uses a 256 MiB dictionary, above the
	// reader default cap of 128 MiB.
	xr, err := xz.ReaderConfig{DictCap: 512 << 20}.NewReader(f)
	if err != nil {
		return "", fmt.Errorf("xz open %s: %w", archive, err)
	}
	tr := tar.NewReader(xr)
	var named []memberPair
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxMemberBytes+1))
		if err != nil {
			return "", err
		}
		if int64(len(data)) > maxMemberBytes {
			return "", fmt.Errorf("%s: member %s exceeds %d byte limit", archive, hdr.Name, maxMemberBytes)
		}
		named = append(named, memberPair{hdr.Name, data})
	}
	rel, err := relativeMemberMap(named)
	if err != nil {
		return "", err
	}
	return stageFFmpegMembers(rel, m, staging, "ffmpeg-linux")
}

type indexedLicense struct {
	dest      string
	component string
	url       string
}

func writeNoticeIndex(staging string, indexed []indexedLicense, aria2Staged []string, ffmpegLicense string) error {
	var lines []string
	lines = append(lines,
		"Third-party component licenses staged by fetch-components.",
		"Each file below maps to its component and the exact source it was",
		"fetched from (pinned in packaging/components.lock.json).",
		"",
	)
	sort.Strings(aria2Staged)
	for _, dest := range aria2Staged {
		if path.Base(dest) == "aria2c.exe" {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s\taria2\t(from the pinned aria2 archive in components.lock.json)", filepath.Base(dest)))
	}
	if ffmpegLicense != "" {
		lines = append(lines, fmt.Sprintf("%s\tffmpeg-binary\t(from the pinned FFmpeg-Builds archive in components.lock.json; GPLv3 build, sources: https://ffmpeg.org)", filepath.Base(ffmpegLicense)))
	}
	for _, e := range indexed {
		lines = append(lines, fmt.Sprintf("%s\t%s\t%s", filepath.Base(e.dest), e.component, e.url))
	}
	notice := filepath.Join(staging, "licenses", "NOTICE.txt")
	if err := os.WriteFile(notice, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %s\n", "licenses/NOTICE.txt")
	return nil
}

func run() error {
	dir, err := packagingDir()
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "components.lock.json"))
	if err != nil {
		return err
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("parse components.lock.json: %w", err)
	}
	cacheDir := filepath.Join(dir, ".cache-components")
	stagingFinal := filepath.Join(dir, "staging")
	// Stage into a sibling temp tree and swap into place only on full
	// success: a failed run never destroys a previously staged tree.
	staging := filepath.Join(dir, ".staging-tmp")

	for _, c := range []component{m.Aria2, m.MPV, m.FFmpeg, m.FFmpegLinux} {
		if err := fetchVerified(c.URL, filepath.Join(cacheDir, c.File), c.SHA256); err != nil {
			return err
		}
	}

	if err := os.RemoveAll(staging); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(staging)
		}
	}()

	aria2Staged, err := stageAria2(filepath.Join(cacheDir, m.Aria2.File), m.Aria2, staging)
	if err != nil {
		return err
	}
	if err := stageMPV(filepath.Join(cacheDir, m.MPV.File), m.MPV, staging); err != nil {
		return err
	}
	ffmpegLicense, err := stageFFmpegZIP(filepath.Join(cacheDir, m.FFmpeg.File), m.FFmpeg, staging)
	if err != nil {
		return err
	}
	if _, err := stageFFmpegTarXZ(filepath.Join(cacheDir, m.FFmpegLinux.File), m.FFmpegLinux, staging); err != nil {
		return err
	}

	var indexed []indexedLicense
	for _, e := range m.LicenseTexts {
		dest, err := containedJoin(filepath.Join(staging, "licenses"), e.Dest)
		if err != nil {
			return err
		}
		if err := fetchTextVerified(e.URL, dest, e.SHA256); err != nil {
			return err
		}
		indexed = append(indexed, indexedLicense{dest: dest, component: e.Component, url: e.URL})
	}
	if err := writeNoticeIndex(staging, indexed, aria2Staged, ffmpegLicense); err != nil {
		return err
	}
	if err := os.RemoveAll(stagingFinal); err != nil {
		return fmt.Errorf("replace staging: %w", err)
	}
	if err := os.Rename(staging, stagingFinal); err != nil {
		return fmt.Errorf("install staging: %w", err)
	}
	committed = true
	fmt.Println("components staged under packaging/staging/")
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fetch-components:", err)
		os.Exit(1)
	}
}
