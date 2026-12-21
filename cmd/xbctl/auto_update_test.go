package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSimpleServiceStartsBeforeExec(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("TEST_PID", fmt.Sprint(os.Getpid()))
	bin := filepath.Join(dir, "xboard-node")
	t.Setenv("TEST_BIN", bin)
	const systemctl = `#!/bin/sh
case "$1" in
  show) echo "$TEST_PID" ;;
  is-active) /bin/ln -sf "/proc/$TEST_PID/exe" "$TEST_BIN" ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(systemctl), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, nil, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := servicePID(serviceName, bin); err == nil {
		t.Fatal("expected a transient executable mismatch")
	}
	if err := restartAndCheck([]string{serviceName}, bin, false); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_PID", "0")
	if _, err := mainPID(serviceName); err == nil {
		t.Fatal("accepted missing process")
	}
}

func TestStableUpdatePolicy(t *testing.T) {
	for _, tt := range []struct {
		current string
		release release
		want    bool
		reject  bool
	}{
		{"v1.13-hx.9", release{Tag: "v1.13-hx.10"}, true, false},
		{"v1.13-hx.10", release{Tag: "v1.14-hx.1"}, true, false},
		{"v1.13-hx.10", release{Tag: "v1.13.1-hx.1"}, true, false},
		{"v1.13-hx.9", release{Tag: "v1.13-hx.9"}, false, false},
		{"v1.13-hx.10", release{Tag: "v1.13-hx.9"}, false, true},
		{"dev", release{Tag: "v1.13-hx.10"}, false, true},
		{"v1.13-hx.9", release{Tag: "dev"}, false, true},
		{"v1.13-hx.9", release{Tag: "v1.14"}, false, true},
		{"v1.13-hx.9", release{Tag: "v1.14-hx.1-rc.1"}, false, true},
		{"v1.13-hx.9", release{Tag: "v1.14-hx.1", Draft: true}, false, true},
		{"v1.13-hx.9", release{Tag: "v1.14-hx.1", Prerelease: true}, false, true},
	} {
		got, err := tt.release.needsUpdate(tt.current)
		if got != tt.want || (err != nil) != tt.reject {
			t.Errorf("%s -> %s: got %t, %v", tt.current, tt.release.Tag, got, err)
		}
	}
}

func TestAutoUpdateTargets(t *testing.T) {
	if !validTargets("/opt/custom/xboard-node", "node.service,node@two.service") {
		t.Fatal("custom install rejected")
	}
	for _, path := range []string{"xboard-node", "/tmp/../xboard-node", "/opt/%n/xboard-node", "/bin/sh"} {
		if validTargets(path, serviceName) {
			t.Errorf("accepted %q", path)
		}
	}
	for _, unit := range []string{"", "-bad.service", "x.service\nExecStart=/bin/sh", "x.service,x.service", updateUnit + ".service"} {
		if validTargets(defaultBinaryPath, unit) {
			t.Errorf("accepted %q", unit)
		}
	}
}

func TestVerifyAssetBeforeExecuting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "download")
	script := []byte("#!/bin/sh\necho 'xbctl v1.13-hx.9 (built today)'\n")
	if err := os.WriteFile(path, script, 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyAsset(path, "sha256:bad", "xbctl", "v1.13-hx.9"); err == nil {
		t.Fatal("accepted invalid checksum")
	}
	if info, err := os.Stat(path); err != nil || info.Mode()&0111 != 0 {
		t.Fatal("unverified file made executable")
	}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(script))
	if err := verifyAsset(path, digest, "xbctl", "v1.13-hx.9"); err != nil {
		t.Fatal(err)
	}
	if err := verifyAsset(path, digest, "xbctl", "v1.13-hx.10"); err == nil {
		t.Fatal("accepted wrong release")
	}
}

func TestUpdateTransaction(t *testing.T) {
	for _, scenario := range []string{"success", "second rename fails", "health check fails", "rollback restart fails"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			var files []replacement
			for _, name := range []string{"xboard-node", "xbctl"} {
				path := filepath.Join(dir, name)
				files = append(files, replacement{path, path + ".new", path + ".old"})
				if err := os.WriteFile(path, []byte("old"), 0755); err != nil {
					t.Fatal(err)
				}
				if name != "xbctl" || scenario != "second rename fails" {
					if err := os.WriteFile(path+".new", []byte("new"), 0755); err != nil {
						t.Fatal(err)
					}
				}
			}
			check := func(want string) {
				t.Helper()
				for _, f := range files {
					got, err := os.ReadFile(f.path)
					if err != nil || string(got) != want {
						t.Fatalf("%s: expected %s, got %s (%v)", f.path, want, got, err)
					}
				}
			}
			calls := 0
			err := installUpdate(files, func() error {
				calls++
				if calls == 1 {
					check("new")
				} else {
					check("old")
				}
				if scenario == "rollback restart fails" || scenario == "health check fails" && calls == 1 {
					return errors.New("unhealthy")
				}
				return nil
			})
			if scenario == "success" {
				if err != nil || calls != 1 {
					t.Fatalf("calls=%d err=%v", calls, err)
				}
				check("new")
				return
			}
			check("old")
			if err == nil || scenario == "second rename fails" && calls != 0 || scenario != "second rename fails" && calls != 2 {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
			if strings.Contains(err.Error(), "rollback failed") != (scenario == "rollback restart fails") {
				t.Fatal(err)
			}
		})
	}
}
