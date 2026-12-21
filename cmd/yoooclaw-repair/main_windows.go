//go:build windows

package main

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"github.com/YoooClaw/cli/internal/autostart"
	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/daemon"
	"github.com/YoooClaw/cli/internal/diagnostics"
	"github.com/YoooClaw/cli/internal/fsutil"
	"github.com/YoooClaw/cli/internal/paths"
	"github.com/YoooClaw/cli/internal/taskrepair"
	"github.com/YoooClaw/cli/internal/wintask"
)

const repairVersion = "native-v2-20260923"

var errNoRepair = errors.New("Legacy task migration is unnecessary")

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--host" {
		os.Exit(host())
	}
	if len(os.Args) == 3 && os.Args[1] == "--repair-acl" {
		if err := wintask.GrantTask(os.Args[2]); err != nil {
			message("Permission repair incomplete:\n"+diagnostics.SafeError(err), 0x10)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) != 1 {
		message("Unsupported argument", 0x10)
		os.Exit(1)
	}
	report, err := repair()
	if errors.Is(err, errNoRepair) {
		message(err.Error()+"\nTask and permissions unchanged.\n\nInspection report:\n"+report, 0x40)
		return
	}
	if err != nil {
		message("Repair incomplete:\n"+diagnostics.SafeError(err)+"\n\nSend logs from this directory for diagnosis:\n"+report+"\nAvoid repeated runs or deleting data.", 0x10)
		os.Exit(1)
	}
	message("Repair complete. System task started and Relay connected. Verified again after 60 seconds.\n\nLogoff and login have not been tested. You can close this window.\nReport and backup:\n"+report, 0x40)
}

// This same GUI-subsystem binary is the persistent, no-console task launcher.
// It runs ONLY the CLI next to it, as the normal task user, never elevated.
func host() int {
	if windows.GetCurrentProcessToken().IsElevated() {
		return 1
	}
	sid, err := wintask.CurrentSID()
	if err != nil {
		return 1
	}
	profile, err := wintask.ProfileFor(sid)
	if err != nil {
		return 1
	}
	bin := filepath.Join(profile, `AppData\Local\YoooClaw\bin`)
	self, err := os.Executable()
	if err != nil || !strings.EqualFold(self, filepath.Join(bin, "yoooclaw-repair-host.exe")) {
		return 1
	}
	cmd := exec.Command(filepath.Join(bin, "yoooclaw.exe"), "daemon", "run-service", "--root", filepath.Join(profile, ".yoooclaw"), "--format", "json")
	cmd.Dir = filepath.Join(profile, ".yoooclaw")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	if err = cmd.Run(); err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			return e.ExitCode()
		}
		return 1
	}
	return 0
}

func repair() (report string, err error) {
	if windows.GetCurrentProcessToken().IsElevated() {
		return "", fmt.Errorf("Launch normally as the current user. The tool will request elevation when needed")
	}
	if os.Getenv("YOOOCLAW_HOME") != "" {
		return "", fmt.Errorf("Custom data directory detected. This tool handles default installations only")
	}
	sid, err := wintask.CurrentSID()
	if err != nil {
		return "", err
	}
	profile, err := wintask.ProfileFor(sid)
	if err != nil {
		return "", err
	}
	root := filepath.Join(profile, ".yoooclaw")
	bin := filepath.Join(profile, `AppData\Local\YoooClaw\bin`)
	exe := filepath.Join(bin, "yoooclaw.exe")
	if info, e := os.Stat(exe); e != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("Native CLI not found: %s", exe)
	}
	if !strings.EqualFold(paths.RootDir(), root) {
		return "", fmt.Errorf("Actual data directory does not match user identity")
	}
	if active := paths.ReadActiveProfile(); active != "" && active != "default" {
		return "", fmt.Errorf("Current profile is not default. Verify manually")
	}
	p := paths.ForRoot(root, "default")
	cfg, err := config.Load(p)
	if err != nil {
		return "", fmt.Errorf("Cannot read configuration; initialization skipped: %w", err)
	}
	if cfg.Ingress.Mode != "standalone" || !cfg.Relay.Enabled {
		return "", fmt.Errorf("Expected standalone + Relay configuration. Owner and environment unchanged")
	}
	documents, e := windows.KnownFolderPath(windows.FOLDERID_Documents, 0)
	if e != nil {
		return "", e
	}
	report, err = os.MkdirTemp(documents, "YoooClaw-Repair-")
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(filepath.Join(report, "repair.log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return report, err
	}
	defer f.Close()
	l := log.New(f, "", log.LstdFlags)
	defer func() {
		if err != nil {
			if errors.Is(err, errNoRepair) {
				l.Printf("NO_CHANGE: %s", err)
			} else {
				l.Printf("FAILED: %s", diagnostics.SafeError(err))
			}
		}
	}()
	l.Printf("Build=%s Target SID=%s CLI=%s task=%s; no keys or full config logged", repairVersion, sid, exe, taskrepair.TaskPath)
	s, err := wintask.Open(l.Printf)
	if err != nil {
		if taskrepair.MissingTask(err) {
			l.Print("NO_CHANGE: no legacy task/folder exists; no repair needed for this migration case")
			return report, fmt.Errorf("%w: no legacy YoooClaw task found. Connection status is unverified", errNoRepair)
		}
		return report, err
	}
	defer s.Close()
	if daemon.State(p).Running {
		code, body, e := daemon.NewClient(p).WithTimeout(3*time.Second).Request("GET", "/daemon/status", nil)
		m, _ := body.(map[string]any)
		relay, _ := m["relay"].(map[string]any)
		running, re := s.Running()
		enabled, ee := s.Enabled()
		if e == nil && re == nil && ee == nil && running && enabled && code == 200 && m["ingressMode"] == "standalone" && relay["mode"] == "relay" && relay["connected"] == true {
			l.Print("NO_CHANGE: task running and enabled, standalone daemon and Relay online; task migration/ACL not modified")
			return report, fmt.Errorf("%w: task running, daemon and Relay online. Logoff/login untested", errNoRepair)
		}
		return report, fmt.Errorf("Daemon running, but task and Relay health unconfirmed. Investigate without interrupting the process")
	}
	raw, err := s.XML()
	if err != nil {
		return report, err
	}
	if err = taskrepair.Validate(raw, sid, profile, wintask.ResolveSID); err != nil {
		return report, err
	}
	running, err := s.Running()
	if err != nil {
		return report, err
	}
	if running {
		return report, fmt.Errorf("Existing task is running. Stopped to avoid service interruption")
	}
	before, err := s.SD()
	if err != nil {
		return report, fmt.Errorf("Cannot back up task security descriptor. Modification stopped: %w", err)
	}
	for name, value := range map[string]string{"task-before.xml": strings.Replace(raw, `encoding="UTF-16"`, `encoding="UTF-8"`, 1), "task-before.sddl": before} {
		if err = os.WriteFile(filepath.Join(report, name), []byte(value), 0600); err != nil {
			return report, err
		}
	}
	statePath := autostart.StatePath(root)
	if data, e := os.ReadFile(statePath); e == nil {
		if err = os.WriteFile(filepath.Join(report, "autostart-before.json"), data, 0600); err != nil {
			return report, err
		}
	} else if !os.IsNotExist(e) {
		return report, e
	}
	if message("Repair the current user's legacy YoooClaw logon task and restore connectivity?\n\nOnly this task is updated. Administrator authorization may be requested once. Task folder permissions, data, and keys are preserved. A native hidden launcher will remain in the CLI install directory.\n\nAllow 1–2 minutes to finish.", 0x24) != 6 {
		return report, fmt.Errorf("User cancelled. Task unchanged")
	}
	self, err := os.Executable()
	if err != nil {
		return report, err
	}
	hostPath := filepath.Join(bin, "yoooclaw-repair-host.exe")
	data, err := os.ReadFile(self)
	if err != nil {
		return report, err
	}
	if old, e := os.ReadFile(hostPath); e == nil && !bytes.Equal(old, data) {
		if err = os.WriteFile(filepath.Join(report, "repair-host-before.exe"), old, 0600); err != nil {
			return report, err
		}
	} else if e != nil && !os.IsNotExist(e) {
		return report, e
	}
	if err = fsutil.WriteAtomic(hostPath, data, 0755); err != nil {
		return report, err
	}
	newXML := taskrepair.XML(sid, root, hostPath)
	register := func() error {
		return wintask.Call(s.Folder(), "RegisterTask", "yoooclaw-daemon", newXML, 4|16, sid, nil, 3, nil)
	}
	err = register()
	if err != nil {
		l.Printf("Normal registration failed: %s", diagnostics.SafeError(err))
		// Never elevate for arbitrary errors or tool/organization policy blocks.
		if !taskrepair.AccessDenied(err) {
			return report, fmt.Errorf("Task update failed without elevation: %w", err)
		}
		if err = elevate(self, sid); err != nil {
			return report, err
		}
		l.Print("User approved task-only DACL repair; folder permissions unchanged")
		if err = s.Refresh(); err != nil {
			return report, err
		}
		if after, e := s.SD(); e == nil {
			_ = os.WriteFile(filepath.Join(report, "task-after.sddl"), []byte(after), 0600)
		}
		if err = register(); err != nil {
			return report, fmt.Errorf("Task update still failed after authorization; check directory permissions or policy: %w", err)
		}
	}
	if err = s.Refresh(); err != nil {
		return report, err
	}
	actual, err := s.XML()
	if err != nil {
		return report, err
	}
	if err = taskrepair.Validate(actual, sid, profile, wintask.ResolveSID); err != nil {
		return report, err
	}
	if !strings.Contains(actual, hostPath) {
		return report, fmt.Errorf("Task action does not point to the new launcher")
	}
	if err = fsutil.WriteJSON(statePath, autostart.State{Version: 1, Desired: "enabled", Manager: "task-scheduler", Unit: taskrepair.TaskPath, Executable: exe}, 0600); err != nil {
		return report, err
	}
	if err = wintask.Call(s.Task(), "Run", nil); err != nil {
		return report, fmt.Errorf("Task updated, but startup failed: %w", err)
	}
	l.Print("Task updated and Run accepted; not yet claiming connected")
	client := daemon.NewClient(p).WithTimeout(3 * time.Second)
	check := func() (int, error) {
		running, e := s.Running()
		if e != nil {
			return 0, e
		}
		enabled, e := s.Enabled()
		if e != nil {
			return 0, e
		}
		state := daemon.State(p)
		if !running || !enabled || !state.Running || state.Lock == nil {
			return 0, fmt.Errorf("Task or daemon has not started")
		}
		code, body, e := client.Request("GET", "/daemon/status", nil)
		if e != nil {
			return 0, e
		}
		m, _ := body.(map[string]any)
		relay, _ := m["relay"].(map[string]any)
		if code != 200 || m["ingressMode"] != "standalone" || relay["mode"] != "relay" || relay["connected"] != true {
			return 0, fmt.Errorf("Standalone daemon and Relay connection unconfirmed")
		}
		return state.Lock.PID, nil
	}
	deadline := time.Now().Add(60 * time.Second)
	var pid int
	for {
		pid, err = check()
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			return report, fmt.Errorf("Task repaired but connection verification failed: %w", err)
		}
		time.Sleep(2 * time.Second)
	}
	l.Printf("First verification: PID=%d task running + enabled, Relay connected", pid)
	time.Sleep(60 * time.Second)
	second, e := check()
	if e != nil {
		return report, e
	}
	if second != pid {
		return report, fmt.Errorf("Daemon PID changed during observation. Investigate further")
	}
	l.Printf("SUCCESS: same PID=%d after 60s. Logoff/logon not tested. Old task XML and ACL backed up; historical ACL origin not proven.", pid)
	return report, nil
}
