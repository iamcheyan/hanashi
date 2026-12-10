//go:build darwin

package update

import (
	"bytes"
	"context"
	"debug/macho"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

func status(out io.Writer, format string, args ...any) {
	if out != nil {
		fmt.Fprintf(out, format, args...)
	}
}

func runPlatform(ctx context.Context, current string, out io.Writer, progress Progress) error {
	client := newClient()
	defer client.CloseIdleConnections()
	return runDarwin(ctx, current, out, client, progress, func() (string, os.FileInfo, error) {
		path, err := os.Executable()
		if err != nil {
			return "", nil, err
		}
		path, err = filepath.EvalSymlinks(path)
		if err != nil {
			return "", nil, err
		}
		info, err := os.Stat(path)
		return path, info, err
	})
}

func runDarwin(ctx context.Context, current string, out io.Writer, client *http.Client, progress Progress, executable func() (string, os.FileInfo, error)) error {
	var version []string
	if current != "dev" && current != "(devel)" {
		var err error
		version, err = parseVersion(current)
		if err != nil {
			return fmt.Errorf("current version: %w", err)
		}
	}
	progress.report(Checking, 0, 0)
	rel, err := latest(ctx, client)
	if err != nil {
		return fmt.Errorf("check latest release: %w", err)
	}
	candidate, err := parseVersion(rel.Tag)
	if err != nil || candidate[4] != "" || rel.Draft || rel.Prerelease {
		return fmt.Errorf("latest release is not a stable semantic version: %q", rel.Tag)
	}
	if !isNewer(candidate, version) {
		status(out, "Already up to date (%s; latest stable: %s).\n", current, rel.Tag)
		return nil
	}
	binary, err := rel.findPlatformAsset("darwin", runtime.GOARCH, "")
	if err != nil {
		return err
	}
	checksums, err := rel.findAsset(checksumsName, 1, maxSumsSize)
	if err != nil {
		return err
	}
	progress.report(Checksums, 0, 0)
	var sums bytes.Buffer
	if _, err := checksums.download(ctx, client, &sums, nil); err != nil {
		return fmt.Errorf("download %s: %w", checksumsName, err)
	}
	want, err := publishedChecksum(&sums, binary.Name)
	if err != nil {
		return err
	}
	if binary.Digest != "" && !strings.EqualFold(binary.Digest, "sha256:"+want) {
		return errors.New("GitHub binary digest disagrees with SHA256SUMS")
	}
	path, running, err := executable()
	if err != nil {
		return fmt.Errorf("locate running executable: %w", err)
	}
	if err := installDarwin(ctx, path, running, binary, want, client, progress); err != nil {
		return fmt.Errorf("install %s: %w", rel.Tag, err)
	}
	status(out, "Updated hoshi from %s to %s.\n", current, rel.Tag)
	return nil
}

func installDarwin(ctx context.Context, path string, running os.FileInfo, binary asset, want string, client *http.Client, progress Progress) error {
	if !filepath.IsAbs(path) {
		return errors.New("executable path is not absolute")
	}
	dir := filepath.Dir(path)
	parent, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !parent.IsDir() || parent.Mode().Perm()&0022 != 0 {
		return errors.New("refusing to stage an update in a group- or world-writable directory")
	}
	before, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if err := checkDarwinTarget(before, running); err != nil {
		return err
	}

	f, err := os.CreateTemp(dir, ".hoshi-update-*")
	if err != nil {
		return err
	}
	stage := f.Name()
	defer os.Remove(stage)
	defer f.Close()

	actual, err := binary.download(ctx, client, f, progress)
	if err != nil {
		return fmt.Errorf("download %s: %w", binary.Name, err)
	}
	progress.report(Verifying, 0, 0)
	if actual != want {
		return errors.New("binary SHA-256 does not match SHA256SUMS")
	}
	if err := checkMachO(f, uint64(binary.Size), runtime.GOARCH); err != nil {
		return err
	}
	progress.report(Installing, 0, 0)
	stageInfo, err := f.Stat()
	if err != nil {
		return err
	}
	original := before.Sys().(*syscall.Stat_t)
	staged := stageInfo.Sys().(*syscall.Stat_t)
	if staged.Gid != original.Gid {
		if err := f.Chown(-1, int(original.Gid)); err != nil {
			return fmt.Errorf("preserve executable group: %w", err)
		}
	}
	if err := f.Chmod(before.Mode().Perm()); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}

	after, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if err := checkDarwinTarget(after, running); err != nil {
		return err
	}
	if after.Mode() != before.Mode() || after.Sys().(*syscall.Stat_t).Gid != original.Gid {
		return errors.New("executable permissions changed during update")
	}
	stagedNow, err := os.Lstat(stage)
	if err != nil {
		return err
	}
	if !stagedNow.Mode().IsRegular() || stagedNow.Mode().Perm() != before.Mode().Perm() {
		return errors.New("staged executable changed during update")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Atomic same-directory rename replaces the executable while the running
	// process continues using its old inode. No post-rename error is returned.
	return os.Rename(stage, path)
}

func checkDarwinTarget(info, running os.FileInfo) error {
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 || !os.SameFile(info, running) {
		return errors.New("target is not the running regular executable")
	}
	if info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 || os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid() {
		return errors.New("refusing to replace a set-ID executable")
	}
	if info.Mode().Perm()&0022 != 0 {
		return errors.New("refusing to replace a group- or world-writable executable")
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid != uint32(os.Geteuid()) {
		return errors.New("refusing to replace an executable owned by another user")
	}
	return nil
}

func checkMachO(r io.ReaderAt, size uint64, arch string) error {
	if size < minBinarySize || size > maxBinarySize {
		return errors.New("invalid Mach-O size")
	}
	file, err := macho.NewFile(r)
	if err != nil {
		return fmt.Errorf("invalid Mach-O executable: %w", err)
	}
	defer file.Close()
	want := macho.CpuArm64
	if arch == "amd64" {
		want = macho.CpuAmd64
	}
	if file.Type != macho.TypeExec || file.Cpu != want {
		return fmt.Errorf("release binary is not a macOS %s executable", arch)
	}
	return nil
}
