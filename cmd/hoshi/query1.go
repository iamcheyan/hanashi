package main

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
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

const (
	xerjVersion        = "1.0.0-rc.105"
	query1BundleSHA256 = "74f7b7abf8f4a120fd8c2d4d6121df025af9b66cb63186709ce75ebd04ab3c77"
	query1BaseURL      = "https://github.com/xerj-org/xerj/releases/download/v" + xerjVersion
)

var query1NamespaceRE = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

type query1Client struct {
	root string
	base string
	http *http.Client
	cmd  *exec.Cmd
	done chan struct{}
}

type query1ProgressReader struct {
	reader      io.Reader
	progress    *terminal.Progress
	label       string
	total, done int64
}

func (r *query1ProgressReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.done += int64(n)
	r.progress.Set(r.label, r.done, r.total)
	return n, err
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func newQuery1Client(ctx context.Context, stateDir string, out io.Writer, lang string) (*query1Client, error) {
	root := filepath.Join(stateDir, "query1")
	client := &query1Client{root: root, base: "http://127.0.0.1:9200", http: &http.Client{Timeout: 2 * time.Minute}}
	if err := client.install(ctx, out, lang); err != nil {
		return nil, err
	}
	if err := client.start(ctx); err != nil {
		client.close()
		return nil, err
	}
	return client, nil
}

func (q *query1Client) close() {
	if q.cmd != nil && q.cmd.Process != nil {
		_ = q.cmd.Process.Signal(os.Interrupt)
		select {
		case <-q.done:
		case <-time.After(3 * time.Second):
			_ = q.cmd.Process.Kill()
			<-q.done
		}
	}
}

func query1Asset() (string, string, error) {
	arch := runtime.GOARCH
	if arch != "amd64" && arch != "arm64" {
		return "", "", errors.New("Query-1 currently supports amd64 and arm64")
	}
	if arch == "amd64" {
		arch = "x86_64"
	} else {
		arch = "aarch64"
	}
	switch runtime.GOOS {
	case "linux":
		return fmt.Sprintf("xerj-%s-%s-unknown-linux-musl.tar.gz", xerjVersion, arch), "tar.gz", nil
	case "darwin":
		return fmt.Sprintf("xerj-%s-%s-apple-darwin.tar.gz", xerjVersion, arch), "tar.gz", nil
	case "windows":
		return fmt.Sprintf("xerj-%s-%s-pc-windows-msvc.zip", xerjVersion, arch), "zip", nil
	default:
		return "", "", errors.New("Query-1 is unavailable on this operating system")
	}
}

func query1BinarySHA256(asset string) string {
	return map[string]string{
		"aarch64-apple-darwin.tar.gz":       "2eb5834b859bdbeef39122f53a260007ec60f444927deddfd0dd7f6451d4ce15",
		"x86_64-apple-darwin.tar.gz":        "333563556786272f14763255f2db70f6cac19763205e362397ae2e688ecec1e9",
		"aarch64-pc-windows-msvc.zip":       "549b5b6d268c12f595c0b7fda65f291e2500144382e8dc508b33bc51f25ea46d",
		"x86_64-pc-windows-msvc.zip":        "f478ac4d7b2f10602445d987ddd20ab1451edb80d36e732068dc533f5e3b86ca",
		"aarch64-unknown-linux-musl.tar.gz": "691f1bab98cf35ecca1ccc658cec81ffc195e6bb7c363c92c38c11d0bea6c027",
		"x86_64-unknown-linux-musl.tar.gz":  "52917124e506d9d25eaa0d8386c094f18a599fdd29a17b8c7c0bb2dd9ba21144",
	}[strings.TrimPrefix(asset, "xerj-"+xerjVersion+"-")]
}

func (q *query1Client) install(ctx context.Context, out io.Writer, lang string) error {
	if err := os.MkdirAll(q.root, 0700); err != nil {
		return errors.New("cannot create Query-1 data directory")
	}
	rootInfo, err := os.Lstat(q.root)
	if err != nil || !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return errors.New("Query-1 data directory must be a real directory")
	}
	if err := os.Chmod(q.root, 0700); err != nil {
		return errors.New("cannot secure Query-1 data directory")
	}
	marker := filepath.Join(q.root, "installed-"+xerjVersion)
	if data, err := os.ReadFile(marker); err == nil && string(data) == query1BundleSHA256+"\n" {
		modelInfo, modelErr := os.Stat(filepath.Join(q.root, "model", "bundle.json"))
		binaryInfo, binaryErr := os.Stat(q.binary())
		if modelErr == nil && modelInfo.Mode().IsRegular() && binaryErr == nil && binaryInfo.Mode().IsRegular() {
			return nil
		}
	}
	_ = os.Remove(marker)
	asset, format, err := query1Asset()
	if err != nil {
		return err
	}
	progress := terminal.NewProgress(out, "Query-1")
	defer progress.Close()
	var downloads []string
	defer func() {
		for _, path := range downloads {
			_ = os.Remove(path)
		}
	}()
	if err := os.RemoveAll(filepath.Join(q.root, "model")); err != nil {
		return errors.New("cannot replace incomplete Query-1 model")
	}
	if err := os.RemoveAll(filepath.Join(q.root, "bin")); err != nil {
		return errors.New("cannot replace incomplete XERJ executable")
	}
	modelName := "xerj-model-bundle-v1-v" + xerjVersion + ".tar.gz"
	model, err := downloadXerjAsset(ctx, q.root, modelName, 408019873, progress)
	if err == nil {
		downloads = append(downloads, model)
	}
	if err != nil {
		return err
	}
	if sum, err := sha256File(model); err != nil || sum != query1BundleSHA256 {
		return errors.New("Query-1 model checksum verification failed")
	}
	if err := extractTarGzFile(model, filepath.Join(q.root, "model"), true); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(q.root, "model", "bundle.json")); err != nil {
		return errors.New("Query-1 model bundle is incomplete")
	}
	assetPath, err := downloadXerjAsset(ctx, q.root, asset, 0, progress)
	if err == nil {
		downloads = append(downloads, assetPath)
	}
	if err != nil {
		return err
	}
	assetHash, err := sha256File(assetPath)
	if err != nil || query1BinarySHA256(asset) == "" || assetHash != query1BinarySHA256(asset) {
		return errors.New("XERJ executable checksum verification failed")
	}
	if format == "zip" {
		err = extractZipFile(assetPath, filepath.Join(q.root, "bin"))
	} else {
		err = extractTarGzFile(assetPath, filepath.Join(q.root, "bin"), false)
	}
	if err != nil {
		return err
	}
	info, err := os.Stat(q.binary())
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("XERJ executable is missing from its archive")
	}
	if err := os.Chmod(q.binary(), 0700); err != nil {
		return errors.New("cannot make XERJ executable runnable")
	}
	progress.Set("Verified Query-1 model and XERJ", 1, 1)
	if err := os.WriteFile(filepath.Join(q.root, "installed-"+xerjVersion), []byte(query1BundleSHA256+"\n"), 0600); err != nil {
		return errors.New("cannot mark Query-1 installation complete")
	}
	return nil
}

func downloadXerjAsset(ctx context.Context, root, name string, expected int64, progress *terminal.Progress) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, query1BaseURL+"/"+name, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("XERJ download failed: %s", resp.Status)
	}
	if expected <= 0 {
		expected = resp.ContentLength
	}
	if expected > 0 {
		progress.Set("Downloading "+name, 0, expected)
	}
	temp, err := os.CreateTemp(root, ".xerj-download-*.tmp")
	if err != nil {
		return "", err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(temp.Name())
		}
	}()
	reader := &query1ProgressReader{reader: io.LimitReader(resp.Body, 500<<20), progress: progress, label: "Downloading " + name, total: expected}
	_, copyErr := io.Copy(temp, reader)
	closeErr := temp.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	keep = true
	return temp.Name(), nil
}

func extractTarGz(data []byte, destination string, stripRoot bool) error {
	return extractTarGzReader(bytes.NewReader(data), destination, stripRoot)
}

func extractTarGzFile(path, destination string, stripRoot bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return extractTarGzReader(f, destination, stripRoot)
}

func extractTarGzReader(reader io.Reader, destination string, stripRoot bool) error {
	gz, err := gzip.NewReader(reader)
	if err != nil {
		return errors.New("invalid XERJ archive")
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errors.New("invalid XERJ archive")
		}
		name := filepath.Clean(filepath.FromSlash(h.Name))
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			return errors.New("unsafe path in XERJ archive")
		}
		if stripRoot {
			parts := strings.SplitN(name, string(filepath.Separator), 2)
			if len(parts) == 2 {
				name = parts[1]
			} else {
				name = "."
			}
		} else if parts := strings.Split(name, string(filepath.Separator)); len(parts) > 1 {
			name = filepath.Join(parts[1:]...)
		}
		if name == "." || name == "" {
			continue
		}
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			return errors.New("unsafe path in XERJ archive")
		}
		target := filepath.Join(destination, name)
		if h.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(target, 0700); err != nil {
				return err
			}
			continue
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if h.Size < 0 || h.Size > 500<<20 {
			return errors.New("XERJ archive entry is too large")
		}
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		f, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, copyErr := io.CopyN(f, tr, h.Size)
		closeErr := f.Close()
		if copyErr != nil || closeErr != nil {
			return errors.New("cannot extract XERJ archive")
		}
		if strings.EqualFold(filepath.Base(target), "xerj") {
			_ = os.Chmod(target, 0700)
		}
	}
	return nil
}

func extractZip(data []byte, destination string) error {
	return extractZipReader(bytes.NewReader(data), int64(len(data)), destination, true)
}

func extractZipFile(path, destination string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return extractZipReader(f, info.Size(), destination, true)
}

func extractZipReader(reader io.ReaderAt, size int64, destination string, stripRoot bool) error {
	r, err := zip.NewReader(reader, size)
	if err != nil {
		return errors.New("invalid XERJ archive")
	}
	for _, f := range r.File {
		name := filepath.Clean(filepath.FromSlash(f.Name))
		if strings.HasPrefix(name, "..") || filepath.IsAbs(name) {
			return errors.New("unsafe path in XERJ archive")
		}
		if stripRoot {
			parts := strings.SplitN(name, string(filepath.Separator), 2)
			if len(parts) == 2 {
				name = parts[1]
			} else {
				name = "."
			}
		}
		if name == "." || name == "" {
			continue
		}
		if strings.HasSuffix(f.Name, "/") {
			continue
		}
		target := filepath.Join(destination, name)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		src, err := f.Open()
		if err != nil {
			return err
		}
		dst, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			src.Close()
			return err
		}
		_, copyErr := io.Copy(dst, io.LimitReader(src, 500<<20))
		src.Close()
		closeErr := dst.Close()
		if copyErr != nil || closeErr != nil {
			return errors.New("cannot extract XERJ archive")
		}
		if strings.EqualFold(filepath.Base(target), "xerj.exe") {
			_ = os.Chmod(target, 0700)
		}
	}
	return nil
}

func (q *query1Client) binary() string {
	name := "xerj"
	if runtime.GOOS == "windows" {
		name = "xerj.exe"
	}
	return filepath.Join(q.root, "bin", name)
}

func (q *query1Client) start(ctx context.Context) error {
	if q.cmd != nil {
		return nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, q.base+"/_facts", nil)
	if err != nil {
		return err
	}
	if resp, err := q.http.Do(request); err == nil {
		resp.Body.Close()
		if resp.StatusCode == 200 {
			return nil
		}
	}
	dataDir := filepath.Join(q.root, "data")
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return errors.New("cannot create Query-1 storage directory")
	}
	cmd := exec.Command(q.binary(), "--facts-model-dir", filepath.Join(q.root, "model"), "--insecure", "--data-dir", dataDir, "--port", "9200", "--disable-feedback")
	log, err := os.OpenFile(filepath.Join(q.root, "query1.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("cannot open Query-1 log")
	}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		log.Close()
		return errors.New("cannot start local Query-1; see query1/query1.log")
	}
	q.cmd = cmd
	q.done = make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(q.done)
	}()
	_ = log.Close()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, q.base+"/_facts", nil)
		if err != nil {
			return err
		}
		resp, err := q.http.Do(request)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-q.done:
			return errors.New("Query-1 service exited during startup")
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
	return errors.New("Query-1 service did not become ready")
}

func (q *query1Client) importFacts(ctx context.Context, namespace string, data []byte) error {
	return q.post(ctx, "/_facts/"+namespace+"/_bulk", data, nil)
}

func (q *query1Client) ask(ctx context.Context, namespace, question string) (map[string]any, error) {
	body, _ := json.Marshal(map[string]string{"question": question})
	var result map[string]any
	err := q.post(ctx, "/_facts/"+namespace+"/_ask", body, &result)
	return result, err
}

func (q *query1Client) post(ctx context.Context, path string, body []byte, result any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, q.base+path, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := q.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var apiError map[string]any
		if json.Unmarshal(data, &apiError) == nil {
			message := apiError["error"]
			if message == nil {
				message = apiError["reason"]
			}
			if message == nil {
				message = apiError["type"]
			}
			if message != nil {
				return fmt.Errorf("Query-1 HTTP %d: %v", resp.StatusCode, message)
			}
		}
		return fmt.Errorf("Query-1 returned HTTP %d", resp.StatusCode)
	}
	if result != nil {
		return json.Unmarshal(data, result)
	}
	return nil
}

func (a *app) query1Command(args []string) {
	if len(args) == 0 || args[0] == "status" {
		state := a.tr("关闭", "disabled", "無効")
		if a.cfg.Query1Enabled {
			state = a.tr("已启用", "enabled", "有効")
		}
		a.line("Query-1: " + state + " · " + a.tr("仅回答已导入的 facts", "answers only imported facts", "インポート済み facts のみ回答"))
		return
	}
	switch args[0] {
	case "enable":
		if len(args) != 1 {
			a.line("Usage: /query1 enable")
			return
		}
		enabled := true
		if err := a.prefs.UpdateRuntimePreferences(func(p *store.RuntimePreferences) error { p.Query1Enabled = &enabled; return nil }); err != nil {
			a.problem(err)
			return
		}
		a.cfg.Query1Enabled = true
		a.line(a.tr("正在启动 Query-1。首次启用会下载约 408 MB 模型和 XERJ，并显示进度（Ctrl+C 可取消）。", "Starting Query-1. First-time setup downloads the ~408 MB model and XERJ with progress shown (Ctrl+C cancels).", "Query-1 を起動中です。初回は約 408 MB のモデルと XERJ をダウンロードし、進捗を表示します（Ctrl+C で取消）。"))
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
		if _, err := a.getQuery1(ctx); err != nil {
			a.problem(err)
		} else {
			a.line(a.tr("Query-1 已就绪。请先导入 facts，再使用 /query1 ask 提问。", "Query-1 is ready. Import facts before asking with /query1 ask.", "Query-1 の準備ができました。facts をインポートしてから /query1 ask で質問してください。"))
		}
	case "disable":
		if len(args) != 1 {
			a.line("Usage: /query1 disable")
			return
		}
		disabled := false
		if err := a.prefs.UpdateRuntimePreferences(func(p *store.RuntimePreferences) error { p.Query1Enabled = &disabled; return nil }); err != nil {
			a.problem(err)
			return
		}
		a.cfg.Query1Enabled = false
		if a.query1 != nil {
			a.query1.close()
			a.query1 = nil
		}
		a.line(a.tr("Query-1 已禁用，已下载文件保留在本机。", "Query-1 disabled. Downloaded files remain on this device.", "Query-1 を無効化しました。ダウンロード済みファイルは保持します。"))
	case "import":
		if len(args) != 3 {
			a.line("Usage: /query1 import <namespace> <bulk.json>")
			return
		}
		if !query1NamespaceRE.MatchString(args[1]) {
			a.line("Namespace must contain 1–64 letters, digits, underscores, or hyphens.")
			return
		}
		data, err := os.ReadFile(args[2])
		if err == nil && len(data) > 16<<20 {
			err = errors.New("facts import file exceeds 16 MiB")
		}
		if err != nil {
			a.problem(err)
			return
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
		q, err := a.getQuery1(ctx)
		if err != nil {
			a.problem(err)
			return
		}
		err = q.importFacts(ctx, args[1], data)
		a.problem(err)
		if err == nil {
			a.line("Query-1 facts imported.")
		}
	case "ask":
		if len(args) < 3 {
			a.line("Usage: /query1 ask <namespace> <question>")
			return
		}
		if !query1NamespaceRE.MatchString(args[1]) {
			a.line("Namespace must contain 1–64 letters, digits, underscores, or hyphens.")
			return
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
		q, err := a.getQuery1(ctx)
		if err != nil {
			a.problem(err)
			return
		}
		answer, err := q.ask(ctx, args[1], strings.Join(args[2:], " "))
		if err != nil {
			a.problem(err)
			return
		}
		status, _ := answer["final_status"].(string)
		value := answer["final_answer"]
		if value == nil {
			value = status
		}
		if value == nil {
			value = a.tr("模型未返回答案。", "The model returned no answer.", "モデルから回答が返りませんでした。")
		}
		a.accent("Query-1 · " + status)
		a.line(fmt.Sprint(value))
	default:
		a.line("Usage: /query1 [status|enable|disable|import <namespace> <bulk.json>|ask <namespace> <question>]")
	}
}

func (a *app) getQuery1(ctx context.Context) (*query1Client, error) {
	if !a.cfg.Query1Enabled {
		return nil, errors.New("Query-1 is disabled. Run /query1 enable first.")
	}
	if a.query1 != nil {
		return a.query1, nil
	}
	q, err := newQuery1Client(ctx, a.cfg.StateDir, a.out, a.lang)
	if err == nil {
		a.query1 = q
	}
	return q, err
}
