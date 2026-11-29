package shell

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestInit(t *testing.T) {
	for _, sh := range []string{"zsh", "bash", "fish"} {
		if _, err := Init(sh); err != nil {
			t.Errorf("Init(%s): %v", sh, err)
		}
	}
	if _, err := Init("cmd.exe"); err == nil {
		t.Error("Init(cmd.exe) succeeded, want an unsupported-shell error")
	}
}

// TestCwdHandoff exercises the shell function with a fake fndr on PATH.
func TestCwdHandoff(t *testing.T) {
	for _, sh := range []struct {
		name string
		args []string // run the script given last, without the user's config
		code string
	}{
		{"zsh", []string{"-f", "-c"}, "$?"},
		{"bash", []string{"--norc", "--noprofile", "-c"}, "$?"},
		{"fish", []string{"--no-config", "-c"}, "$status"},
	} {
		t.Run(sh.name, func(t *testing.T) {
			path, err := exec.LookPath(sh.name)
			if err != nil {
				t.Skip(sh.name, "not installed")
			}
			tmp := t.TempDir()
			target := filepath.Join(tmp, "target dir") // a space, to catch missing quotes
			if err := os.Mkdir(target, 0o750); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(tmp, "bin")
			if err := os.Mkdir(bin, 0o750); err != nil {
				t.Fatal(err)
			}
			fake := `#!/bin/sh
[ "$1" = --cwd-file ] || exit 9
case "$3" in
  jump) printf %s "$TARGET" > "$2" ;;
  missing) rm -- "$2" ;;
  failed) exit 7 ;;
esac
`
			if err := os.WriteFile(filepath.Join(bin, "fndr"), []byte(fake), 0o700); err != nil { //nolint:gosec // test helper must be executable
				t.Fatal(err)
			}
			mktemp := `#!/bin/sh
if [ "$MODE" = no-temp ]; then
  echo 'mktemp: unavailable' >&2
  exit 1
fi
exec /usr/bin/mktemp "$@"
`
			if err := os.WriteFile(filepath.Join(bin, "mktemp"), []byte(mktemp), 0o700); err != nil { //nolint:gosec // test helper must be executable
				t.Fatal(err)
			}
			script, err := Init(sh.name)
			if err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				mode, wantDir, wantCode string
			}{
				{"jump", target, "0"},
				{"stay", tmp, "0"},
				{"missing", tmp, "0"},
				{"failed", tmp, "7"},
				{"no-temp", tmp, "9"},
			} {
				t.Run(tc.mode, func(t *testing.T) {
					call := script + "\nfndr " + tc.mode + "\nprintf '%s\\n' " + sh.code + "\npwd\n"
					cmd := exec.Command(path, append(sh.args, call)...) //nolint:gosec // the test's own shells
					cmd.Dir = tmp
					cmd.Env = append(os.Environ(), "PATH="+bin+":/usr/bin:/bin", "TARGET="+target, "MODE="+tc.mode, "TMPDIR="+t.TempDir())
					var stderr bytes.Buffer
					cmd.Stderr = &stderr
					out, err := cmd.Output()
					if err != nil {
						t.Fatalf("%s: %v\n%s%s", sh.name, err, out, stderr.String())
					}
					wantErr := ""
					if tc.mode == "no-temp" {
						wantErr = "mktemp: unavailable\n"
					}
					if stderr.String() != wantErr {
						t.Errorf("unexpected stderr: %s", stderr.String())
					}
					code, dir, found := strings.Cut(strings.TrimSuffix(string(out), "\n"), "\n")
					got, _ := filepath.EvalSymlinks(dir)
					want, _ := filepath.EvalSymlinks(tc.wantDir)
					if !found || code != tc.wantCode || got != want {
						t.Errorf("fndr output %q, want status %s and directory %q", out, tc.wantCode, want)
					}
				})
			}
		})
	}
}
