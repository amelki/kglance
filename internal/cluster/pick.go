package cluster

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// PickPath opens the OS-native file or folder picker and returns the chosen
// absolute path. mode is "dir" for a folder picker, anything else for a file
// picker. A cancelled dialog returns ("", nil); a missing picker returns an
// error so the caller can fall back to manual path entry.
func PickPath(mode string) (string, error) {
	switch runtime.GOOS {
	case "darwin":
		return pickDarwin(mode)
	case "linux":
		return pickLinux(mode)
	case "windows":
		return pickWindows(mode)
	default:
		return "", fmt.Errorf("file picker not available on %s", runtime.GOOS)
	}
}

func pickDarwin(mode string) (string, error) {
	var script string
	if mode == "dir" {
		script = `POSIX path of (choose folder with prompt "Choose a folder of kubeconfigs")`
	} else {
		script = `POSIX path of (choose file with prompt "Choose a kubeconfig file")`
	}
	out, err := exec.Command("osascript", "-e", script).Output()
	if err != nil {
		// osascript exits non-zero when the user cancels.
		return "", nil
	}
	return strings.TrimSpace(string(out)), nil
}

func pickLinux(mode string) (string, error) {
	args := []string{"--file-selection"}
	if mode == "dir" {
		args = append(args, "--directory")
	}
	bin, err := exec.LookPath("zenity")
	if err != nil {
		if kbin, kerr := exec.LookPath("kdialog"); kerr == nil {
			kargs := []string{"--getopenfilename"}
			if mode == "dir" {
				kargs = []string{"--getexistingdirectory"}
			}
			out, e := exec.Command(kbin, kargs...).Output()
			if e != nil {
				return "", nil // cancelled
			}
			return strings.TrimSpace(string(out)), nil
		}
		return "", fmt.Errorf("no graphical file picker found (install zenity or kdialog)")
	}
	out, err := exec.Command(bin, args...).Output()
	if err != nil {
		return "", nil // cancelled
	}
	return strings.TrimSpace(string(out)), nil
}

func pickWindows(mode string) (string, error) {
	var script string
	if mode == "dir" {
		script = `Add-Type -AssemblyName System.Windows.Forms; $d = New-Object System.Windows.Forms.FolderBrowserDialog; if ($d.ShowDialog() -eq 'OK') { Write-Output $d.SelectedPath }`
	} else {
		script = `Add-Type -AssemblyName System.Windows.Forms; $d = New-Object System.Windows.Forms.OpenFileDialog; if ($d.ShowDialog() -eq 'OK') { Write-Output $d.FileName }`
	}
	out, err := exec.Command("powershell", "-NoProfile", "-STA", "-Command", script).Output()
	if err != nil {
		return "", nil // cancelled
	}
	return strings.TrimSpace(string(out)), nil
}
