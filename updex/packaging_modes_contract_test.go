package updex

import (
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// TestPackagedCompletionsAndManPageAreWorldReadable pins package modes
// independently of the build umask (updex#553). The unit entries already pin 0644.
// It also checks the per-format overrides.
func TestPackagedCompletionsAndManPageAreWorldReadable(t *testing.T) {
	data, err := os.ReadFile("../.goreleaser.yaml")
	if err != nil {
		t.Fatalf("read .goreleaser.yaml: %v", err)
	}
	var config goreleaserConfig
	if err := yaml.Unmarshal(data, &config); err != nil {
		t.Fatalf("parse .goreleaser.yaml: %v", err)
	}
	if err := checkPackagedHelpModes(config); err != nil {
		t.Fatal(err)
	}
}

// GoReleaser's mergeOverrides uses mergo.WithOverride: a non-empty override
// contents list replaces the base list for that format. Each effective list
// must contain exactly the four help entries at mode 0644.
func checkPackagedHelpModes(config goreleaserConfig) error {
	if len(config.Nfpms) != 1 {
		return fmt.Errorf("nfpms has %d entries, want 1", len(config.Nfpms))
	}
	pkg := config.Nfpms[0]
	if err := checkHelpContents("nfpms.contents", pkg.Contents); err != nil {
		return err
	}
	for _, format := range slices.Sorted(maps.Keys(pkg.Overrides)) {
		override := pkg.Overrides[format]
		if len(override.Contents) == 0 {
			continue
		}
		if err := checkHelpContents("nfpms.overrides."+format+".contents", override.Contents); err != nil {
			return err
		}
	}
	return nil
}

func checkHelpContents(field string, contents []nfpmContent) error {
	remaining := map[string]string{
		"./completions/updex.bash": "/etc/bash_completion.d/updex",
		"./completions/updex.fish": "/usr/share/fish/completions/updex.fish",
		"./completions/updex.zsh":  "/usr/share/zsh/site-functions/_updex",
		"./manpages/updex.1.gz":    "/usr/share/man/man1/updex.1.gz",
	}
	destinations := make(map[string]struct{}, len(remaining))
	for _, dst := range remaining {
		destinations[dst] = struct{}{}
	}
	for _, content := range contents {
		if !strings.HasPrefix(content.Src, "./completions/") && !strings.HasPrefix(content.Src, "./manpages/") {
			if _, ok := destinations[path.Clean(content.Dst)]; ok {
				return fmt.Errorf("%s has an unexpected entry with src %q for dst %q", field, content.Src, content.Dst)
			}
			continue
		}
		wantDst, ok := remaining[content.Src]
		if !ok {
			return fmt.Errorf("%s has an unexpected or duplicate src %q", field, content.Src)
		}
		if content.Dst != wantDst {
			return fmt.Errorf("%s entry for %s has dst %q, want %q", field, content.Src, content.Dst, wantDst)
		}
		if content.FileInfo.Mode != "0644" {
			return fmt.Errorf("%s entry for %s has mode %q, want 0644", field, content.Dst, content.FileInfo.Mode)
		}
		delete(remaining, content.Src)
	}
	if len(remaining) != 0 {
		return fmt.Errorf("%s is missing src/dst pairs: %v", field, remaining)
	}
	return nil
}

func TestCheckPackagedHelpModes(t *testing.T) {
	const valid = `
nfpms:
  - contents:
      - {src: ./completions/updex.bash, dst: /etc/bash_completion.d/updex, file_info: {mode: 0644}}
      - {src: ./completions/updex.fish, dst: /usr/share/fish/completions/updex.fish, file_info: {mode: 0644}}
      - {src: ./completions/updex.zsh, dst: /usr/share/zsh/site-functions/_updex, file_info: {mode: 0644}}
      - {src: ./manpages/updex.1.gz, dst: /usr/share/man/man1/updex.1.gz, file_info: {mode: 0644}}
`
	const validWithOverride = valid + `    overrides: {deb: {contents: [{src: ./dist/other, dst: /usr/share/doc/updex/other}]}}
`
	setOverride := func(cfg *goreleaserConfig, format string, contents []nfpmContent) {
		override := struct {
			Contents []nfpmContent `yaml:"contents"`
		}{Contents: contents}
		if cfg.Nfpms[0].Overrides == nil {
			cfg.Nfpms[0].Overrides = make(map[string]struct {
				Contents []nfpmContent `yaml:"contents"`
			})
		}
		cfg.Nfpms[0].Overrides[format] = override
	}
	tests := []struct {
		name    string
		yaml    string
		change  func(*goreleaserConfig)
		wantErr string
	}{
		{name: "all four entries"},
		{name: "no package", change: func(cfg *goreleaserConfig) {
			cfg.Nfpms = nil
		}, wantErr: "nfpms has 0 entries, want 1"},
		{name: "missing entry", change: func(cfg *goreleaserConfig) {
			cfg.Nfpms[0].Contents = cfg.Nfpms[0].Contents[:3]
		}, wantErr: "missing src/dst pairs"},
		{name: "missing mode", change: func(cfg *goreleaserConfig) {
			cfg.Nfpms[0].Contents[0].FileInfo.Mode = ""
		}, wantErr: `/etc/bash_completion.d/updex has mode "", want 0644`},
		{name: "private mode", change: func(cfg *goreleaserConfig) {
			cfg.Nfpms[0].Contents[0].FileInfo.Mode = "0600"
		}, wantErr: `/etc/bash_completion.d/updex has mode "0600", want 0644`},
		{name: "wrong destination", change: func(cfg *goreleaserConfig) {
			cfg.Nfpms[0].Contents[0].Dst = "/wrong"
		}, wantErr: `has dst "/wrong", want "/etc/bash_completion.d/updex"`},
		{name: "extra entry", change: func(cfg *goreleaserConfig) {
			extra := cfg.Nfpms[0].Contents[0]
			extra.Src = "./completions/updex.nu"
			extra.Dst = "/usr/share/nushell/completions/updex.nu"
			cfg.Nfpms[0].Contents = append(cfg.Nfpms[0].Contents, extra)
		}, wantErr: `unexpected or duplicate src "./completions/updex.nu"`},
		{name: "other source for a destination", change: func(cfg *goreleaserConfig) {
			extra := cfg.Nfpms[0].Contents[3]
			extra.Src = "./dist/updex.1.gz"
			cfg.Nfpms[0].Contents = append(cfg.Nfpms[0].Contents, extra)
		}, wantErr: `unexpected entry with src "./dist/updex.1.gz" for dst "/usr/share/man/man1/updex.1.gz"`},
		{name: "other source for an unclean destination", change: func(cfg *goreleaserConfig) {
			extra := cfg.Nfpms[0].Contents[0]
			extra.Src = "./dist/updex.bash"
			extra.Dst = "/etc/bash_completion.d/./updex"
			cfg.Nfpms[0].Contents = append(cfg.Nfpms[0].Contents, extra)
		}, wantErr: `unexpected entry with src "./dist/updex.bash" for dst "/etc/bash_completion.d/./updex"`},
		{name: "override dependencies only", yaml: valid + `    overrides: {deb: {dependencies: [erofs-utils]}}`},
		{name: "override with all four entries", change: func(cfg *goreleaserConfig) {
			setOverride(cfg, "rpm", slices.Clone(cfg.Nfpms[0].Contents))
		}},
		{name: "override replaces the help entries", change: func(cfg *goreleaserConfig) {
			other := nfpmContent{Src: "./dist/other", Dst: "/usr/share/doc/updex/other"}
			other.FileInfo.Mode = "0644"
			setOverride(cfg, "deb", []nfpmContent{other})
		}, wantErr: "nfpms.overrides.deb.contents is missing src/dst pairs"},
		{name: "override to a destination", change: func(cfg *goreleaserConfig) {
			contents := slices.Clone(cfg.Nfpms[0].Contents)
			extra := nfpmContent{Src: "./dist/updex.1.gz", Dst: "/usr/share/man/man1/updex.1.gz"}
			setOverride(cfg, "rpm", append(contents, extra))
		}, wantErr: `nfpms.overrides.rpm.contents has an unexpected entry with src "./dist/updex.1.gz"`},
		{name: "override with a private mode", change: func(cfg *goreleaserConfig) {
			contents := slices.Clone(cfg.Nfpms[0].Contents)
			contents[0].FileInfo.Mode = "0600"
			setOverride(cfg, "apk", contents)
		}, wantErr: `nfpms.overrides.apk.contents entry for /etc/bash_completion.d/updex has mode "0600", want 0644`},
		{name: "override decoded from yaml", yaml: validWithOverride, wantErr: "nfpms.overrides.deb.contents is missing src/dst pairs"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := test.yaml
			if fixture == "" {
				fixture = valid
			}
			var config goreleaserConfig
			if err := yaml.Unmarshal([]byte(fixture), &config); err != nil {
				t.Fatal(err)
			}
			if test.change != nil {
				test.change(&config)
			}
			err := checkPackagedHelpModes(config)
			if test.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Errorf("checkPackagedHelpModes: got %v, want an error containing %q", err, test.wantErr)
			}
		})
	}
}
