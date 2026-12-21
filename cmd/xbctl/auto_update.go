package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/mod/semver"
)

const (
	updateUnit = "xbctl-auto-update"
	timerPath  = "/etc/systemd/system/" + updateUnit + ".timer"
	workerPath = "/etc/systemd/system/" + updateUnit + ".service"
	latestURL  = "https://api.github.com/repos/Hei-XiaoHu/Xboard-Node/releases/latest"
)

func updateLock() (*os.File, error) {
	f, err := os.OpenFile("/run/xbctl-update.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("cannot lock updater: %w", err)
	}
	return f, nil
}

func runAutoUpdate(args []string) error {
	if len(args) == 0 {
		return errors.New("expected auto-update enable|disable|status|run")
	}
	if args[0] == "status" {
		return runCommand("systemctl", "show", updateUnit+".timer", "-p", "UnitFileState,ActiveState,NextElapseUSecRealtime,LastTriggerUSec")
	}
	if err := ensureRoot("auto-update"); err != nil {
		return err
	}
	switch args[0] {
	case "disable":
		return disableAutoUpdate()
	case "run":
		return runCommand("systemctl", "start", updateUnit+".service")
	case "enable", "apply":
	default:
		return fmt.Errorf("unknown auto-update command %q", args[0])
	}
	fs := flag.NewFlagSet("auto-update", flag.ContinueOnError)
	bin := fs.String("binary", defaultBinaryPath, "installed xboard-node path")
	units := fs.String("services", serviceName, "comma-separated systemd services")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 || !validTargets(*bin, *units) {
		return errors.New("expected an absolute xboard-node path and comma-separated .service names")
	}
	for _, path := range []string{*bin, defaultCLIPath} {
		if err := trustedBinary(path); err != nil {
			return err
		}
	}
	if args[0] == "enable" {
		return enableAutoUpdate(*bin, *units)
	}
	lock, err := updateLock()
	if err != nil {
		return err
	}
	defer lock.Close()
	return applyLatest(*bin, strings.Split(*units, ","))
}

func validTargets(bin, units string) bool {
	if filepath.Clean(bin) != bin || !regexp.MustCompile(`^/([a-zA-Z0-9._-]+/)*xboard-node$`).MatchString(bin) {
		return false
	}
	valid := regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_@.-]*\.service$`)
	seen := map[string]bool{updateUnit + ".service": true}
	for _, unit := range strings.Split(units, ",") {
		if !valid.MatchString(unit) || seen[unit] {
			return false
		}
		seen[unit] = true
	}
	return true
}

// The timer runs as root, even when the node itself runs as a dynamic user.
func trustedBinary(path string) error {
	for p := path; ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode()&0022 != 0 ||
			(p == path && !info.Mode().IsRegular()) || (p != path && !info.IsDir()) {
			return fmt.Errorf("unsafe updater path: %s", p)
		}
		if p == "/" {
			return nil
		}
	}
}

func enableAutoUpdate(bin, units string) error {
	worker := fmt.Sprintf(`[Unit]
Description=Update Xboard-Node from Hei-XiaoHu/Xboard-Node
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
ExecStart=%s auto-update apply --binary %s --services %s
TimeoutStartSec=15min
`, defaultCLIPath, bin, units)
	const timer = `[Unit]
Description=Check Xboard-Node stable releases

[Timer]
OnCalendar=*-*-* 00/6:00:00
RandomizedDelaySec=30min
Persistent=true

[Install]
WantedBy=timers.target
`
	if err := os.WriteFile(workerPath, []byte(worker), 0644); err != nil {
		return err
	}
	if err := os.WriteFile(timerPath, []byte(timer), 0644); err != nil {
		return err
	}
	if err := runCommand("systemctl", "daemon-reload"); err != nil {
		return err
	}
	return runCommand("systemctl", "enable", "--now", updateUnit+".timer")
}

func disableAutoUpdate() error {
	if fileExists(timerPath) {
		if err := runCommand("systemctl", "disable", "--now", updateUnit+".timer"); err != nil {
			return err
		}
	}
	lock, err := updateLock()
	if err != nil {
		return err
	}
	defer lock.Close()
	for _, path := range []string{timerPath, workerPath} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return runCommand("systemctl", "daemon-reload")
}

type release struct {
	Tag        string `json:"tag_name"`
	Draft      bool
	Prerelease bool
	Assets     []struct{ Name, Digest string }
}

var hxTag = regexp.MustCompile(`^v([0-9]+\.[0-9]+)(\.[0-9]+)?-hx\.([1-9][0-9]*)$`)

func normalizedTag(tag string) (string, error) {
	m := hxTag.FindStringSubmatch(tag)
	if m == nil {
		return "", fmt.Errorf("not a stable fork version: %q", tag)
	}
	if m[2] == "" {
		m[2] = ".0"
	}
	v := "v" + m[1] + m[2] + "-hx." + m[3]
	if !semver.IsValid(v) {
		return "", fmt.Errorf("invalid release tag: %q", tag)
	}
	return v, nil
}

func binaryVersion(path, name string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "-v").Output()
	if err != nil {
		return "", fmt.Errorf("%s -v: %w", path, err)
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 || fields[0] != name {
		return "", fmt.Errorf("invalid version output: %s", path)
	}
	return fields[1], nil
}

func applyLatest(bin string, units []string) error {
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Get(latestURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub latest: %s", resp.Status)
	}
	var rel release
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&rel); err != nil {
		return err
	}
	var files []replacement
	for _, path := range []string{bin, defaultCLIPath} {
		tag, err := binaryVersion(path, filepath.Base(path))
		if err != nil {
			return err
		}
		needed, err := rel.needsUpdate(tag)
		if err != nil {
			return err
		}
		if needed {
			files = append(files, replacement{path: path})
		}
	}
	if len(files) == 0 {
		fmt.Println("Already up to date:", rel.Tag)
		return nil
	}
	for i := range files {
		f := &files[i]
		dir, err := os.MkdirTemp(filepath.Dir(f.path), ".xbctl-update-")
		if err != nil {
			return err
		}
		defer func() {
			if !fileExists(f.backup) {
				os.RemoveAll(dir)
			}
		}()
		f.staged, f.backup = filepath.Join(dir, "new"), filepath.Join(dir, "old")
		name := filepath.Base(f.path)
		asset := name + "-linux-" + runtime.GOARCH
		var digest string
		for _, a := range rel.Assets {
			if a.Name == asset {
				digest = a.Digest
			}
		}
		if digest == "" {
			return fmt.Errorf("missing GitHub digest for %s", asset)
		}
		if err := downloadFile(resolveDownloadURL(asset, rel.Tag), f.staged); err != nil {
			return err
		}
		if err := verifyAsset(f.staged, digest, name, rel.Tag); err != nil {
			return err
		}
	}
	var active []string
	if files[0].path == bin {
		active, err = runningUnits(units, bin)
		if err != nil {
			return err
		}
	}
	checkHTTP := bin == defaultBinaryPath && slices.Contains(active, serviceName) && instanceAwareHealth() == "ok"
	err = installUpdate(files, func() error { return restartAndCheck(active, bin, checkHTTP) })
	if err != nil {
		return err
	}
	if bin == defaultBinaryPath {
		if root, err := loadWritableRootConfig(defaultConfigPath); err == nil {
			instances, _ := root.NormalizeInstances()
			if err := writeInstallMetaVersioned(defaultMetaPath, root, rel.Tag, latestInstanceID(instances)); err != nil {
				fmt.Fprintln(os.Stderr, "warning: update install metadata:", err)
			}
		}
	}
	fmt.Println("Updated to", rel.Tag)
	return nil
}

func (rel release) needsUpdate(installed string) (bool, error) {
	if rel.Draft || rel.Prerelease {
		return false, errors.New("refusing non-stable release")
	}
	target, err := normalizedTag(rel.Tag)
	if err != nil {
		return false, err
	}
	current, err := normalizedTag(installed)
	if err != nil {
		return false, err
	}
	if semver.Compare(current, target) > 0 {
		return false, fmt.Errorf("refusing downgrade from %s to %s", installed, rel.Tag)
	}
	return semver.Compare(current, target) < 0, nil
}

func verifyAsset(path, digest, name, tag string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		return err
	}
	if fmt.Sprintf("sha256:%x", h.Sum(nil)) != digest {
		return fmt.Errorf("%s: SHA-256 mismatch", name)
	}
	if err := os.Chmod(path, 0755); err != nil {
		return err
	}
	got, err := binaryVersion(path, name)
	if err != nil {
		return err
	}
	if got != tag {
		return fmt.Errorf("%s: expected %s, got %s", name, tag, got)
	}
	return nil
}

type replacement struct{ path, staged, backup string }

func mainPID(unit string) (string, error) {
	out, err := exec.Command("systemctl", "show", unit, "-p", "MainPID", "--value").Output()
	if err != nil {
		return "", err
	}
	pid := strings.TrimSpace(string(out))
	if pid == "" || pid == "0" {
		return "", fmt.Errorf("%s has no main process", unit)
	}
	return pid, nil
}

func servicePID(unit, bin string) (string, error) {
	pid, err := mainPID(unit)
	if err != nil {
		return "", err
	}
	process, err := os.Stat("/proc/" + pid + "/exe")
	if err != nil {
		return "", fmt.Errorf("%s: %w", unit, err)
	}
	binary, err := os.Stat(bin)
	if err != nil {
		return "", err
	}
	if !os.SameFile(process, binary) {
		return "", fmt.Errorf("%s is not running %s", unit, bin)
	}
	return pid, nil
}

func runningUnits(units []string, bin string) ([]string, error) {
	var active []string
	for _, unit := range units {
		out, err := exec.Command("systemctl", "show", unit, "-p", "LoadState,ActiveState").Output()
		if err != nil {
			return nil, err
		}
		state := strings.Fields(string(out))
		if !slices.Contains(state, "LoadState=loaded") {
			return nil, fmt.Errorf("%s not loaded", unit)
		}
		if slices.Contains(state, "ActiveState=inactive") {
			continue
		}
		if !slices.Contains(state, "ActiveState=active") {
			return nil, fmt.Errorf("%s not in stable state: %s", unit, out)
		}
		if _, err := servicePID(unit, bin); err != nil {
			return nil, err
		}
		active = append(active, unit)
	}
	return active, nil
}

func restartAndCheck(units []string, bin string, checkHTTP bool) error {
	if len(units) == 0 {
		return nil
	}
	if err := runCommand("systemctl", append([]string{"restart"}, units...)...); err != nil {
		return err
	}
	pids := make(map[string]string)
	for _, unit := range units {
		// Type=simple announces the PID before execve. Verify the executable
		// only after the stability window, but catch PID changes throughout.
		pid, err := mainPID(unit)
		if err != nil {
			return err
		}
		pids[unit] = pid
	}
	time.Sleep(5 * time.Second)
	if checkHTTP {
		deadline := time.Now().Add(25 * time.Second)
		for instanceAwareHealth() != "ok" {
			if time.Now().After(deadline) {
				return errors.New("node health endpoint did not recover")
			}
			time.Sleep(time.Second)
		}
	}
	for _, unit := range units {
		if err := runCommand("systemctl", "is-active", "--quiet", unit); err != nil {
			return fmt.Errorf("%s is not active: %w", unit, err)
		}
		pid, err := servicePID(unit, bin)
		if err != nil {
			return err
		}
		if pid != pids[unit] {
			return fmt.Errorf("%s restarted during health check", unit)
		}
	}
	return nil
}

func installUpdate(files []replacement, restart func() error) error {
	for i, f := range files {
		if err := os.Link(f.path, f.backup); err != nil {
			for _, prev := range files[:i] {
				os.Remove(prev.backup)
			}
			return err
		}
	}
	restore := func(changed []replacement) error {
		var result error
		for _, f := range changed {
			result = errors.Join(result, os.Rename(f.backup, f.path))
		}
		return result
	}
	for i, f := range files {
		if err := os.Rename(f.staged, f.path); err != nil {
			for _, unused := range files[i:] {
				os.Remove(unused.backup)
			}
			return errors.Join(err, restore(files[:i]))
		}
	}
	if err := restart(); err != nil {
		if rollback := errors.Join(restore(files), restart()); rollback != nil {
			return fmt.Errorf("update failed: %w; rollback failed: %w", err, rollback)
		}
		return fmt.Errorf("update failed, rolled back: %w", err)
	}
	for _, f := range files {
		os.Remove(f.backup)
	}
	return nil
}
