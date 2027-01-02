package loop

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const defaultReleaseAPI = "https://api.github.com/repos/mazen160/loop/releases/latest"

type releaseAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

type releaseInfo struct {
	TagName string         `json:"tag_name"`
	HTMLURL string         `json:"html_url"`
	Assets  []releaseAsset `json:"assets"`
}

func (r releaseInfo) asset(name string) (releaseAsset, bool) {
	for _, a := range r.Assets {
		if a.Name == name {
			return a, true
		}
	}
	return releaseAsset{}, false
}

func compareVersions(current, latest string) int {
	parse := func(v string) ([]int, string) {
		v = strings.TrimPrefix(strings.TrimSpace(v), "v")
		pre := ""
		if base, suffix, ok := strings.Cut(v, "-"); ok {
			v, pre = base, suffix
		}
		parts := strings.Split(v, ".")
		nums := make([]int, len(parts))
		for i, p := range parts {
			n, _ := strconv.Atoi(p)
			nums[i] = n
		}
		return nums, pre
	}
	a, aPre := parse(current)
	b, bPre := parse(latest)
	for i := 0; i < max(len(a), len(b)); i++ {
		av, bv := 0, 0
		if i < len(a) {
			av = a[i]
		}
		if i < len(b) {
			bv = b[i]
		}
		if av != bv {
			if av < bv {
				return -1
			}
			return 1
		}
	}
	if aPre == bPre {
		return 0
	}
	if aPre == "" {
		return 1
	}
	if bPre == "" {
		return -1
	}
	return strings.Compare(aPre, bPre)
}

func fetchBytes(url string, limit int64) ([]byte, error) {
	client := &http.Client{Timeout: 60 * time.Second}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "loop/"+buildVersion())
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("GET %s: response is larger than %d bytes", url, limit)
	}
	return body, nil
}

func (a application) upgrade(ctx context.Context, check, force, rollback bool) error {
	target, err := a.upgradeTargetPath()
	if err != nil {
		return err
	}
	if !check {
		if owner := a.packageOwnerFor(target); owner != "" && !force {
			return fmt.Errorf("loop at %s is managed by %s; update it with that package manager (or pass --force)", target, owner)
		}
	}
	if rollback {
		return a.rollbackBinary(ctx, target)
	}
	api := a.releaseAPI
	if api == "" {
		api = defaultReleaseAPI
	}
	body, err := fetchBytes(api, 2<<20)
	if err != nil {
		return fmt.Errorf("check latest release: %w", err)
	}
	var release releaseInfo
	if err := json.Unmarshal(body, &release); err != nil {
		return fmt.Errorf("read latest release: %w", err)
	}
	if release.TagName == "" {
		return errors.New("latest release has no tag")
	}
	latest := strings.TrimPrefix(release.TagName, "v")
	current := buildVersion()
	newer := compareVersions(current, release.TagName) < 0
	if check {
		switch {
		case current == "dev":
			fmt.Fprintf(a.stdout, "Current build is dev; latest release is %s (%s)\n", release.TagName, release.HTMLURL)
		case newer:
			fmt.Fprintf(a.stdout, "Update available: %s -> %s (%s)\n", current, release.TagName, release.HTMLURL)
		default:
			fmt.Fprintf(a.stdout, "Up to date: %s\n", current)
		}
		return nil
	}
	if current == "dev" && !force {
		return fmt.Errorf("this is a development build; run loop upgrade --force to replace it with %s", release.TagName)
	}
	if current != "dev" && !newer && !force {
		fmt.Fprintf(a.stdout, "Already up to date: %s\n", current)
		return nil
	}
	ext := "tar.gz"
	if runtime.GOOS == "windows" {
		ext = "zip"
	}
	archiveName := fmt.Sprintf("loop_%s_%s_%s.%s", latest, runtime.GOOS, runtime.GOARCH, ext)
	archive, ok := release.asset(archiveName)
	if !ok {
		return fmt.Errorf("release %s has no asset %s for %s/%s", release.TagName, archiveName, runtime.GOOS, runtime.GOARCH)
	}
	sums, ok := release.asset("SHA256SUMS")
	if !ok {
		return fmt.Errorf("release %s has no SHA256SUMS; refusing an unverified upgrade", release.TagName)
	}
	sumBody, err := fetchBytes(sums.URL, 1<<20)
	if err != nil {
		return fmt.Errorf("download checksums: %w", err)
	}
	expected := ""
	for _, line := range strings.Split(string(sumBody), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == archiveName {
			expected = strings.ToLower(fields[0])
			break
		}
	}
	if expected == "" {
		return fmt.Errorf("SHA256SUMS has no entry for %s", archiveName)
	}
	archiveBody, err := fetchBytes(archive.URL, 200<<20)
	if err != nil {
		return fmt.Errorf("download %s: %w", archiveName, err)
	}
	sum := sha256.Sum256(archiveBody)
	if actual := hex.EncodeToString(sum[:]); actual != expected {
		return fmt.Errorf("checksum mismatch for %s: expected %s, got %s", archiveName, expected, actual)
	}
	if err := backupFile(target, target+".backup"); err != nil {
		return fmt.Errorf("back up current binary: %w", err)
	}
	if err := installArchive(archiveBody, target); err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "Upgraded to %s\n", release.TagName)
	if err := a.restartDaemonAfterUpgrade(ctx); err != nil {
		return err
	}
	return nil
}

func (a application) upgradeTargetPath() (string, error) {
	if a.updateTarget != "" {
		return a.updateTarget, nil
	}
	target, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(target); err == nil {
		target = resolved
	}
	return target, nil
}

func (a application) packageOwnerFor(path string) string {
	if a.packageOwner != nil {
		return a.packageOwner(path)
	}
	return platformPackageManager(path)
}

func backupFile(source, backup string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	temp, err := os.CreateTemp(filepath.Dir(backup), ".loop-backup-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	_, copyErr := io.Copy(temp, in)
	if copyErr == nil {
		copyErr = temp.Chmod(0o755)
	}
	if copyErr == nil {
		copyErr = temp.Sync()
	}
	if err := errors.Join(copyErr, temp.Close()); err != nil {
		return err
	}
	return renameReplace(tempName, backup)
}

func (a application) rollbackBinary(ctx context.Context, target string) error {
	backup := target + ".backup"
	if _, err := os.Stat(backup); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("no previous binary backup found at %s", backup)
		}
		return err
	}
	temp, err := os.ReadFile(backup)
	if err != nil {
		return err
	}
	dir := filepath.Dir(target)
	file, err := os.CreateTemp(dir, ".loop-rollback-*")
	if err != nil {
		return fmt.Errorf("cannot write %s: %w", dir, err)
	}
	tempPath := file.Name()
	defer os.Remove(tempPath)
	_, writeErr := file.Write(temp)
	if writeErr == nil {
		writeErr = file.Chmod(0o755)
	}
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	if err := replaceExecutable(tempPath, target); err != nil {
		return fmt.Errorf("replace %s: %w", target, err)
	}
	fmt.Fprintf(a.stdout, "Rolled back to the previous binary at %s\n", target)
	return a.restartDaemonAfterUpgrade(ctx)
}

func (a application) restartDaemonAfterUpgrade(ctx context.Context) error {
	info, running, err := a.daemonStatus()
	if err != nil || !running {
		return err
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	s := a.manager(runtime.GOOS, binary)
	if s.path != "" {
		if _, err := os.Stat(s.path); err == nil {
			if err := s.restart(ctx); err != nil {
				return fmt.Errorf("binary updated, but restarting the service failed: %w", err)
			}
			fmt.Fprintln(a.stdout, "Restarted the Loop service.")
			return nil
		}
	}
	fmt.Fprintf(a.stdout, "A running daemon (PID %d) is still using the old binary; restart it to pick up the new version.\n", info.PID)
	return nil
}

func installArchive(archive []byte, target string) error {
	if runtime.GOOS == "windows" {
		return installZip(archive, target)
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return fmt.Errorf("read archive: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	dir := filepath.Dir(target)
	temp, err := os.CreateTemp(dir, ".loop-upgrade-*")
	if err != nil {
		return fmt.Errorf("cannot write %s: %w (run with permission to update it)", dir, err)
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	found := false
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			temp.Close()
			return fmt.Errorf("read archive: %w", err)
		}
		if header.Typeflag != tar.TypeReg || filepath.Base(header.Name) != "loop" || header.Size > 100<<20 {
			continue
		}
		if _, err := io.Copy(temp, tr); err != nil {
			temp.Close()
			return fmt.Errorf("extract loop binary: %w", err)
		}
		found = true
		break
	}
	if !found {
		temp.Close()
		return errors.New("release archive does not contain a loop binary")
	}
	if err := temp.Chmod(0o755); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := replaceExecutable(tempName, target); err != nil {
		return fmt.Errorf("replace %s: %w", target, err)
	}
	return nil
}

func installZip(archive []byte, target string) error {
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return fmt.Errorf("read archive: %w", err)
	}
	dir := filepath.Dir(target)
	temp, err := os.CreateTemp(dir, ".loop-upgrade-*")
	if err != nil {
		return fmt.Errorf("cannot write %s: %w (run with permission to update it)", dir, err)
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	found := false
	for _, file := range reader.File {
		name := strings.ToLower(filepath.Base(file.Name))
		if file.FileInfo().IsDir() || (name != "loop.exe" && name != "loop") || file.UncompressedSize64 > 100<<20 {
			continue
		}
		src, err := file.Open()
		if err != nil {
			temp.Close()
			return fmt.Errorf("read archive: %w", err)
		}
		_, copyErr := io.Copy(temp, io.LimitReader(src, 100<<20))
		src.Close()
		if copyErr != nil {
			temp.Close()
			return fmt.Errorf("extract loop binary: %w", copyErr)
		}
		found = true
		break
	}
	if !found {
		temp.Close()
		return errors.New("release archive does not contain a loop binary")
	}
	if err := temp.Chmod(0o755); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := replaceExecutable(tempName, target); err != nil {
		return fmt.Errorf("replace %s: %w", target, err)
	}
	return nil
}
