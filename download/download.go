package download

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/frostyard/updex/v2/internal/dirmode"
	"github.com/frostyard/updex/v2/internal/fault"
	"github.com/frostyard/updex/v2/internal/httpclient"
	"github.com/frostyard/updex/v2/internal/retry"
)

// ProgressFunc is called before downloading begins with the response content
// length (-1 if unknown). It returns an io.Writer that will receive downloaded
// bytes for progress tracking. Return nil to disable progress tracking.
// Retries call ProgressFunc once per attempt, so implementations should return
// a fresh independent writer each time to avoid double-counting progress.
type ProgressFunc func(contentLength int64) io.Writer

type retrySettings struct {
	cfg                 retry.Config
	notify              retry.Notify
	maxDecompressedSize int64
	maxDownloadSize     int64
}

// Option configures download behavior.
type Option func(*retrySettings)

// WithRetryConfig configures bounded retry attempts and base backoff delay.
func WithRetryConfig(maxAttempts int, baseDelay time.Duration) Option {
	return func(settings *retrySettings) {
		settings.cfg = retry.Config{
			MaxAttempts: maxAttempts,
			BaseDelay:   baseDelay,
		}
	}
}

// WithRetryNotify configures a callback called before retry backoff sleeps.
func WithRetryNotify(fn func(attempt, maxAttempts int, reason error)) Option {
	return func(settings *retrySettings) {
		settings.notify = retry.Notify(fn)
	}
}

// DefaultMaxDecompressedSize is the maximum decompressed image size used by
// Download when WithMaxDecompressedSize is not supplied.
const DefaultMaxDecompressedSize int64 = 8 << 30

// WithMaxDecompressedSize sets the maximum number of decompressed bytes that
// Download will write. The value must be greater than zero.
func WithMaxDecompressedSize(bytes int64) Option {
	return func(settings *retrySettings) {
		settings.maxDecompressedSize = bytes
	}
}

// ErrDownloadTooLarge reports that the bytes read from the server (the
// compressed, or for an uncompressed image the raw, payload) crossed the
// configured download ceiling before hash verification could reject them.
var ErrDownloadTooLarge = errors.New("downloaded image exceeds the maximum size")

// DefaultMaxDownloadSize bounds the bytes Download reads from the server, so a
// malicious or misbehaving mirror cannot stream unbounded data to disk (as
// root) before the post-download hash and signature checks can reject it. It
// applies to the payload as received — the compressed image, or an
// uncompressed image where DefaultMaxDecompressedSize never applies. The
// ceiling is a small multiple of the decompressed cap (twice
// DefaultMaxDecompressedSize): a compressed image is typically far smaller than
// its decompressed form and an uncompressed one equals it, so twice the
// decompressed limit bounds both with headroom. It is a resource-exhaustion
// guard, not a tuning knob for ordinary images; raise it with
// WithMaxDownloadSize for a legitimately larger payload.
const DefaultMaxDownloadSize int64 = 2 * DefaultMaxDecompressedSize

// WithMaxDownloadSize sets the maximum number of bytes Download will read from
// the server before failing with ErrDownloadTooLarge. The value must be greater
// than zero.
func WithMaxDownloadSize(bytes int64) Option {
	return func(settings *retrySettings) {
		settings.maxDownloadSize = bytes
	}
}

// syncFile flushes a written file to stable storage. It is a package-level
// seam so tests can observe which files are synced and inject sync failures.
var syncFile = func(f *os.File) error { return f.Sync() }

// closeCopyFile closes the destination temp file used by copyFile. It is a
// package-level seam so tests can inject the otherwise rare close failure.
var closeCopyFile = func(f *os.File) error { return f.Close() }

func resolveRetry(opts ...Option) retrySettings {
	settings := retrySettings{
		cfg:                 retry.DefaultConfig,
		maxDecompressedSize: DefaultMaxDecompressedSize,
		maxDownloadSize:     DefaultMaxDownloadSize,
	}
	for _, opt := range opts {
		opt(&settings)
	}
	return settings
}

// Download fetches a file from URL, verifies its hash, decompresses if needed,
// and atomically writes it to the target path. On every path (direct,
// decompressed, and cross-device copy) the file that ends up at targetPath is
// fsynced before it is renamed into place. A missing target directory, and its
// missing parents, are created with mode 0755 whatever the process umask is,
// so a read-only reader can list them; an existing directory keeps its mode.
// The mode is set only in a trusted parent: one owned by the effective user
// or root that group and others cannot write, or that has the sticky bit;
// in any other parent a new directory keeps the mode the umask gives it. A
// caller that wants a private directory creates it first and passes a path
// inside it. If httpClient is nil, a default client with a 10-minute timeout
// is used; that default refuses a redirect that downgrades the request from
// HTTPS to HTTP. A caller-supplied httpClient keeps its own redirect policy. If onProgress is non-nil, it is
// called with the content length after the HTTP response is received, and the
// returned writer receives downloaded bytes for progress tracking.
func Download(ctx context.Context, httpClient *http.Client, url, targetPath, expectedHash string, mode uint32, onProgress ProgressFunc, opts ...Option) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Create target directory if needed
	targetDir := filepath.Dir(targetPath)
	if err := dirmode.MkdirAll(targetDir, 0o755); err != nil {
		return fmt.Errorf("failed to create target directory: %w", err)
	}

	if httpClient == nil {
		httpClient = httpclient.New(10 * time.Minute)
	}
	rs := resolveRetry(opts...)
	if rs.maxDecompressedSize <= 0 {
		return fmt.Errorf("maximum decompressed size must be greater than zero")
	}
	if rs.maxDownloadSize <= 0 {
		return fmt.Errorf("maximum download size must be greater than zero")
	}

	var tmpPath string
	err := retry.Do(ctx, rs.cfg, rs.notify, func() error {
		tmpFile, err := os.CreateTemp(targetDir, ".updex-download-*")
		if err != nil {
			return fmt.Errorf("failed to create temp file: %w", err)
		}
		attemptPath := tmpFile.Name()
		keepTemp := false
		defer func() {
			_ = tmpFile.Close()
			if !keepTemp {
				_ = os.Remove(attemptPath)
			}
		}()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return fmt.Errorf("failed to create request: %w", err)
		}

		resp, err := httpClient.Do(req)
		if err != nil {
			return retry.TransientIfNetwork(fmt.Errorf("failed to download: %w", err))
		}
		defer func() { _ = resp.Body.Close() }()

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError {
			return retry.Transient(fault.Mark(fault.HTTPStatus, fmt.Errorf("download failed with status: %s", resp.Status)))
		}
		if resp.StatusCode != http.StatusOK {
			return fault.Mark(fault.HTTPStatus, fmt.Errorf("download failed with status: %s", resp.Status))
		}

		// Reject an over-limit payload before streaming when the server
		// declares its size, so a hostile Content-Length never even starts a
		// write.
		if resp.ContentLength > rs.maxDownloadSize {
			return fmt.Errorf("%w: Content-Length %d exceeds the limit of %d bytes", ErrDownloadTooLarge, resp.ContentLength, rs.maxDownloadSize)
		}

		// Compute hash while downloading
		hasher := sha256.New()
		reader := io.TeeReader(resp.Body, hasher)

		// Write to temp file with optional progress
		var dst io.Writer = tmpFile
		if onProgress != nil {
			if pw := onProgress(resp.ContentLength); pw != nil {
				dst = io.MultiWriter(tmpFile, pw)
			}
		}
		// Bound the bytes read from the (untrusted) server: read at most one
		// byte past the ceiling, so an unbounded or under-declared response
		// cannot fill the disk before the hash check below can reject it. This
		// also covers the uncompressed path, where maxDecompressedSize never
		// applies. ErrDownloadTooLarge is not transient, so the retry loop
		// stops rather than re-streaming.
		written, err := io.Copy(dst, io.LimitReader(reader, rs.maxDownloadSize+1))
		if err != nil {
			return retry.TransientIfNetwork(fmt.Errorf("failed to write file: %w", err))
		}
		if written > rs.maxDownloadSize {
			return fmt.Errorf("%w of %d bytes", ErrDownloadTooLarge, rs.maxDownloadSize)
		}

		// Verify hash of compressed file
		actualHash := fmt.Sprintf("%x", hasher.Sum(nil))
		if actualHash != strings.ToLower(expectedHash) {
			return fault.Mark(fault.Checksum, fmt.Errorf("hash mismatch: expected %s, got %s", expectedHash, actualHash))
		}

		// Persist the verified bytes before the temp file is closed and
		// renamed, so a crash after install cannot leave an empty or
		// partial image behind the sysext link.
		if err := syncFile(tmpFile); err != nil {
			return fmt.Errorf("failed to sync temp file: %w", err)
		}

		// Close temp file before decompression
		if err := tmpFile.Close(); err != nil {
			return fmt.Errorf("failed to close temp file: %w", err)
		}

		tmpPath = attemptPath
		keepTemp = true
		return nil
	})
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmpPath) }()

	// Determine if decompression is needed and get final path
	finalPath := targetPath
	decompressedPath := tmpPath + ".decompressed"

	compressionType := detectCompression(url)
	if compressionType != "" {
		// Decompress to another temp file
		if err := decompressFile(ctx, tmpPath, decompressedPath, compressionType, rs.maxDecompressedSize); err != nil {
			_ = os.Remove(decompressedPath)
			return fmt.Errorf("decompression failed: %w", err)
		}
		// Remove compressed temp and use decompressed
		_ = os.Remove(tmpPath)
		tmpPath = decompressedPath
	}

	// Set file mode
	if mode == 0 {
		mode = 0644
	}
	if err := os.Chmod(tmpPath, os.FileMode(mode)); err != nil {
		return fmt.Errorf("failed to set file mode: %w", err)
	}

	// Nothing appears at the target after the end of ctx.
	if err := ctx.Err(); err != nil {
		return err
	}
	// Atomic rename to final location
	if err := os.Rename(tmpPath, finalPath); err != nil {
		// Cross-device link? Try copy instead
		if err := copyFile(ctx, tmpPath, finalPath, os.FileMode(mode)); err != nil {
			return fmt.Errorf("failed to move file to target: %w", err)
		}
		_ = os.Remove(tmpPath)
	}

	return nil
}

// detectCompression determines compression type from filename
func detectCompression(filename string) string {
	lower := strings.ToLower(filename)
	switch {
	case strings.HasSuffix(lower, ".xz"):
		return "xz"
	case strings.HasSuffix(lower, ".gz"):
		return "gz"
	case strings.HasSuffix(lower, ".zst"), strings.HasSuffix(lower, ".zstd"):
		return "zstd"
	default:
		return ""
	}
}

// compressionSuffixes lists the filename suffixes Download decompresses,
// longest first so ".zstd" is stripped before ".zst" can match.
var compressionSuffixes = []string{".zstd", ".zst", ".xz", ".gz"}

// StripCompressionSuffix removes a trailing compression suffix (.xz, .gz,
// .zst, .zstd) from a filename. Download always stores files decompressed, so
// installed filenames must not carry a compression suffix; use this to derive
// the on-disk name from a pattern that includes one.
func StripCompressionSuffix(filename string) string {
	lower := strings.ToLower(filename)
	for _, suffix := range compressionSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return filename[:len(filename)-len(suffix)]
		}
	}
	return filename
}

// ctxReader fails with the error of ctx once ctx has ended, so a long copy or
// decompression stops with its caller.
type ctxReader struct {
	ctx context.Context
	io.Reader
}

func (r ctxReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

// copyFile atomically copies a file with the given mode. It writes to a temp
// file on the destination device, syncs to disk, then renames into place.
func copyFile(ctx context.Context, src, dst string, mode os.FileMode) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = srcFile.Close() }()

	// Create temp file on the same device as dst for atomic rename
	tmpFile, err := os.CreateTemp(filepath.Dir(dst), ".updex-copy-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	defer func() { _ = os.Remove(tmpPath) }() // clean up on failure

	if _, err := io.Copy(tmpFile, ctxReader{ctx, srcFile}); err != nil {
		_ = tmpFile.Close()
		return err
	}

	// Ensure data is persisted to disk before the atomic rename
	if err := syncFile(tmpFile); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("failed to sync destination file: %w", err)
	}
	if err := closeCopyFile(tmpFile); err != nil {
		return fmt.Errorf("failed to close destination file: %w", err)
	}

	if err := os.Chmod(tmpPath, mode); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	return os.Rename(tmpPath, dst)
}
