//
// search.go
// Copyright (C) 2026 veypi <i@veypi.com>
//
// Distributed under terms of the Apache License 2.0.
//

package static

import (
	"bufio"
	"bytes"
	"io"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
)

// SearchMatch describes a file or content match from a search operation.
// When pattern is empty (glob-only search), LineNum/Line/Column are zero values.
// When pattern is set (grep search), IsDir is always false.
type SearchMatch struct {
	Path    string `json:"path"`               // relative to search path
	IsDir   bool   `json:"is_dir"`             // always false for grep results
	Size    int64  `json:"size"`               // file size (repeated per line in grep)
	ModTime int64  `json:"mod_time"`           // unix timestamp
	LineNum int    `json:"line_num,omitempty"` // 1-based line number (grep only)
	Line    string `json:"line,omitempty"`     // matched line content (grep only)
	Column  int    `json:"column,omitempty"`   // 1-based byte offset of match start (grep only)
}

// matchGlob reports whether name matches the glob pattern.
// It supports ** (matches zero or more path segments), * and ? (single segment only).
// Both pattern and name use "/" as separator.
func matchGlob(pattern, name string) bool {
	patParts := strings.Split(pattern, "/")
	nameParts := strings.Split(name, "/")
	n, m := len(patParts), len(nameParts)

	dp := make([][]bool, n+1)
	for i := range dp {
		dp[i] = make([]bool, m+1)
	}
	dp[0][0] = true

	for i := 1; i <= n && patParts[i-1] == "**"; i++ {
		dp[i][0] = true
	}

	for i := 1; i <= n; i++ {
		for j := 1; j <= m; j++ {
			if patParts[i-1] == "**" {
				dp[i][j] = dp[i-1][j] || dp[i][j-1]
			} else {
				matched, _ := path.Match(patParts[i-1], nameParts[j-1])
				dp[i][j] = matched && dp[i-1][j-1]
			}
		}
	}
	return dp[n][m]
}

// skipDirs lists directory names that Grep should not descend into.
// Directories starting with "." are also skipped regardless of this list.
var skipDirs = map[string]bool{
	"node_modules":     true,
	"vendor":           true,
	"__pycache__":      true,
	"bower_components": true,
	"dist":             true,
	"build":            true,
	"target":           true,
	".next":            true,
	".nuxt":            true,
	"coverage":         true,
	".turbo":           true,
	".output":          true,
}

// 走查与读取护栏（防止超大目录树/超大文件把内存吃光）：
//
//   - searchMaxFiles：walk 收集的文件数上限（超出即停止走查）。
//   - searchDefaultDepth：未显式指定深度时的递归上限。
//   - grepReadLimit：单文件整读上限（超过则嗅探文本并流式按行扫描）。
//   - grepSniffBytes：大文件文本嗅探字节数。
//
// 内存事故复盘（2026-11-28，plusco 设备 aic-pod 被整机 OOM 杀掉，自身堆 8.2GB）：
// grep 模式原先对每个候选文件 fs.ReadFile 整读，且二进制判定排在读完之后——
// 于是一台 179GB / 164 万文件的机器上，单个 4GB 的 /swapfile 就能申请 4GB 堆；
// 堆目标随之棘轮到 8GB 量级且不回落（byte slice 几乎无指针，GC 扫描近乎 O(1)，
// 所以 CPU 不涨、也不报错，表现为"静默卡死"）。现改为：整读上限 8MB（与
// fsx/vcore 的 streamThreshold 同口径），超限走流式；二进制判定挪到读取之前。
var (
	searchMaxFiles     = 20000
	searchDefaultDepth = 32
	grepReadLimit      = 8 << 20 // 8MB，与 fsx streamThreshold 一致
	grepSniffBytes     = 512     // 与 fsx 文本嗅探一致
)

// Search walks fsys from searchPath and returns matching files or content.
// When pattern is empty, it performs a glob file-name search (returns file-level results).
// When pattern is non-empty, files are first filtered by glob, then each line is matched
// against the regex pattern (returns line-level results, one per match).
//
// Hidden entries (starting with ".") are always skipped. In grep mode, known cache
// directories and binary files are also skipped.
//
// 走查深度上限 searchDefaultDepth、候选文件数上限 searchMaxFiles、单文件读取上限
// grepReadLimit（超出走流式）——三者都是内存护栏，不改变命中语义：命中内容仍按
// 原规则返回（limit 截断口径不变）。
//
// Results are sorted by modification time descending. In grep mode, within the same file
// results are sorted by line number ascending.
func Search(fsys fs.FS, searchPath, glob, pattern string, limit int, ignoreCase bool) ([]SearchMatch, error) {
	return SearchDepth(fsys, searchPath, glob, pattern, limit, ignoreCase, searchDefaultDepth)
}

// SearchDepth prunes directories before reading them; direct files are depth 1.
// maxDepth ≤ 0 时取 searchDefaultDepth（不再表示"不限深度"——全盘 walk 会把
// 候选列表与耗时一起放大到不可控）。
func SearchDepth(fsys fs.FS, searchPath, glob, pattern string, limit int, ignoreCase bool, maxDepth int) ([]SearchMatch, error) {
	if searchPath == "" {
		searchPath = "."
	}
	if !fs.ValidPath(searchPath) {
		return nil, &fs.PathError{Op: "search", Path: searchPath, Err: fs.ErrInvalid}
	}
	// The root is checked up front: WalkDir would hand a root stat failure to
	// the walk function, which skips unreadable entries, and a missing or
	// forbidden search root would silently answer "no matches".
	if _, err := fs.Stat(fsys, searchPath); err != nil {
		return nil, err
	}
	if maxDepth <= 0 {
		maxDepth = searchDefaultDepth
	}

	if limit <= 0 {
		limit = 100
	}

	isGrep := pattern != ""

	var re *regexp.Regexp
	if isGrep {
		if ignoreCase {
			pattern = "(?i)" + pattern
		}
		var err error
		re, err = regexp.Compile(pattern)
		if err != nil {
			return nil, err
		}
	}

	// Phase 1: collect matching files with their metadata
	type fileMatch struct {
		path    string
		size    int64
		modTime int64
	}
	var files []fileMatch

	err := fs.WalkDir(fsys, searchPath, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		// Skip hidden entries, but not the root search path itself
		if p != searchPath && len(d.Name()) > 0 && d.Name()[0] == '.' {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if p != searchPath && strings.Count(relPath(searchPath, p), "/")+1 >= maxDepth {
				return fs.SkipDir
			}
			if isGrep && skipDirs[d.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		rel := relPath(searchPath, p)
		if glob != "" && !matchGlob(glob, rel) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		files = append(files, fileMatch{
			path:    p,
			size:    info.Size(),
			modTime: info.ModTime().Unix(),
		})
		// 候选文件数护栏：超大目录树不再把候选列表吃光（超出即停止走查）。
		if len(files) >= searchMaxFiles {
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Sort files by mod time desc (stable for deterministic results)
	sort.SliceStable(files, func(i, j int) bool {
		return files[i].modTime > files[j].modTime
	})

	// Phase 2: glob mode — return file-level results
	if !isGrep {
		results := make([]SearchMatch, 0, min(len(files), limit))
		for _, fm := range files {
			results = append(results, SearchMatch{
				Path:    relPath(searchPath, fm.path),
				IsDir:   false,
				Size:    fm.size,
				ModTime: fm.modTime,
			})
		}
		if len(results) > limit {
			results = results[:limit]
		}
		return results, nil
	}

	// Phase 2: grep mode — scan file contents line by line
	var results []SearchMatch
	for _, fm := range files {
		fileResults, err := grepFile(fsys, fm.path, re)
		if err != nil {
			continue
		}
		rel := relPath(searchPath, fm.path)
		for _, r := range fileResults {
			results = append(results, SearchMatch{
				Path:    rel,
				IsDir:   false,
				Size:    fm.size,
				ModTime: fm.modTime,
				LineNum: r.LineNum,
				Line:    r.Line,
				Column:  r.Column,
			})
			if len(results) >= limit {
				return results[:limit], nil
			}
		}
	}

	return results, nil
}

// grepResult is a raw content match before path resolution.
type grepResult struct {
	LineNum int
	Line    string
	Column  int
}

// grepFile reads a file line by line and returns regex matches.
//
// 读取上限：≤ grepReadLimit 整读；超限走流式（先嗅探文本再按行扫）——整读会把
// 堆顶到文件量级（见文件头护栏说明）。
func grepFile(fsys fs.FS, filePath string, re *regexp.Regexp) ([]grepResult, error) {
	info, err := fs.Stat(fsys, filePath)
	if err != nil {
		return nil, err
	}
	if info.Size() <= int64(grepReadLimit) {
		data, err := fs.ReadFile(fsys, filePath)
		if err != nil {
			return nil, err
		}
		if isBinary(data) {
			return nil, nil
		}
		return grepLines(bytes.NewReader(data), re)
	}
	return grepFileStream(fsys, filePath, re)
}

// grepLines 逐行匹配（整读与流式两条路径的共用实现）。
func grepLines(r io.Reader, re *regexp.Regexp) ([]grepResult, error) {
	var results []grepResult
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024) // max 1MB per line
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := scanner.Text()
		locs := re.FindStringIndex(line)
		if locs == nil {
			continue
		}
		results = append(results, grepResult{
			LineNum: lineNum,
			Line:    line,
			Column:  locs[0] + 1, // 1-based
		})
	}
	if err := scanner.Err(); err != nil {
		return results, err
	}
	return results, nil
}

// grepFileStream 扫描大文件：先嗅探前 grepSniffBytes 判文本，是文本才流式按行扫。
// 二进制判定排在读取之前——否则大二进制文件（git pack / mysql binlog / swapfile）
// 会被整读进内存再丢掉。
func grepFileStream(fsys fs.FS, filePath string, re *regexp.Regexp) ([]grepResult, error) {
	f, err := fsys.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	head := make([]byte, grepSniffBytes)
	n, err := io.ReadFull(f, head)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil, err
	}
	head = head[:n]
	if isBinary(head) {
		return nil, nil
	}
	// head 之后接文件剩余部分；行号与整读路径一致（自文件第 1 行起算）。
	return grepLines(io.MultiReader(bytes.NewReader(head), f), re)
}

// isBinary checks if data appears to be binary by looking for null bytes
// in the first 8KB.
func isBinary(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	n := min(len(data), 8192)
	return bytes.IndexByte(data[:n], 0) >= 0
}

// relPath computes the relative path of p from base.
// Both use "/" as separator (fs.FS convention).
func relPath(base, p string) string {
	if base == "." || base == "" {
		return p
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	if s, ok := strings.CutPrefix(p, base); ok {
		return s
	}
	return p
}
