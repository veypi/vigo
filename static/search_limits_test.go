//
// search_limits_test.go
// Copyright (C) 2026 veypi <i@veypi.com>
//
// Distributed under terms of the Apache License 2.0.
//

package static

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// lowerLimit 临时下调某个护栏阈值，测试结束自动还原。
func lowerLimit(t *testing.T, target *int, value int) {
	t.Helper()
	old := *target
	*target = value
	t.Cleanup(func() { *target = old })
}

// TestSearchLargeFileStreamed 大文件走流式路径：命中仍要找到，且行号与整读一致。
//
// 事故背景：grep 模式原先对每个候选文件整读，4GB 的 /swapfile 就能申请 4GB 堆。
// 现在 > grepReadLimit 的文件改为"嗅探文本 + 流式按行扫"。
func TestSearchLargeFileStreamed(t *testing.T) {
	lowerLimit(t, &grepReadLimit, 1024)

	var sb strings.Builder
	for i := 1; i <= 200; i++ {
		fmt.Fprintf(&sb, "line %d padding padding padding\n", i)
	}
	sb.WriteString("NEEDLE at the end\n")

	fsys := fstest.MapFS{
		"big.txt": &fstest.MapFile{
			Data:    []byte(sb.String()),
			Mode:    0o644,
			ModTime: time.Unix(1000, 0),
		},
	}

	results, err := Search(fsys, ".", "", `NEEDLE`, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 match in the streamed file, got %d: %v", len(results), results)
	}
	if results[0].LineNum != 201 {
		t.Fatalf("expected line 201, got %d", results[0].LineNum)
	}
	if results[0].Column != 1 {
		t.Fatalf("expected column 1, got %d", results[0].Column)
	}
}

// TestSearchLargeBinarySkipped 大二进制文件在读取之前就被跳过（不再整读）。
func TestSearchLargeBinarySkipped(t *testing.T) {
	lowerLimit(t, &grepReadLimit, 1024)

	body := append([]byte("ELF\x00\x00"), []byte(strings.Repeat("binary payload ", 400))...)
	fsys := fstest.MapFS{
		"big.bin": &fstest.MapFile{
			Data:    body,
			Mode:    0o644,
			ModTime: time.Unix(1000, 0),
		},
	}

	results, err := Search(fsys, ".", "", `binary`, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 0 {
		t.Fatalf("binary file must be skipped, got %d: %v", len(results), results)
	}
}

// TestSearchDepthCap 深度护栏：超过上限的子目录不再走查。
func TestSearchDepthCap(t *testing.T) {
	lowerLimit(t, &searchDefaultDepth, 2)

	fsys := fstest.MapFS{
		"top.txt":      &fstest.MapFile{Data: []byte("hello top\n"), Mode: 0o644},
		"a/mid.txt":    &fstest.MapFile{Data: []byte("hello mid\n"), Mode: 0o644},
		"a/b/deep.txt": &fstest.MapFile{Data: []byte("hello deep\n"), Mode: 0o644},
	}

	results, err := Search(fsys, ".", "", `hello`, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if strings.Contains(r.Path, "deep") {
			t.Fatalf("depth cap not applied, matched %s", r.Path)
		}
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 matches within the depth cap, got %d: %v", len(results), results)
	}
}

// TestSearchFileCountCap 候选文件数护栏：超出即停止走查。
func TestSearchFileCountCap(t *testing.T) {
	lowerLimit(t, &searchMaxFiles, 2)

	fsys := fstest.MapFS{
		"a.txt": &fstest.MapFile{Data: []byte("x\n"), Mode: 0o644},
		"b.txt": &fstest.MapFile{Data: []byte("x\n"), Mode: 0o644},
		"c.txt": &fstest.MapFile{Data: []byte("x\n"), Mode: 0o644},
		"d.txt": &fstest.MapFile{Data: []byte("x\n"), Mode: 0o644},
	}

	results, err := Search(fsys, ".", "*", "", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) > 2 {
		t.Fatalf("file count cap not applied, got %d files: %v", len(results), results)
	}
}
