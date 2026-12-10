package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/iamcheyan/hoshi/internal/terminal"
)

const xerjIndexModel = "xerj-lexical-" + xerjVersion

// Install into a versioned cache using a private staging directory so readers
// only see a complete install, even when another Hoshi is installing it.
func installIndexXerj(ctx context.Context, state string, out io.Writer) (string, error) {
	return installIndexXerjObserved(ctx, state, out, nil)
}

func installIndexXerjObserved(ctx context.Context, state string, out io.Writer, observe func(string, int64, int64)) (string, error) {
	if state == "" {
		return "", errors.New("state directory is unavailable")
	}
	asset, format, err := xerjAsset()
	if err != nil {
		return "", err
	}
	root := filepath.Join(state, "xerj")
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	if info, err := os.Lstat(root); err != nil || !info.IsDir() {
		return "", errors.New("XERJ cache must be a real directory")
	}
	dest := filepath.Join(root, xerjVersion)
	binary := xerjBinaryPath(dest)
	installed := func() bool {
		info, err := os.Lstat(binary)
		return err == nil && info.Mode().IsRegular()
	}
	if installed() {
		return binary, nil
	}
	stage, err := os.MkdirTemp(root, ".install-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	progress := terminal.NewProgressObserved(out, "XERJ", observe)
	defer progress.Close()
	archive, err := downloadXerjAsset(ctx, stage, asset, 0, progress)
	if err != nil {
		return "", err
	}
	want := xerjBinarySHA256(asset)
	if hash, err := sha256File(archive); err != nil || want == "" || hash != want {
		return "", errors.New("XERJ archive checksum verification failed")
	}
	staged := filepath.Join(stage, "release")
	if format == "zip" {
		err = extractZipFile(archive, filepath.Join(staged, "bin"))
	} else {
		err = extractTarGzFile(archive, filepath.Join(staged, "bin"), false)
	}
	if err != nil {
		return "", err
	}
	exe := xerjBinaryPath(staged)
	if info, err := os.Lstat(exe); err != nil || !info.Mode().IsRegular() {
		return "", errors.New("XERJ executable missing from archive")
	}
	if err := os.Chmod(exe, 0700); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := os.Rename(staged, dest); err != nil && !installed() {
		return "", err
	}
	return binary, nil
}

// The node runs in a private scratch directory. Hoshi's existing index keeps
// the permanent file metadata, chunks and vectors used for incremental refresh.
type indexXerj struct {
	dir, base, key string
	cmd            *exec.Cmd
	done           chan struct{}
	client         *http.Client
}

func startIndexXerj(ctx context.Context, binary string) (*indexXerj, error) {
	dir, err := os.MkdirTemp(filepath.Dir(filepath.Dir(filepath.Dir(binary))), ".node-")
	if err != nil {
		return nil, err
	}
	x := &indexXerj{dir: dir, client: &http.Client{
		Timeout:       ragRequestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	success := false
	defer func() {
		if !success {
			x.close()
		}
	}()
	// XERJ requires distinct configured ports. Let the OS choose the ES port;
	// the two remaining loopback listeners use separate available ports.
	rest, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	grpc, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		rest.Close()
		return nil, err
	}
	config := fmt.Sprintf("[server]\nes_compat_port = 0\nrest_port = %d\ngrpc_port = %d\n", rest.Addr().(*net.TCPAddr).Port, grpc.Addr().(*net.TCPAddr).Port)
	rest.Close()
	grpc.Close()
	path := filepath.Join(dir, "node.toml")
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		return nil, err
	}
	cmd := exec.Command(binary, "--config", path, "--data-dir", dir, "--bind", "127.0.0.1", "--embed-mode", "lexical", "--disable-feedback", "--no-auto-port")
	cmd.Dir = dir
	cmd.Env = slices.DeleteFunc(os.Environ(), func(value string) bool { return strings.HasPrefix(strings.ToUpper(value), "XERJ_") })
	// Keep XERJ's per-port discovery metadata within this private directory.
	cmd.Env = append(cmd.Env, "HOME="+dir, "USERPROFILE="+dir, "XDG_STATE_HOME="+dir, "XDG_DATA_HOME="+dir, "LOCALAPPDATA="+dir, "APPDATA="+dir)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	x.cmd, x.done = cmd, make(chan struct{})
	go func() { _ = cmd.Wait(); close(x.done) }()
	ready, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-x.done:
			return nil, errors.New("local XERJ exited during startup")
		case <-ready.Done():
			return nil, fmt.Errorf("local XERJ failed to start: %w", ready.Err())
		case <-ticker.C:
		}
		var launch struct {
			Port uint16
			PID  int
		}
		data, err := os.ReadFile(filepath.Join(dir, "node.launch.json"))
		if err != nil || json.Unmarshal(data, &launch) != nil || launch.Port == 0 || launch.PID != cmd.Process.Pid {
			continue
		}
		key, err := os.ReadFile(filepath.Join(dir, "admin.key"))
		if err != nil || strings.TrimSpace(string(key)) == "" {
			continue
		}
		x.base, x.key = "http://127.0.0.1:"+strconv.Itoa(int(launch.Port)), strings.TrimSpace(string(key))
		mapping := strings.NewReader("{\"mappings\":{\"properties\":{\"body\":{\"type\":\"semantic_text\"}}}}")
		if err := x.request(ready, http.MethodPut, "/hoshi", "application/json", mapping, nil); err != nil {
			return nil, err
		}
		success = true
		return x, nil
	}
}

func (x *indexXerj) close() {
	if x.cmd != nil {
		_ = x.cmd.Process.Kill()
		<-x.done
	}
	x.client.CloseIdleConnections()
	_ = os.RemoveAll(x.dir)
}

func (x *indexXerj) request(ctx context.Context, method, path, contentType string, body io.Reader, result any) error {
	req, err := http.NewRequestWithContext(ctx, method, x.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "ApiKey "+x.key)
	req.Header.Set("Content-Type", contentType)
	resp, err := x.client.Do(req)
	if err != nil {
		return fmt.Errorf("local XERJ request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("local XERJ returned %s", resp.Status)
	}
	if result != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, ragMaxResponseBytes)).Decode(result)
	}
	_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, ragMaxResponseBytes))
	return err
}

func (x *indexXerj) embedBatch(ctx context.Context, inputs []string) ([][]float32, error) {
	var bulk bytes.Buffer
	enc := json.NewEncoder(&bulk)
	ids := make([]string, len(inputs))
	for i, input := range inputs {
		ids[i] = strconv.Itoa(i)
		fmt.Fprintf(&bulk, "{\"index\":{\"_index\":\"hoshi\",\"_id\":\"%s\"}}\n", ids[i])
		if err := enc.Encode(map[string]string{"body": input}); err != nil {
			return nil, err
		}
	}
	var write struct{ Errors bool }
	if err := x.request(ctx, http.MethodPost, "/_bulk", "application/x-ndjson", &bulk, &write); err != nil {
		return nil, err
	}
	if write.Errors {
		return nil, errors.New("local XERJ could not index a text batch")
	}
	payload, err := json.Marshal(map[string][]string{"ids": ids})
	if err != nil {
		return nil, err
	}
	var read struct {
		Docs []struct {
			ID     string "json:\"_id\""
			Source struct {
				Vector []float32 "json:\"body_vector\""
			} "json:\"_source\""
		}
	}
	if err := x.request(ctx, http.MethodPost, "/hoshi/_mget", "application/json", bytes.NewReader(payload), &read); err != nil {
		return nil, err
	}
	vectors := make([][]float32, len(ids))
	for _, doc := range read.Docs {
		i, err := strconv.Atoi(doc.ID)
		if err != nil || i < 0 || i >= len(ids) || len(doc.Source.Vector) == 0 || vectors[i] != nil {
			return nil, errors.New("invalid local XERJ embedding result")
		}
		vectors[i] = doc.Source.Vector
	}
	for _, vector := range vectors {
		if len(vector) == 0 || len(vector) != len(vectors[0]) {
			return nil, errors.New("incomplete local XERJ embeddings")
		}
	}
	return vectors, nil
}
