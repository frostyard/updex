package download

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
)

func TestDecompressReaderGzip(t *testing.T) {
	// Create gzip compressed data
	original := []byte("hello world, this is test data for gzip compression")
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(original); err != nil {
		t.Fatalf("failed to compress test data: %v", err)
	}
	_ = gw.Close()

	// Test decompression
	reader, err := DecompressReader(&buf, "gz")
	if err != nil {
		t.Fatalf("DecompressReader() error = %v", err)
	}
	defer func() { _ = reader.Close() }()

	result, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}

	if !bytes.Equal(result, original) {
		t.Errorf("decompressed content mismatch: got %q, want %q", string(result), string(original))
	}
}

func TestDecompressReaderZstd(t *testing.T) {
	// Create zstd compressed data
	original := []byte("hello world, this is test data for zstd compression")
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatalf("failed to create zstd writer: %v", err)
	}
	if _, err := zw.Write(original); err != nil {
		t.Fatalf("failed to compress test data: %v", err)
	}
	_ = zw.Close()

	// Test decompression
	reader, err := DecompressReader(bytes.NewReader(buf.Bytes()), "zstd")
	if err != nil {
		t.Fatalf("DecompressReader() error = %v", err)
	}
	defer func() { _ = reader.Close() }()

	result, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}

	if !bytes.Equal(result, original) {
		t.Errorf("decompressed content mismatch: got %q, want %q", string(result), string(original))
	}
}

func TestDecompressReaderXZ(t *testing.T) {
	// Create xz compressed data
	original := []byte("hello world, this is test data for xz compression")
	var buf bytes.Buffer
	xw, err := xz.NewWriter(&buf)
	if err != nil {
		t.Fatalf("failed to create xz writer: %v", err)
	}
	if _, err := xw.Write(original); err != nil {
		t.Fatalf("failed to compress test data: %v", err)
	}
	_ = xw.Close()

	// Test decompression
	reader, err := DecompressReader(bytes.NewReader(buf.Bytes()), "xz")
	if err != nil {
		t.Fatalf("DecompressReader() error = %v", err)
	}
	defer func() { _ = reader.Close() }()

	result, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}

	if !bytes.Equal(result, original) {
		t.Errorf("decompressed content mismatch: got %q, want %q", string(result), string(original))
	}
}

func TestDecompressReaderNoCompression(t *testing.T) {
	original := []byte("plain text data, no compression")
	reader, err := DecompressReader(bytes.NewReader(original), "")
	if err != nil {
		t.Fatalf("DecompressReader() error = %v", err)
	}
	defer func() { _ = reader.Close() }()

	result, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}

	if !bytes.Equal(result, original) {
		t.Errorf("content mismatch: got %q, want %q", string(result), string(original))
	}
}

func TestDecompressReaderUnsupported(t *testing.T) {
	_, err := DecompressReader(bytes.NewReader([]byte{}), "unsupported")
	if err == nil {
		t.Error("expected error for unsupported compression type")
	}
}

func TestDetectCompression(t *testing.T) {
	tests := []struct {
		filename string
		expected string
	}{
		{"file.raw.xz", "xz"},
		{"file.raw.XZ", "xz"},
		{"file.raw.gz", "gz"},
		{"file.raw.GZ", "gz"},
		{"file.raw.zst", "zstd"},
		{"file.raw.zstd", "zstd"},
		{"file.raw.ZSTD", "zstd"},
		{"file.raw", ""},
		{"file.txt", ""},
		{"", ""},
	}

	for _, tt := range tests {
		t.Run(tt.filename, func(t *testing.T) {
			result := detectCompression(tt.filename)
			if result != tt.expected {
				t.Errorf("detectCompression(%q) = %q, want %q", tt.filename, result, tt.expected)
			}
		})
	}
}

func TestDecompressFile(t *testing.T) {
	// Create temp directory
	tmpDir := t.TempDir()

	// Create gzip compressed file
	original := []byte("test data for file decompression")
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(original); err != nil {
		t.Fatalf("failed to compress test data: %v", err)
	}
	_ = gw.Close()

	srcPath := tmpDir + "/test.gz"
	dstPath := tmpDir + "/test.out"

	if err := os.WriteFile(srcPath, buf.Bytes(), 0644); err != nil {
		t.Fatalf("failed to write compressed file: %v", err)
	}

	// Test decompression
	if err := decompressFile(t.Context(), srcPath, dstPath, "gz", DefaultMaxDecompressedSize); err != nil {
		t.Fatalf("decompressFile() error = %v", err)
	}

	// Verify result
	result, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatalf("failed to read decompressed file: %v", err)
	}

	if !bytes.Equal(result, original) {
		t.Errorf("decompressed content mismatch")
	}
}

func TestDecompressFileZstd(t *testing.T) {
	tmpDir := t.TempDir()

	original := []byte("test data for zstd file decompression")
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatalf("failed to create zstd writer: %v", err)
	}
	if _, err := zw.Write(original); err != nil {
		t.Fatalf("failed to compress test data: %v", err)
	}
	_ = zw.Close()

	srcPath := tmpDir + "/test.zst"
	dstPath := tmpDir + "/test.out"

	if err := os.WriteFile(srcPath, buf.Bytes(), 0644); err != nil {
		t.Fatalf("failed to write compressed file: %v", err)
	}

	if err := decompressFile(t.Context(), srcPath, dstPath, "zstd", DefaultMaxDecompressedSize); err != nil {
		t.Fatalf("decompressFile() error = %v", err)
	}

	result, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatalf("failed to read decompressed file: %v", err)
	}

	if !bytes.Equal(result, original) {
		t.Errorf("decompressed content mismatch")
	}
}

func TestDecompressFileXZ(t *testing.T) {
	tmpDir := t.TempDir()

	original := []byte("test data for xz file decompression")
	var buf bytes.Buffer
	xw, err := xz.NewWriter(&buf)
	if err != nil {
		t.Fatalf("failed to create xz writer: %v", err)
	}
	if _, err := xw.Write(original); err != nil {
		t.Fatalf("failed to compress test data: %v", err)
	}
	_ = xw.Close()

	srcPath := tmpDir + "/test.xz"
	dstPath := tmpDir + "/test.out"

	if err := os.WriteFile(srcPath, buf.Bytes(), 0644); err != nil {
		t.Fatalf("failed to write compressed file: %v", err)
	}

	if err := decompressFile(t.Context(), srcPath, dstPath, "xz", DefaultMaxDecompressedSize); err != nil {
		t.Fatalf("decompressFile() error = %v", err)
	}

	result, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatalf("failed to read decompressed file: %v", err)
	}

	if !bytes.Equal(result, original) {
		t.Errorf("decompressed content mismatch")
	}
}

func TestDecompressFileUnsupported(t *testing.T) {
	tmpDir := t.TempDir()
	srcPath := tmpDir + "/test.bin"
	dstPath := tmpDir + "/test.out"

	if err := os.WriteFile(srcPath, []byte("data"), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	err := decompressFile(t.Context(), srcPath, dstPath, "unsupported", DefaultMaxDecompressedSize)
	if err == nil {
		t.Error("expected error for unsupported compression type")
	}
}

func TestDecompressFileNonexistentSource(t *testing.T) {
	tmpDir := t.TempDir()
	err := decompressFile(t.Context(), "/nonexistent/path", tmpDir+"/test.out", "gz", DefaultMaxDecompressedSize)
	if err == nil {
		t.Error("expected error for nonexistent source file")
	}
}

func TestStripCompressionSuffix(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"foo_1.0.raw.zst", "foo_1.0.raw"},
		{"foo_1.0.raw.zstd", "foo_1.0.raw"},
		{"foo_1.0.raw.xz", "foo_1.0.raw"},
		{"foo_1.0.raw.gz", "foo_1.0.raw"},
		{"foo_1.0.raw", "foo_1.0.raw"},
		{"foo_1.0.RAW.ZST", "foo_1.0.RAW"},
	}

	for _, tt := range tests {
		if got := StripCompressionSuffix(tt.in); got != tt.want {
			t.Errorf("StripCompressionSuffix(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// TestLongFileWorkStopsWithTheContext: an image can have gigabytes, so the
// steps after the transfer must end with the context too.
func TestLongFileWorkStopsWithTheContext(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.gz")
	var compressed bytes.Buffer
	w := gzip.NewWriter(&compressed)
	if _, err := w.Write([]byte("content")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, compressed.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := decompressFile(ctx, src, filepath.Join(dir, "out"), "gz", DefaultMaxDecompressedSize); !errors.Is(err, context.Canceled) {
		t.Errorf("decompressFile() = %v, want context.Canceled", err)
	}
	dst := filepath.Join(dir, "copy")
	if err := copyFile(ctx, src, dst, 0o644); !errors.Is(err, context.Canceled) {
		t.Errorf("copyFile() = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("copyFile() left a file: %v", err)
	}
}
