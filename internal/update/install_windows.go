//go:build windows

package update

import (
	"bytes"
	"context"
	"debug/pe"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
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
	return runWindows(ctx, current, out, client, progress, func() (string, os.FileInfo, error) {
		path, err := os.Executable()
		if err != nil {
			return "", nil, err
		}
		info, err := os.Stat(path)
		return path, info, err
	})
}

func runWindows(ctx context.Context, current string, out io.Writer, client *http.Client, progress Progress, executable func() (string, os.FileInfo, error)) error {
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
	binary, err := rel.findPlatformAsset("windows", runtime.GOARCH, ".exe")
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
	if err := installWindows(ctx, path, running, binary, want, client, progress, os.Getpid()); err != nil {
		return fmt.Errorf("install %s: %w", rel.Tag, err)
	}
	status(out, "Update prepared: hoshi will finish installing %s as this command exits.\n", rel.Tag)
	return nil
}

func installWindows(ctx context.Context, path string, running os.FileInfo, binary asset, want string, client *http.Client, progress Progress, parentPID int) error {
	if !filepath.IsAbs(path) {
		return errors.New("executable path is not absolute")
	}
	before, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !before.Mode().IsRegular() || before.Mode()&os.ModeSymlink != 0 || !os.SameFile(before, running) {
		return errors.New("target is not the running regular executable")
	}
	dir := filepath.Dir(path)
	stageFile, err := os.CreateTemp(dir, ".hoshi-update-*.exe")
	if err != nil {
		return err
	}
	stage := stageFile.Name()
	cleanStage := true
	defer func() {
		if cleanStage {
			_ = os.Remove(stage)
		}
	}()
	actual, err := binary.download(ctx, client, stageFile, progress)
	if err != nil {
		stageFile.Close()
		return fmt.Errorf("download %s: %w", binary.Name, err)
	}
	progress.report(Verifying, 0, 0)
	if actual != want {
		stageFile.Close()
		return errors.New("binary SHA-256 does not match SHA256SUMS")
	}
	if err := checkPE(stageFile, uint64(binary.Size), runtime.GOARCH); err != nil {
		stageFile.Close()
		return err
	}
	progress.report(Installing, 0, 0)
	if err := stageFile.Sync(); err != nil {
		stageFile.Close()
		return err
	}
	if err := stageFile.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	scriptFile, err := os.CreateTemp(dir, ".hoshi-update-*.ps1")
	if err != nil {
		return err
	}
	script := scriptFile.Name()
	defer func() {
		if cleanStage {
			_ = os.Remove(script)
		}
	}()
	scriptText := fmt.Sprintf(`$ErrorActionPreference = 'Stop'
$target = %s
$stage = %s
$expected = %s
$parentPid = %d
while (Get-Process -Id $parentPid -ErrorAction SilentlyContinue) { Start-Sleep -Milliseconds 200 }
$actual = (Get-FileHash -LiteralPath $stage -Algorithm SHA256).Hash.ToLowerInvariant()
if ($actual -ne $expected) { throw 'staged binary checksum changed' }
Add-Type -Namespace HoshiUpdate -Name Native -MemberDefinition '[System.Runtime.InteropServices.DllImport("kernel32.dll", CharSet=System.Runtime.InteropServices.CharSet.Unicode, SetLastError=true)] public static extern bool MoveFileEx(string existing, string destination, int flags);'
if (-not [HoshiUpdate.Native]::MoveFileEx($stage, $target, 9)) { throw [ComponentModel.Win32Exception]::new([Runtime.InteropServices.Marshal]::GetLastWin32Error()) }
Remove-Item -LiteralPath $PSCommandPath -Force -ErrorAction SilentlyContinue
`, powershellQuote(path), powershellQuote(stage), powershellQuote(want), parentPID)
	if _, err := io.WriteString(scriptFile, scriptText); err != nil {
		scriptFile.Close()
		return err
	}
	if err := scriptFile.Sync(); err != nil {
		scriptFile.Close()
		return err
	}
	if err := scriptFile.Close(); err != nil {
		return err
	}
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-ExecutionPolicy", "Bypass", "-File", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start update helper: %w", err)
	}
	if err := cmd.Process.Release(); err != nil {
		return fmt.Errorf("detach update helper: %w", err)
	}
	cleanStage = false
	return nil
}

func powershellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func checkPE(r io.ReaderAt, size uint64, arch string) error {
	if size < minBinarySize || size > maxBinarySize {
		return errors.New("invalid PE size")
	}
	file, err := pe.NewFile(r)
	if err != nil {
		return fmt.Errorf("invalid PE executable: %w", err)
	}
	defer file.Close()
	want := uint16(pe.IMAGE_FILE_MACHINE_AMD64)
	if arch == "arm64" {
		want = pe.IMAGE_FILE_MACHINE_ARM64
	}
	if file.FileHeader.Machine != want {
		return fmt.Errorf("release binary is not a Windows %s executable", arch)
	}
	if _, ok := file.OptionalHeader.(*pe.OptionalHeader64); !ok {
		return errors.New("release binary is not a 64-bit Windows executable")
	}
	return nil
}
