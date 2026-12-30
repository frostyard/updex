package manifest

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/frostyard/updex/v2/internal/fault"
	"github.com/frostyard/updex/v2/internal/httpclient"
	"github.com/frostyard/updex/v2/internal/retry"
)

const maxManifestSize = 4 << 20

// ErrInvalidManifest is wrapped into Fetch's error when SHA256SUMS has
// non-blank, non-comment content but no valid checksum entries.
var ErrInvalidManifest = errors.New("no valid checksum entries")

// Manifest represents a parsed SHA256SUMS manifest
type Manifest struct {
	URL   string            // Base URL where manifest was fetched from
	Files map[string]string // filename -> SHA256 hash
	// Verified reports whether the detached GPG signature was checked and
	// valid when this manifest was fetched. It is false for verify=false
	// fetches. Callers that cache manifests use it to ensure a transfer that
	// requires verification never consumes a manifest fetched without it.
	Verified bool
}

type retrySettings struct {
	cfg    retry.Config
	notify retry.Notify
}

// Option configures manifest fetch behavior.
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

func resolveRetry(opts ...Option) retrySettings {
	settings := retrySettings{cfg: retry.DefaultConfig}
	for _, opt := range opts {
		opt(&settings)
	}
	return settings
}

// Fetch downloads and parses a SHA256SUMS manifest from the given base URL.
// If httpClient is nil, a default client with a 30-second timeout is used;
// that default refuses a redirect that downgrades the request from HTTPS to
// HTTP. A caller-supplied httpClient keeps its own redirect policy.
// If verify is true, it verifies the GPG signature before parsing.
// Empty manifests and those with only blank lines or comments are valid;
// malformed manifests with no valid entries return ErrInvalidManifest.
func Fetch(ctx context.Context, httpClient *http.Client, baseURL string, verify bool, opts ...Option) (*Manifest, error) {
	manifestURL := strings.TrimRight(baseURL, "/") + "/SHA256SUMS"

	if httpClient == nil {
		httpClient = httpclient.New(30 * time.Second)
	}
	rs := resolveRetry(opts...)

	var content []byte
	err := retry.Do(ctx, rs.cfg, rs.notify, func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
		if err != nil {
			return fmt.Errorf("failed to create request: %w", err)
		}

		resp, err := httpClient.Do(req)
		if err != nil {
			return retry.TransientIfNetwork(fmt.Errorf("failed to fetch manifest: %w", err))
		}
		defer func() { _ = resp.Body.Close() }()

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError {
			return retry.Transient(fault.Mark(fault.HTTPStatus, fmt.Errorf("manifest fetch failed with status: %s", resp.Status)))
		}
		if resp.StatusCode != http.StatusOK {
			return fault.Mark(fault.HTTPStatus, fmt.Errorf("manifest fetch failed with status: %s", resp.Status))
		}

		content, err = io.ReadAll(io.LimitReader(resp.Body, maxManifestSize+1))
		if err != nil {
			return retry.TransientIfNetwork(fmt.Errorf("failed to read manifest: %w", err))
		}
		if len(content) > maxManifestSize {
			return fmt.Errorf("manifest response exceeds maximum allowed size (%d bytes): read %d", maxManifestSize, len(content))
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	// Verify GPG signature if requested
	if verify {
		sigURL := manifestURL + ".gpg"
		if err := verifySignature(ctx, httpClient, sigURL, content, rs); err != nil {
			return nil, fmt.Errorf("signature verification failed: %w", err)
		}
	}

	// Parse manifest
	m, err := parseManifest(content)
	if err != nil {
		return nil, fmt.Errorf("failed to parse manifest: %w", err)
	}

	m.URL = baseURL
	// verifySignature returned nil above whenever verify was requested, so
	// Verified mirrors the request: true only after a successful check.
	m.Verified = verify
	return m, nil
}

// parseManifest parses SHA256SUMS format content
func parseManifest(content []byte) (*Manifest, error) {
	m := &Manifest{
		Files: make(map[string]string),
	}

	var hasContent bool
	scanner := bufio.NewScanner(strings.NewReader(string(content)))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		hasContent = true

		// Format: <hash>  <filename> or <hash> *<filename> (binary mode)
		parts := strings.Fields(line)
		if len(parts) < 2 {
			continue
		}

		hash := parts[0]
		filename := strings.TrimPrefix(parts[1], "*")
		if len(hash) != hex.EncodedLen(sha256.Size) || filename == "" {
			continue
		}
		var decoded [sha256.Size]byte
		if _, err := hex.Decode(decoded[:], []byte(hash)); err != nil {
			continue
		}

		m.Files[filename] = strings.ToLower(hash)
	}

	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if hasContent && len(m.Files) == 0 {
		return nil, fault.Mark(fault.Other, ErrInvalidManifest)
	}

	return m, nil
}

// VerifyHash verifies that a file's SHA256 hash matches the expected value
func VerifyHash(filePath string, expectedHash string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("failed to open file: %w", err)
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("failed to compute hash: %w", err)
	}

	actualHash := fmt.Sprintf("%x", h.Sum(nil))
	if actualHash != strings.ToLower(expectedHash) {
		return fault.Mark(fault.Checksum, fmt.Errorf("hash mismatch: expected %s, got %s", expectedHash, actualHash))
	}

	return nil
}

// VerifyHashReader verifies SHA256 hash while reading, returns a reader that checks on close
func VerifyHashReader(r io.Reader, expectedHash string) *HashVerifyReader {
	return &HashVerifyReader{
		reader:       r,
		hasher:       sha256.New(),
		expectedHash: strings.ToLower(expectedHash),
	}
}

// HashVerifyReader wraps a reader and computes SHA256 while reading
type HashVerifyReader struct {
	reader       io.Reader
	hasher       io.Writer
	expectedHash string
	actualHash   string
}

func (h *HashVerifyReader) Read(p []byte) (n int, err error) {
	n, err = h.reader.Read(p)
	if n > 0 {
		_, _ = h.hasher.Write(p[:n])
	}
	if err == io.EOF {
		// Compute final hash
		if hasher, ok := h.hasher.(interface{ Sum([]byte) []byte }); ok {
			h.actualHash = fmt.Sprintf("%x", hasher.Sum(nil))
		}
	}
	return n, err
}

// Verify checks if the hash matches after reading is complete
func (h *HashVerifyReader) Verify() error {
	if h.actualHash == "" {
		return fmt.Errorf("file not fully read yet")
	}
	if h.actualHash != h.expectedHash {
		return fault.Mark(fault.Checksum, fmt.Errorf("hash mismatch: expected %s, got %s", h.expectedHash, h.actualHash))
	}
	return nil
}
