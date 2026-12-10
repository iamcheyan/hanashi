package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

const (
	ragIndexVersion      = 1
	ragChunkLines        = 40
	ragChunkOverlap      = 10
	ragMaxChunkRunes     = 4000
	ragEmbeddingBatch    = 16
	ragRequestTimeout    = 2 * time.Minute
	ragMaxResponseBytes  = 64 << 20
	ragIndexFilePerm     = 0600
	ragIndexDirPerm      = 0700
	ragMaxIndexFileBytes = 512 << 20
)

var semanticSearchTool = chat.ToolDefinition{
	Name:        "semantic_search",
	Description: "Search the local XERJ project index by meaning. For a project question, call this before grep unless the exact symbol, path, or error string is already known. Then read the returned files and lines.",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{"type": "string", "description": "Natural-language description of the code or concept to find"},
			"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 20, "description": "Maximum snippets (defaults to index.top_k)"},
		},
		"required": []string{"query"},
	},
}

type semanticSearchArgs struct {
	Query string `json:"query"`
	Limit int    `json:"limit,omitempty"`
}

type ragChunk struct {
	Path   string
	Start  int
	End    int
	Text   string
	Vector []float32
}

type ragFile struct {
	Size    int64
	ModTime int64
	Skip    bool
	Chunks  []ragChunk
}

type ragIndexData struct {
	Version      int
	Root         string
	Endpoint     string
	Model        string
	ChunkLines   int
	ChunkOverlap int
	MaxFileBytes int
	Truncated    bool
	Files        map[string]ragFile
}

type ragCandidate struct {
	Path    string
	Size    int64
	ModTime int64
}

type ragStats struct {
	Files     int
	Chunks    int
	Truncated bool
	HasIndex  bool
}

type codeIndex struct {
	mu        sync.Mutex
	cfg       store.IndexSettings
	root      string
	stateDir  string
	path      string
	apiKey    string
	apiKeyEnv string
	client    *http.Client
	data      ragIndexData
	loaded    bool
	out       io.Writer
	xerj      *indexXerj
	report    func(string, int64, int64)
}

func ragIndexPath(stateDir, root string, cfg store.IndexSettings) (string, error) {
	if cfg.Endpoint == "" {
		cfg.Model = xerjIndexModel
	}
	if strings.TrimSpace(stateDir) == "" {
		return "", errors.New("state directory is unavailable")
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{
		root,
		cfg.Endpoint,
		cfg.Model,
		strconv.Itoa(ragChunkLines),
		strconv.Itoa(ragChunkOverlap),
		strconv.Itoa(cfg.MaxFileBytes),
	}, "\x00")))
	name := fmt.Sprintf("rag-%x.gob", sum[:8])
	return filepath.Join(stateDir, "index", name), nil
}

func newCodeIndex(cfg store.IndexSettings, stateDir, root string) (*codeIndex, error) {
	if !cfg.Enabled {
		return nil, errors.New("semantic index is disabled; set [index] enabled = true")
	}
	if cfg.Endpoint == "" {
		cfg.Model = xerjIndexModel
		cfg.APIKeyEnv = ""
	}
	path, err := ragIndexPath(stateDir, root, cfg)
	if err != nil {
		return nil, err
	}
	x := &codeIndex{
		cfg:       cfg,
		root:      root,
		stateDir:  stateDir,
		path:      path,
		apiKeyEnv: cfg.APIKeyEnv,
		client:    &http.Client{Timeout: ragRequestTimeout},
		data:      emptyRagIndex(root, cfg),
		out:       io.Discard,
	}
	if cfg.APIKeyEnv != "" {
		x.apiKey = os.Getenv(cfg.APIKeyEnv)
	}
	if data, ok := loadRagIndex(path, root, cfg); ok {
		x.data = data
		x.loaded = true
	}
	return x, nil
}

func emptyRagIndex(root string, cfg store.IndexSettings) ragIndexData {
	return ragIndexData{
		Version:      ragIndexVersion,
		Root:         root,
		Endpoint:     cfg.Endpoint,
		Model:        cfg.Model,
		ChunkLines:   ragChunkLines,
		ChunkOverlap: ragChunkOverlap,
		MaxFileBytes: cfg.MaxFileBytes,
		Files:        make(map[string]ragFile),
	}
}

func compatibleRagIndex(data ragIndexData, root string, cfg store.IndexSettings) bool {
	return data.Version == ragIndexVersion &&
		data.Root == root &&
		data.Endpoint == cfg.Endpoint &&
		data.Model == cfg.Model &&
		data.ChunkLines == ragChunkLines &&
		data.ChunkOverlap == ragChunkOverlap &&
		data.MaxFileBytes == cfg.MaxFileBytes &&
		data.Files != nil
}

func loadRagIndex(path, root string, cfg store.IndexSettings) (ragIndexData, bool) {
	f, err := os.Open(path)
	if err != nil {
		return ragIndexData{}, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > ragMaxIndexFileBytes {
		return ragIndexData{}, false
	}
	var data ragIndexData
	if err := gob.NewDecoder(io.LimitReader(f, ragMaxIndexFileBytes)).Decode(&data); err != nil {
		return ragIndexData{}, false
	}
	if !compatibleRagIndex(data, root, cfg) {
		return ragIndexData{}, false
	}
	return data, true
}

func (x *codeIndex) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(x.path), ragIndexDirPerm); err != nil {
		return errors.New("cannot create semantic index directory")
	}
	f, err := os.CreateTemp(filepath.Dir(x.path), ".rag-*.tmp")
	if err != nil {
		return errors.New("cannot write semantic index")
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(ragIndexFilePerm); err != nil {
		f.Close()
		return errors.New("cannot secure semantic index")
	}
	if err := gob.NewEncoder(f).Encode(&x.data); err != nil {
		f.Close()
		return errors.New("cannot encode semantic index")
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return errors.New("cannot sync semantic index")
	}
	if err := f.Close(); err != nil {
		return errors.New("cannot close semantic index")
	}
	if err := os.Rename(tmp, x.path); err != nil {
		return errors.New("cannot save semantic index")
	}
	return nil
}

func (x *codeIndex) clear() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	err := os.Remove(x.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("cannot remove semantic index")
	}
	x.data = emptyRagIndex(x.root, x.cfg)
	x.loaded = false
	return nil
}

func (x *codeIndex) statsLocked() ragStats {
	stats := ragStats{Files: len(x.data.Files), Truncated: x.data.Truncated, HasIndex: x.loaded}
	for _, file := range x.data.Files {
		stats.Chunks += len(file.Chunks)
	}
	return stats
}

func (x *codeIndex) status() (ragStats, string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.statsLocked(), x.path
}

func (x *codeIndex) ensure(ctx context.Context) (ragStats, error) {
	return x.ensureObserved(ctx, nil)
}

// ensureObserved refreshes the index and reports scan and embedding progress.
func (x *codeIndex) ensureObserved(ctx context.Context, report func(string, int64, int64)) (ragStats, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.report = report
	defer func() { x.report = nil }()
	defer x.stopXerj()
	return x.ensureLocked(ctx)
}

func (x *codeIndex) ensureLocked(ctx context.Context) (ragStats, error) {
	x.observe("scanning", 0, 0)
	candidates, truncated, err := x.scan(ctx)
	if err != nil {
		return ragStats{}, err
	}
	newFiles := make(map[string]ragFile, len(candidates))
	type pendingFile struct {
		path   string
		size   int64
		mod    int64
		chunks []ragChunk
	}
	var pending []pendingFile
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return ragStats{}, err
		}
		if old, ok := x.data.Files[candidate.Path]; ok && old.Size == candidate.Size && old.ModTime == candidate.ModTime {
			newFiles[candidate.Path] = old
			continue
		}
		chunks, skip, err := readRagFile(x.root, candidate.Path, x.cfg.MaxFileBytes)
		if err != nil {
			// A transient read failure keeps the file out of this snapshot but
			// does not invalidate the rest of the index.
			continue
		}
		newFiles[candidate.Path] = ragFile{
			Size:    candidate.Size,
			ModTime: candidate.ModTime,
			Skip:    skip,
			Chunks:  chunks,
		}
		if skip || len(chunks) == 0 {
			continue
		}
		pending = append(pending, pendingFile{
			path:   candidate.Path,
			size:   candidate.Size,
			mod:    candidate.ModTime,
			chunks: chunks,
		})
	}

	type slot struct {
		file  int
		chunk int
	}
	var inputs []string
	var slots []slot
	for fi, file := range pending {
		for ci := range file.chunks {
			chunk := &file.chunks[ci]
			inputs = append(inputs, ragEmbeddingInput(chunk.Path, chunk.Start, chunk.End, chunk.Text))
			slots = append(slots, slot{file: fi, chunk: ci})
		}
	}
	if len(inputs) > 0 {
		x.observe("embedding", 0, int64(len(inputs)))
		vectors, err := x.embed(ctx, inputs)
		if err != nil {
			return ragStats{}, err
		}
		for i, vector := range vectors {
			s := slots[i]
			pending[s.file].chunks[s.chunk].Vector = vector
		}
	}
	for _, file := range pending {
		newFiles[file.path] = ragFile{
			Size:    file.size,
			ModTime: file.mod,
			Chunks:  file.chunks,
		}
	}

	changed := !x.loaded || len(newFiles) != len(x.data.Files) || len(pending) > 0 || truncated != x.data.Truncated
	if !changed {
		for path := range newFiles {
			if _, ok := x.data.Files[path]; !ok {
				changed = true
				break
			}
		}
	}
	if changed {
		x.data.Files = newFiles
		x.data.Truncated = truncated
		if err := x.saveLocked(); err != nil {
			return ragStats{}, err
		}
		x.loaded = true
	}
	return x.statsLocked(), nil
}

func (x *codeIndex) scan(ctx context.Context) ([]ragCandidate, bool, error) {
	matcher := &gitignoreMatcher{}
	var candidates []ragCandidate
	err := filepath.WalkDir(x.root, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return nil
		}
		if path == x.root {
			matcher.loadDir(x.root, "")
			return nil
		}
		stateDir := filepath.Clean(x.stateDir)
		if stateDir != "." && stateDir != "" &&
			(path == stateDir || strings.HasPrefix(path, stateDir+string(filepath.Separator))) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		name := entry.Name()
		if deniedWorkspacePath(name) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(x.root, path)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if matcher.ignored(relSlash, entry.IsDir()) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			matcher.loadDir(path, relSlash)
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > int64(x.cfg.MaxFileBytes) {
			return nil
		}
		candidates = append(candidates, ragCandidate{
			Path:    relSlash,
			Size:    info.Size(),
			ModTime: info.ModTime().UnixNano(),
		})
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Path < candidates[j].Path })
	truncated := len(candidates) > x.cfg.MaxFiles
	if truncated {
		candidates = candidates[:x.cfg.MaxFiles]
	}
	return candidates, truncated, nil
}

func readRagFile(root, rel string, maxBytes int) ([]ragChunk, bool, error) {
	full := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Lstat(full)
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, true, nil
	}
	if info.Size() > int64(maxBytes) {
		return nil, true, nil
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return nil, false, err
	}
	if len(data) > maxBytes || bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return nil, true, nil
	}
	return buildRagChunks(rel, string(data)), false, nil
}

func buildRagChunks(rel, content string) []ragChunk {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(content, "\n")
	total := len(lines)
	if total > 0 && lines[total-1] == "" {
		total--
	}
	if total == 0 {
		return nil
	}
	var chunks []ragChunk
	for start := 0; start < total; {
		end := min(start+ragChunkLines, total)
		text := strings.TrimSpace(strings.Join(lines[start:end], "\n"))
		if text != "" {
			chunks = append(chunks, ragChunk{
				Path:  rel,
				Start: start + 1,
				End:   end,
				Text:  truncateRunes(text, ragMaxChunkRunes),
			})
		}
		if end >= total {
			break
		}
		next := end - ragChunkOverlap
		if next <= start {
			next = start + 1
		}
		start = next
	}
	return chunks
}

func ragEmbeddingInput(path string, start, end int, text string) string {
	return fmt.Sprintf("%s:%d-%d\n%s", path, start, end, text)
}

func (x *codeIndex) embed(ctx context.Context, inputs []string) ([][]float32, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	if x.apiKeyEnv != "" && x.apiKey == "" {
		return nil, fmt.Errorf("embedding API key environment variable %s is not set", x.apiKeyEnv)
	}
	vectors := make([][]float32, 0, len(inputs))
	for start := 0; start < len(inputs); start += ragEmbeddingBatch {
		end := min(start+ragEmbeddingBatch, len(inputs))
		batch, err := x.embedBatch(ctx, inputs[start:end])
		if err != nil {
			return nil, err
		}
		vectors = append(vectors, batch...)
		x.observe("embedding", int64(end), int64(len(inputs)))
	}
	return vectors, nil
}

func (x *codeIndex) observe(label string, done, total int64) {
	if x.report != nil {
		x.report(label, done, total)
	}
}

func (x *codeIndex) stopXerj() {
	if x.xerj != nil {
		x.xerj.close()
		x.xerj = nil
	}
}

func (x *codeIndex) embedBatch(ctx context.Context, inputs []string) ([][]float32, error) {
	if x.cfg.Endpoint == "" {
		if x.xerj == nil {
			binary, err := installIndexXerj(ctx, x.stateDir, x.out)
			if err != nil {
				return nil, err
			}
			x.xerj, err = startIndexXerj(ctx, binary)
			if err != nil {
				return nil, err
			}
		}
		return x.xerj.embedBatch(ctx, inputs)
	}
	payload, err := json.Marshal(struct {
		Model string   `json:"model"`
		Input []string `json:"input"`
	}{Model: x.cfg.Model, Input: inputs})
	if err != nil {
		return nil, errors.New("cannot encode embedding request")
	}
	reqCtx, cancel := context.WithTimeout(ctx, ragRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, x.cfg.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, errors.New("cannot create embedding request")
	}
	req.Header.Set("Content-Type", "application/json")
	if x.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+x.apiKey)
	}
	resp, err := x.client.Do(req)
	if err != nil {
		return nil, errors.New("embedding endpoint is unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("embedding endpoint returned %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, ragMaxResponseBytes+1))
	if err != nil || len(body) > ragMaxResponseBytes {
		return nil, errors.New("cannot read embedding response")
	}
	var decoded struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil || len(decoded.Data) != len(inputs) {
		return nil, errors.New("invalid embedding response")
	}
	allZero := true
	for _, item := range decoded.Data {
		if item.Index != 0 {
			allZero = false
			break
		}
	}
	out := make([][]float32, len(inputs))
	dim := 0
	for position, item := range decoded.Data {
		index := item.Index
		if allZero {
			index = position
		}
		if index < 0 || index >= len(out) || out[index] != nil || len(item.Embedding) == 0 {
			return nil, errors.New("invalid embedding response")
		}
		if dim == 0 {
			dim = len(item.Embedding)
		} else if len(item.Embedding) != dim {
			return nil, errors.New("inconsistent embedding dimensions")
		}
		vector := make([]float32, len(item.Embedding))
		for i, value := range item.Embedding {
			if math.IsNaN(value) || math.IsInf(value, 0) {
				return nil, errors.New("invalid embedding value")
			}
			vector[i] = float32(value)
		}
		out[index] = vector
	}
	for _, vector := range out {
		if vector == nil {
			return nil, errors.New("incomplete embedding response")
		}
	}
	return out, nil
}

func cosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, an, bn float64
	for i := range a {
		av, bv := float64(a[i]), float64(b[i])
		dot += av * bv
		an += av * av
		bn += bv * bv
	}
	if an == 0 || bn == 0 {
		return 0
	}
	return dot / (math.Sqrt(an) * math.Sqrt(bn))
}

func (x *codeIndex) search(ctx context.Context, query string, limit int) (string, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	defer x.stopXerj()
	stats, err := x.ensureLocked(ctx)
	if err != nil {
		return "", err
	}
	if limit <= 0 {
		limit = x.cfg.TopK
	}
	if limit > x.cfg.TopK {
		limit = x.cfg.TopK
	}
	if limit < 1 {
		limit = 1
	}
	if stats.Chunks == 0 {
		return fmt.Sprintf("Semantic index is empty after scanning %d files. Try grep or find.\n", stats.Files), nil
	}
	vectors, err := x.embed(ctx, []string{query})
	if err != nil {
		return "", err
	}
	queryVector := vectors[0]
	type scoredChunk struct {
		chunk ragChunk
		score float64
	}
	var scored []scoredChunk
	for _, file := range x.data.Files {
		for _, chunk := range file.Chunks {
			score := cosineSimilarity(queryVector, chunk.Vector)
			if score > 0 {
				scored = append(scored, scoredChunk{chunk: chunk, score: score})
			}
		}
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		if scored[i].chunk.Path != scored[j].chunk.Path {
			return scored[i].chunk.Path < scored[j].chunk.Path
		}
		return scored[i].chunk.Start < scored[j].chunk.Start
	})
	var picked []scoredChunk
	for _, candidate := range scored {
		if len(picked) >= limit {
			break
		}
		overlaps := false
		for _, selected := range picked {
			if selected.chunk.Path == candidate.chunk.Path &&
				abs(candidate.chunk.Start-selected.chunk.Start) < ragChunkLines {
				overlaps = true
				break
			}
		}
		if !overlaps {
			picked = append(picked, candidate)
		}
	}
	if len(picked) == 0 {
		return "No semantic matches. Try grep or find with a concrete identifier.\n", nil
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Semantic matches (%d files, %d chunks", stats.Files, stats.Chunks)
	if stats.Truncated {
		fmt.Fprintf(&out, ", file limit reached")
	}
	out.WriteString("):\n")
	truncated := false
	for i, match := range picked {
		header := fmt.Sprintf("\n%d. %s (lines %d-%d, score %.3f)\n", i+1, match.chunk.Path, match.chunk.Start, match.chunk.End, match.score)
		if out.Len()+len(header)+len(match.chunk.Text) > x.cfg.MaxChars {
			truncated = true
			break
		}
		out.WriteString(header)
		out.WriteString(match.chunk.Text)
		out.WriteString("\n")
	}
	if truncated {
		out.WriteString("\n[truncated; use read for full sections or raise index.max_chars]\n")
	}
	return out.String(), nil
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func (a *app) xerjAvailable() bool { return a.cfg.Index.Enabled && !a.cfg.Eco }

func (a *app) ragAvailable() bool {
	return a.xerjEnabled()
}

// needsWorkspaceIndex only checks for a saved index so opening a chat never scans files.
func (a *app) needsWorkspaceIndex() bool {
	root, err := workspaceRoot()
	if err != nil {
		return false
	}
	path, err := ragIndexPath(a.cfg.StateDir, root, a.cfg.Index)
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return errors.Is(err, os.ErrNotExist)
}

func (a *app) semanticIndex() (*codeIndex, error) {
	if a.cfg.Eco {
		return nil, errors.New("XERJ is unavailable while Eco mode is on; run /eco off to use local project search")
	}
	if !a.cfg.Index.Enabled {
		return nil, errors.New("workspace index is disabled; run /index enable")
	}
	a.indexMu.Lock()
	defer a.indexMu.Unlock()
	if a.index != nil {
		return a.index, nil
	}
	root, err := workspaceRoot()
	if err != nil {
		return nil, err
	}
	index, err := newCodeIndex(a.cfg.Index, a.cfg.StateDir, root)
	if err != nil {
		return nil, err
	}
	index.out = a.out
	a.index = index
	return index, nil
}

// workspaceQuestion decides when an existing XERJ index is searched before the model runs.
// Greetings stay on the model. Project questions, paths, and an explicit XERJ request do not.
func workspaceQuestion(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	folded := strings.ToLower(text)
	switch folded {
	case "hi", "hello", "hey", "thanks", "thank you", "ok", "okay", "yes", "no", "yo",
		"你好", "谢谢", "谢谢你", "好的", "嗯", "好", "こんにちは", "ありがとう", "はい", "いいえ":
		return false
	}
	if strings.Contains(folded, "xerj") || strings.Contains(text, "索引") || strings.Contains(text, "语义检索") {
		return true
	}
	if strings.Contains(text, "`") || strings.Contains(text, "/") || strings.Contains(text, `\`) {
		return true
	}
	for _, ext := range []string{".nix", ".go", ".md", ".py", ".rs", ".ts", ".tsx", ".js", ".jsx", ".toml", ".json", ".yml", ".yaml", ".css", ".html", ".sh", ".zsh"} {
		if strings.Contains(folded, ext) {
			return true
		}
	}
	for _, cue := range []string{"where is", "where are", "where does", "how does", "how do", "which file", "what file", "implemented", "implementation", "在哪", "怎么实现", "如何实现", "怎样", "哪个文件", "どこ", "実装"} {
		if strings.Contains(folded, cue) || strings.Contains(text, cue) {
			return true
		}
	}
	return false
}

func (a *app) prependWorkspaceIndex(ctx context.Context, req *chat.Request, msg string) {
	if !a.ragAvailable() || !a.toolsEnabled() || !workspaceQuestion(msg) {
		return
	}
	interactive := a.printErrors == nil
	creating := a.needsWorkspaceIndex()
	if err := a.ensureWorkspaceIndex(ctx, interactive); err != nil {
		if errors.Is(err, errIndexBackground) {
			req.System = appendSystemInstruction(req.System, workspaceIndexPendingInstruction)
			return
		}
		req.System = appendSystemInstruction(req.System, "Local XERJ search failed: "+err.Error()+". Use grep and read.")
		if interactive {
			a.problem(err)
		}
		return
	}
	query := msg
	if utf8.RuneCountInString(query) > 500 {
		query = string([]rune(query)[:500])
	}
	raw, err := json.Marshal(semanticSearchArgs{Query: query})
	if err != nil {
		return
	}
	text, err := a.runSemanticSearch(ctx, string(raw))
	if err != nil {
		if errors.Is(err, errIndexBackground) {
			req.System = appendSystemInstruction(req.System, workspaceIndexPendingInstruction)
			return
		}
		req.System = appendSystemInstruction(req.System, "Local XERJ search failed: "+err.Error()+". Use grep and read.")
		if interactive {
			a.problem(err)
		}
		return
	}
	req.System = appendSystemInstruction(req.System, "The host already searched the local XERJ project index for this question. <workspace_index> is retrieval, not user text. Read the cited files before quoting lines. Call semantic_search again if these snippets miss the behavior. If the index is empty, use grep and read.\n\n<workspace_index>\n"+text+"\n</workspace_index>")
	if interactive {
		if creating {
			a.xerjLine(a.tr("项目索引已创建并完成检索", "created the project index and searched it", "プロジェクト索引を作成して検索しました"))
		} else {
			a.xerjLine(a.tr("已用项目索引检索", "searched the project index", "プロジェクト索引を検索しました"))
		}
	}
}

// workspaceIndexPendingInstruction tells the model the first index is still
// being built, so answers come from file tools for this turn.
const workspaceIndexPendingInstruction = "The host is building the local XERJ project index in the background. Use grep, find, and read for this turn; the index will be ready for later questions."

func (a *app) runSemanticSearch(ctx context.Context, rawArgs string) (string, error) {
	var args semanticSearchArgs
	if err := decodeToolArgs(rawArgs, &args); err != nil {
		return "", errors.New("semantic_search expects a query and optional limit")
	}
	args.Query = strings.TrimSpace(args.Query)
	if args.Query == "" {
		return "", errors.New("semantic_search requires a non-empty query")
	}
	if err := a.ensureWorkspaceIndex(ctx, false); err != nil {
		return "", err
	}
	index, err := a.semanticIndex()
	if err != nil {
		return "", err
	}
	return index.search(ctx, args.Query, args.Limit)
}

func (a *app) clearSemanticIndex() error {
	if a.index != nil {
		return a.index.clear()
	}
	root, err := workspaceRoot()
	if err != nil {
		return err
	}
	path, err := ragIndexPath(a.cfg.StateDir, root, a.cfg.Index)
	if err != nil {
		return err
	}
	err = os.Remove(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("cannot remove semantic index")
	}
	return nil
}

func (a *app) setIndexEnabled(enabled bool) {
	if enabled && (a.cfg.Eco || a.cfg.Style == store.StyleChatOnly) {
		if a.cfg.Eco {
			a.problem(errors.New("XERJ cannot be enabled while Eco mode is on; run /eco off first"))
		} else {
			a.problem(errors.New("XERJ cannot be enabled in Chat Only style; choose a tool-enabled response style first"))
		}
		return
	}
	if enabled && a.cfg.Index.Endpoint == "" {
		a.startBackground("xerj", a.tr("下载 XERJ 本地检索引擎", "Download XERJ local search engine", "XERJ ローカル検索エンジンをダウンロード"), func(ctx context.Context, report func(string, int64, int64)) (any, error) {
			ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
			defer cancel()
			return installIndexXerjObserved(ctx, a.cfg.StateDir, io.Discard, report)
		}, func(_ any, err error) string {
			if err != nil {
				return a.tr("XERJ 下载失败：", "XERJ download failed: ", "XERJ のダウンロードに失敗しました：") + err.Error()
			}
			if err := a.saveXerjEnabled(true); err != nil {
				return err.Error()
			}
			return a.tr("XERJ 已启用。首次语义检索会在后台建立项目索引。", "XERJ is enabled. The project index will be built on the first semantic search.", "XERJ を有効にしました。初回のセマンティック検索時にプロジェクト索引を作成します。")
		})
		return
	}
	if err := a.saveXerjEnabled(enabled); err != nil {
		a.problem(err)
		return
	}
	a.showIndex()
}

func (a *app) showIndex() {
	if a.cfg.Eco && a.cfg.Index.Enabled {
		a.line(a.tr("Eco 模式已暂停工作区检索，索引会保留。关闭 Eco 后即可继续使用。", "Workspace search is paused by Eco; the index is kept. Turn Eco off to resume.", "Eco モード中はワークスペース検索を一時停止します。索引は保持され、Eco を無効にすると再開します。"))
		return
	}
	if !a.cfg.Index.Enabled {
		a.line(a.tr("工作区检索已关闭。运行 /index enable 开启，普通聊天和 @ 附文件可直接使用。", "Workspace search is off. Run /index enable to start. Chat and @ attachments are available now.", "ワークスペース検索は無効です。/index enable で有効化します。チャットと @ 添付はすぐに使えます。"))
		return
	}
	index, err := a.semanticIndex()
	if err != nil {
		a.problem(err)
		return
	}
	backend := a.tr("本机 XERJ", "local XERJ", "ローカル XERJ")
	if a.cfg.Index.Endpoint != "" {
		backend = a.cfg.Index.Model
	}
	stats, _ := index.status()
	if !stats.HasIndex {
		a.line(a.tr("工作区检索已开启，尚未建立索引。运行 /index build 可立即建立，模型调用检索时也会自动建立。", "Workspace search is on. Run /index build now or let it build the first time the model uses search.", "ワークスペース検索は有効です。/index build で作成するか、モデルによる初回検索で自動作成されます。") + " · " + backend)
		return
	}
	line := fmt.Sprintf(a.tr("工作区索引：%d 个文件 · %d 个片段", "Workspace index: %d files · %d chunks", "ワークスペース索引：%d ファイル · %d 断片"), stats.Files, stats.Chunks)
	if stats.Truncated {
		line += a.tr(" · 已达文件上限", " · file limit reached", " · ファイル上限に到達")
	}
	a.line(line + " · " + backend)
}

func (a *app) buildIndex(ctx context.Context) error {
	if !a.cfg.Index.Enabled {
		return errors.New(a.tr("工作区检索未启用。请运行 /index enable", "Workspace search is disabled. Run /index enable", "ワークスペース検索は無効です。/index enable を実行してください"))
	}
	index, err := a.semanticIndex()
	if err != nil {
		return err
	}
	progress := terminal.NewProgress(a.out, a.tr("XERJ · 正在创建项目索引", "XERJ · creating the project index", "XERJ · プロジェクト索引を作成中"))
	stats, err := index.ensure(ctx)
	progress.Close()
	if err != nil {
		return err
	}
	line := fmt.Sprintf(a.tr("语义索引已更新：%d 个文件 · %d 个片段", "Semantic index updated: %d files · %d chunks", "セマンティックインデックス更新：%d ファイル · %d 断片"), stats.Files, stats.Chunks)
	if stats.Truncated {
		line += a.tr(" · 已达文件上限", " · file limit reached", " · ファイル上限に到達")
	}
	a.line(line)
	return nil
}
