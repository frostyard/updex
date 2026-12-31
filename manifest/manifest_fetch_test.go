package manifest_test

import (
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/frostyard/updex/v2/internal/testutil"
	"github.com/frostyard/updex/v2/manifest"
)

func TestFetchManifestContent(t *testing.T) {
	const signInPage = "<!doctype html>\n<html><title>Network sign-in</title></html>\n"
	hash := strings.Repeat("aB", 32)
	nonHex := strings.Repeat("z", 64)
	tests := []struct {
		name    string
		body    string
		verify  bool
		want    map[string]string
		wantErr error
	}{
		{name: "sign-in page", body: signInPage, wantErr: manifest.ErrInvalidManifest},
		{name: "sign-in page with verification", body: signInPage, verify: true, wantErr: manifest.ErrSignatureNotFound},
		{name: "empty file"},
		{name: "blank lines", body: " \n\t\r\n"},
		{name: "comments only", body: "# comment\n\n  # comment\n"},
		{name: "64 non-hex characters", body: nonHex + "  test_1.raw", wantErr: manifest.ErrInvalidManifest},
		{name: "binary marker without filename", body: hash + " *", wantErr: manifest.ErrInvalidManifest},
		{
			name: "mixed list",
			body: "not a checksum line\n" + hash + " *test_1.raw\n" + nonHex + "  test_1.raw\n" + hash + " *\n",
			want: map[string]string{"test_1.raw": strings.ToLower(hash)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := testutil.NewTestServer(t, testutil.TestServerFiles{
				Content: map[string][]byte{"updates/SHA256SUMS": []byte(tt.body)},
			})
			t.Cleanup(server.Close)

			m, err := manifest.Fetch(t.Context(), server.Client(), server.URL+"/updates", tt.verify)
			if tt.wantErr != nil {
				if m != nil || !errors.Is(err, tt.wantErr) {
					t.Fatalf("Fetch() = %v, %v; want nil, %v", m, err, tt.wantErr)
				}
				return
			}
			if err != nil || m == nil {
				t.Fatalf("Fetch() = %v, %v; want a manifest and no error", m, err)
			}
			if !maps.Equal(m.Files, tt.want) {
				t.Errorf("Files = %v, want %v", m.Files, tt.want)
			}
		})
	}
}
