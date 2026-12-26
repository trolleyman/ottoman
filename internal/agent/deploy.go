package agent

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/pkg/errors"
	"github.com/trolleyman/ottoman/internal/common"
)

// InstallPaths returns the installation paths for the current platform
func InstallPaths() (binPath, configDir string) {
	switch runtime.GOOS {
	case "windows":
		localAppData := os.Getenv("LOCALAPPDATA")
		if localAppData == "" {
			localAppData = filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local")
		}
		binPath = filepath.Join(localAppData, "ottoman", "ottoman.exe")
		configDir = filepath.Join(os.Getenv("APPDATA"), "ottoman")
	default: // linux, darwin
		home := os.Getenv("HOME")
		binPath = filepath.Join(home, ".local", "bin", "ottoman")
		configDir = filepath.Join(home, ".config", "ottoman")
	}
	return
}

// Install registers the ottoman agent as a service for autostart.
// This is called after the binary has been deployed to the target location.
func Install() error {
	return InstallService()
}

const linuxSystemdService = `[Unit]
Description=Ottoman Display Control Agent
After=graphical-session.target
BindsTo=graphical-session.target

[Service]
Type=simple
ExecStart=%s agent run
Restart=always
RestartSec=5

[Install]
WantedBy=graphical-session.target
`

// linuxSessionPrepService runs `agent prepare-session` before GNOME Shell
// starts (graphical-session-pre.target is ordered before the shell), so the
// session's display server comes up in the layout the login screen chose.
const linuxSessionPrepService = `[Unit]
Description=Ottoman: start the session in the login screen's display layout
Before=graphical-session-pre.target

[Service]
Type=oneshot
ExecStart=%s agent prepare-session
TimeoutStartSec=10

[Install]
WantedBy=graphical-session-pre.target
`

// InstallService installs the appropriate service for the current platform
func InstallService() error {
	switch runtime.GOOS {
	case "linux":
		return installLinuxService()
	case "windows":
		return installWindowsService()
	default:
		return errors.Errorf("unsupported platform: %s", runtime.GOOS)
	}
}

// installLinuxService installs a systemd user service
func installLinuxService() error {
	home := os.Getenv("HOME")

	if home == "" {
		return errors.New("HOME environment variable must be set")
	}

	// Get current binary path
	binPath, err := os.Executable()
	if err != nil {
		return errors.Wrap(err, "failed to get executable path")
	}
	binPath, err = filepath.EvalSymlinks(binPath)
	if err != nil {
		return errors.Wrap(err, "failed to resolve executable path")
	}

	// User-level systemd service
	serviceDir := filepath.Join(home, ".config/systemd/user")
	if err := os.MkdirAll(serviceDir, 0755); err != nil {
		return errors.Wrap(err, "failed to create systemd user directory")
	}

	serviceContent := fmt.Sprintf(linuxSystemdService, binPath)
	servicePath := filepath.Join(serviceDir, "ottoman-agent.service")

	if err := os.WriteFile(servicePath, []byte(serviceContent), 0644); err != nil {
		return errors.Wrap(err, "failed to write service file")
	}

	prepPath := filepath.Join(serviceDir, "ottoman-session-prep.service")
	if err := os.WriteFile(prepPath, []byte(fmt.Sprintf(linuxSessionPrepService, binPath)), 0644); err != nil {
		return errors.Wrap(err, "failed to write session prep service file")
	}

	// Reload and enable
	if err := common.RunCmd("systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}

	if err := common.RunCmd("systemctl", "--user", "enable", "ottoman-session-prep"); err != nil {
		return err
	}

	if err := common.RunCmd("systemctl", "--user", "enable", "ottoman-agent"); err != nil {
		return err
	}

	// Enable lingering so user services start on boot
	if err := common.RunCmd("loginctl", "enable-linger"); err != nil {
		log.Printf("Warning: failed to enable linger: %v", err)
	}

	// Restart the service
	if err := common.RunCmd("systemctl", "--user", "restart", "ottoman-agent"); err != nil {
		return err
	}

	// Print status
	common.RunCmdSilent("systemctl", "--user", "status", "ottoman-agent")

	log.Println("Service installed successfully!")
	log.Println()
	log.Println("Commands:")
	log.Println("  Stop:    systemctl --user stop ottoman-agent")
	log.Println("  Status:  systemctl --user status ottoman-agent")
	log.Println("  Logs:    journalctl --user -u ottoman-agent -f")

	// Install the GNOME Quick Settings extension (embedded in the binary, so
	// this works even when installing without the repo checkout present).
	if err := installGnomeExtension(); err != nil {
		log.Printf("Warning: failed to install GNOME extension: %v", err)
	}

	setUpLinuxHost()

	return refreshInstalledGreeter()
}

const taskXmlTemplate = `<?xml version="1.0"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Author>Ottoman</Author>
    <Description>%s</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>%s</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>false</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <IdleSettings>
      <StopOnIdleEnd>true</StopOnIdleEnd>
      <RestartOnIdle>false</RestartOnIdle>
    </IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>true</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <WakeToRun>false</WakeToRun>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>7</Priority>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>%s</Command>
      <Arguments>%s</Arguments>
    </Exec>
  </Actions>
</Task>`

const autohotkeyScript = `#Requires AutoHotkey v2.0
#SingleInstance Force

; Define the function once
ApplyLayout(num) {
    Run(A_ScriptDir "\ottoman.exe agent layout apply " num, , "Hide")
}

; Call the function for each hotkey
#^1::ApplyLayout(1)
#^2::ApplyLayout(2)
#^3::ApplyLayout(3)
#^4::ApplyLayout(4)
#^5::ApplyLayout(5)
#^6::ApplyLayout(6)
#^7::ApplyLayout(7)
#^8::ApplyLayout(8)
#^9::ApplyLayout(9)
`

const windowsAHKStartupVbs = `Set WshShell = CreateObject("WScript.Shell")
WshShell.Run """%s""", 1, False
`

const windowsAgentVbs = `Set WshShell = CreateObject("WScript.Shell")
WshShell.Run """%s"" agent run", 0, True
`

// installWindowsService creates a startup shortcut/script for Windows
func installWindowsService() error {
	// Get current binary path
	binPath, err := os.Executable()
	if err != nil {
		return errors.Wrap(err, "failed to get executable path")
	}
	binPath, err = filepath.EvalSymlinks(binPath)
	if err != nil {
		return errors.Wrap(err, "failed to resolve executable path")
	}

	// Get startup folder
	appData := os.Getenv("APPDATA")
	configDir := filepath.Join(appData, "ottoman")
	startupDir := filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup")

	// Ensure config directory exists
	if err := os.MkdirAll(configDir, 0755); err != nil {
		return errors.Wrap(err, "failed to create config directory")
	}

	// Clean up previous installations (ignore errors)
	common.RunCmdSilent("schtasks", "/End", "/TN", "OttomanHotkeys")
	common.RunCmdSilent("schtasks", "/Delete", "/TN", "OttomanHotkeys", "/F")

	// Create VBS launcher for Agent (to hide window)
	agentVbsPath := filepath.Join(configDir, "ottoman-agent.vbs")
	agentVbsContent := fmt.Sprintf(windowsAgentVbs, binPath)
	if err := os.WriteFile(agentVbsPath, []byte(agentVbsContent), 0644); err != nil {
		return errors.Wrap(err, "failed to write agent startup script")
	}

	// --- Install Scheduled Task (Main Agent) ---

	currentUser, err := user.Current()
	if err != nil {
		return errors.Wrap(err, "failed to get current user")
	}

	// Create XML definition
	xmlContent := fmt.Sprintf(taskXmlTemplate, "Ottoman Display Control Agent", currentUser.Username, "wscript.exe", fmt.Sprintf(`//nologo "%s"`, agentVbsPath))
	// Task Scheduler normalizes imported XML. Compare its effective settings.
	const checkTask = `$t = Get-ScheduledTask -TaskName OttomanAgent -ErrorAction SilentlyContinue
$account = $t.Principal.UserId
if ($account -and $account -notlike 'S-1-*') {
    $account = ([System.Security.Principal.NTAccount]$account).Translate([System.Security.Principal.SecurityIdentifier]).Value
}
if ($t -and $t.Settings.Enabled -and $t.Settings.Hidden -and $t.Actions.Count -eq 1 -and
    $t.Actions[0].Execute -eq 'wscript.exe' -and $t.Actions[0].Arguments -eq $env:OTTOMAN_TASK_ARGS -and
    $account -eq $env:OTTOMAN_TASK_SID -and
    $t.Principal.RunLevel -eq 'Limited' -and $t.Principal.LogonType -eq 'Interactive' -and
    $t.Triggers.Count -eq 1 -and $t.Triggers[0].Enabled -and
    $t.Triggers[0].CimClass.CimClassName -eq 'MSFT_TaskLogonTrigger') { exit 0 }
exit 1`
	check := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", checkTask)
	check.Env = append(os.Environ(), "OTTOMAN_TASK_SID="+currentUser.Uid,
		"OTTOMAN_TASK_ARGS="+fmt.Sprintf(`//nologo "%s"`, agentVbsPath))
	if check.Run() == nil {
		log.Println("Reusing existing OttomanAgent login task.")
	} else {
		xmlPath := filepath.Join(configDir, "ottoman_task.xml")
		if err := os.WriteFile(xmlPath, []byte(xmlContent), 0644); err != nil {
			return err
		}
		defer os.Remove(xmlPath)
		if err := runSchtasks("/Create", "/TN", "OttomanAgent", "/XML", xmlPath, "/F"); err != nil {
			return err
		}
		log.Println("Task Scheduler task installed successfully!")
	}

	log.Println()
	log.Println("The agent will start automatically at login (hidden).")
	log.Println("To start now, run: schtasks /Run /TN OttomanAgent")

	// --- Install AHK script ---

	// Write AHK script to binDir (where ottoman.exe is)
	binDir := filepath.Dir(binPath)
	ahkPath := filepath.Join(binDir, "ottoman.ahk")
	if err := os.WriteFile(ahkPath, []byte(autohotkeyScript), 0644); err != nil {
		return errors.Wrap(err, "failed to write AHK script")
	}

	// Create VBS launcher for AHK
	ahkVbsPath := filepath.Join(configDir, "ottoman-ahk.vbs")
	ahkVbsContent := fmt.Sprintf(windowsAHKStartupVbs, ahkPath)
	if err := os.WriteFile(ahkVbsPath, []byte(ahkVbsContent), 0644); err != nil {
		return errors.Wrap(err, "failed to write AHK startup script")
	}

	// Create Shortcut in Startup folder
	ahkShortcutPath := filepath.Join(startupDir, "Ottoman Hotkeys.lnk")
	if err := makeLink(ahkVbsPath, ahkShortcutPath); err != nil {
		return errors.Wrap(err, "failed to create AHK shortcut")
	}

	// Remove old AHK VBS shortcut if it exists (cleanup)
	oldAhkShortcutPath := filepath.Join(startupDir, "Ottoman Hotkeys.vbs")
	os.Remove(oldAhkShortcutPath)

	log.Println("AHK script installed as shortcut successfully!")
	log.Printf("  Script: %s\n", ahkPath)
	log.Printf("  Shortcut: %s\n", ahkShortcutPath)

	return nil
}

// UninstallService removes the installed service
func UninstallService() error {
	switch runtime.GOOS {
	case "linux":
		return uninstallLinuxService()
	case "windows":
		return uninstallWindowsService()
	default:
		return errors.Errorf("unsupported platform: %s", runtime.GOOS)
	}
}

func uninstallLinuxService() error {
	home := os.Getenv("HOME")

	// Stop and disable
	common.RunCmdSilent("systemctl", "--user", "stop", "ottoman-agent")
	common.RunCmdSilent("systemctl", "--user", "disable", "ottoman-agent")
	common.RunCmdSilent("systemctl", "--user", "disable", "ottoman-session-prep")

	// Remove service files
	servicePath := filepath.Join(home, ".config/systemd/user/ottoman-agent.service")
	os.Remove(servicePath)
	os.Remove(filepath.Join(home, ".config/systemd/user/ottoman-session-prep.service"))

	// Reload
	common.RunCmdSilent("systemctl", "--user", "daemon-reload")

	log.Println("Service uninstalled.")
	return nil
}

func uninstallWindowsService() error {
	appData := os.Getenv("APPDATA")
	startupDir := filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup")

	// Remove Scheduled Tasks
	runSchtasks("/Delete", "/TN", "OttomanAgent", "/F")
	// runSchtasks("/Delete", "/TN", "OttomanHotkeys", "/F") // No longer used

	// Remove AHK shortcut
	ahkShortcutPath := filepath.Join(startupDir, "Ottoman Hotkeys.lnk")
	os.Remove(ahkShortcutPath)

	// Remove old agent shortcut (cleanup)
	agentShortcutPath := filepath.Join(startupDir, "Ottoman Agent.vbs")
	os.Remove(agentShortcutPath)

	log.Println("Service uninstalled.")
	return nil
}

// runSchtasks runs schtasks and attempts elevation if access is denied
func runSchtasks(args ...string) error {
	name := "schtasks"
	log.Printf("Running: %s", common.FormatCmd(name, args...))

	var stdout, stderr bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		errStr := stderr.String()
		// Check for Access is denied
		if strings.Contains(errStr, "Access is denied") {
			log.Println("Access denied. Attempting to run with elevation...")
			return runElevated(name, args...)
		}
		log.Printf("  [stderr] %s", strings.TrimRight(errStr, "\n"))
		return errors.Wrapf(err, "failed to run %s", name)
	}
	if out := strings.TrimRight(stdout.String(), "\n"); out != "" {
		log.Printf("  [stdout] %s", out)
	}
	return nil
}

// runElevated runs a command with Administrator privileges using PowerShell
func runElevated(name string, args ...string) error {
	verb := "RunAs"
	exe, _ := exec.LookPath("powershell.exe")

	var psArgList []string
	for _, arg := range args {
		// Escape single quotes for PowerShell
		arg = strings.ReplaceAll(arg, "'", "''")
		// Wrap in single quotes
		psArgList = append(psArgList, fmt.Sprintf("'%s'", arg))
	}
	argsStr := strings.Join(psArgList, ", ")

	psCmd := fmt.Sprintf("Start-Process -FilePath '%s' -ArgumentList %s -Verb %s -Wait -WindowStyle Hidden", name, argsStr, verb)

	psArgs := []string{"-NoProfile", "-NonInteractive", "-Command", psCmd}
	log.Printf("Running (elevated): %s", common.FormatCmd(exe, psArgs...))
	cmd := exec.Command(exe, psArgs...)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if out := strings.TrimRight(stdout.String(), "\n"); out != "" {
		log.Printf("  [stdout] %s", out)
	}
	if out := strings.TrimRight(stderr.String(), "\n"); out != "" {
		log.Printf("  [stderr] %s", out)
	}
	return err
}
