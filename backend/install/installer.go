package install

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"text/template"
	"time"
)

//go:embed systemd.service
var installFiles embed.FS

const (
	// Installation paths
	installDir = "/opt/phishingclub"
	binaryName = "phishingclub"
	dataDir    = "data"

	// User and group
	serviceUser  = "phishingclub"
	serviceGroup = "phishingclub"

	// Service
	serviceName = "phishingclub"
)

// Install handles the complete installation process interactively
func Install() error {
	return RunInteractiveInstall()
}

// InstallNonInteractive handles the non-interactive installation process
func InstallNonInteractive() error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("installation must be run as root")
	}

	// every check that can refuse runs before anything is changed
	l, err := checkLayout(false)
	if err != nil {
		return fmt.Errorf("nothing was changed: %w", err)
	}
	defer l.close()

	// a config file placed in the install directory before the install is
	// used as is, for example to run on postgres
	postgres, err := checkPlacedDatabase(filepath.Join(l.dir, "config.json"))
	if err != nil {
		return err
	}

	if err := l.runInstallSteps(installSteps(postgres, l)); err != nil {
		return err
	}

	fmt.Println()
	fmt.Println("Installer completed successfully! 🐟")
	fmt.Println()
	fmt.Println("If the service is restarted before the first used is setup, the password will change! - Check the logs")
	fmt.Println()
	fmt.Println("# Tips")
	fmt.Println("'journalctl -u phishingclub.service -f' to see logs")
	fmt.Println("'systemctl status phishingclub' to check status of the service")
	fmt.Println("")

	fmt.Println()

	return nil
}

// Update handles the update process of the application
func Update() error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("update must be run as root")
	}

	// Check if service exists
	if err := checkServiceExists(); err != nil {
		return fmt.Errorf("service check failed: %w", err)
	}

	// every check that can refuse runs before the service is stopped
	l, err := checkLayout(true)
	if err != nil {
		return fmt.Errorf("the service was not stopped and nothing was changed: %w", err)
	}
	defer l.close()
	if err := l.replace(); err != nil {
		return err
	}

	fmt.Println()

	fmt.Println("# Post-update Status Check")
	// Give the service a moment to stabilize
	time.Sleep(2 * time.Second)

	cmd := exec.Command("systemctl", "status", serviceName)
	output, err := cmd.CombinedOutput()
	if err != nil {
		fmt.Println("⚠️  Warning: Service may not be running properly after update")
		fmt.Printf("Service status output:\n%s\n", string(output))
		fmt.Printf("Check status with: systemctl status %s\n", serviceName)
		return nil
	}

	if !strings.Contains(string(output), "active (running)") {
		fmt.Println("⚠️  Warning: Service is not in 'active' state after update")
		fmt.Printf("Service status output:\n%s\n", string(output))
		return nil
	}

	fmt.Println("✅ Service is running")
	fmt.Println()
	fmt.Println("Update completed! 🐟")
	fmt.Println()

	return nil
}

// checkServiceExists verifies that the service is installed
func checkServiceExists() error {
	servicePath := filepath.Join("/etc/systemd/system", serviceName+".service")
	if _, err := os.Stat(servicePath); os.IsNotExist(err) {
		return fmt.Errorf("service is not installed. Please run --install first")
	}
	return nil
}

// systemctl runs systemctl with the action on the service
var systemctl = func(action string) ([]byte, error) {
	return exec.Command("systemctl", action, serviceName).CombinedOutput()
}

// stopWait is the time given to the service to stop
var stopWait = 2 * time.Second

// stopService stops the running service
func stopService() error {
	if output, err := systemctl("stop"); err != nil {
		return fmt.Errorf("failed to stop service: %s, error: %w", string(output), err)
	}

	// Wait a moment to ensure the service is fully stopped
	time.Sleep(stopWait)
	return nil
}

// installSteps returns the install steps for the engine. Without a config
// the service writes its default sqlite config on the first start.
func installSteps(postgres bool, l *layout) []installStep {
	steps := []installStep{}
	if !postgres {
		steps = append(steps, installStep{name: "check sqlite dependency", fn: checkSQLiteDependency})
	}
	return append(steps,
		installStep{name: "create user and group", fn: createUserAndGroup},
		installStep{name: "create directories", fn: func() error { return createDirectories(l) }},
		installStep{name: "install binary", fn: l.writeBinary, writesBinary: true},
		installStep{name: "install systemd service", fn: func() error { return installSystemdService(postgres) }},
		installStep{name: "set permissions", fn: func() error { return setPermissions(l) }},
		installStep{name: "enable service", fn: enableService},
		installStep{name: "start service", fn: startService},
		installStep{name: "print info", fn: outputCredentialsAndInfo, afterStart: true},
	)
}

type installStep struct {
	name string
	fn   func() error
	// writesBinary marks the step that replaces the binary
	writesBinary bool
	// afterStart marks a step after the service was started, its failure
	// does not put the previous binary back
	afterStart bool
}

func checkSQLiteDependency() error {
	// Check if sqlite3 is installed
	if _, err := exec.LookPath("sqlite3"); err != nil {
		fmt.Println("SQLite3 is not installed. Attempting to install...")

		// Detect package manager and install sqlite
		if err := installSQLite(); err != nil {
			return fmt.Errorf("failed to install sqlite: %w", err)
		}
	}

	// Verify sqlite installation
	cmd := exec.Command("sqlite3", "--version")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("sqlite verification failed: %w", err)
	}

	fmt.Printf("SQLite version: %s", output)
	return nil
}

func installSQLite() error {
	// Detect the package manager and install sqlite
	var cmd *exec.Cmd

	// Check for apt (Debian/Ubuntu)
	if _, err := exec.LookPath("apt"); err == nil {
		cmd = exec.Command("apt", "update")
		err := cmd.Run() // Update package list
		if err != nil {
			fmt.Printf("ERR: %s\n", err)
		}
		cmd = exec.Command("apt", "install", "-y", "sqlite3")
	} else if _, err := exec.LookPath("yum"); err == nil {
		// Check for yum (RHEL/CentOS)
		cmd = exec.Command("yum", "install", "-y", "sqlite")
	} else if _, err := exec.LookPath("dnf"); err == nil {
		// Check for dnf (Fedora)
		cmd = exec.Command("dnf", "install", "-y", "sqlite")
	} else if _, err := exec.LookPath("pacman"); err == nil {
		// Check for pacman (Arch)
		cmd = exec.Command("pacman", "-S", "--noconfirm", "sqlite")
	} else {
		return fmt.Errorf("no supported package manager found (apt, yum, dnf, or pacman)")
	}

	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to install sqlite: %s, error: %w", string(output), err)
	}

	return nil
}

// enableService enables the systemd service so it gets started on boot
func enableService() error {
	if err := exec.Command("systemctl", "enable", serviceName).Run(); err != nil {
		return fmt.Errorf("failed to enable service: %w", err)
	}
	return nil
}

// startService starts the systemd service
func startService() error {
	if output, err := systemctl("start"); err != nil {
		return fmt.Errorf("failed to start service: %s, error: %w", strings.TrimSpace(string(output)), err)
	}
	return nil
}

func Uninstall() error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("uninstallation must be run as root")
	}

	// Display warning and confirmation prompt
	fmt.Println("⚠️  WARNING: Uninstallation will remove ALL components of Phishing Club, including:")
	fmt.Println("  • The application binary and its service")
	fmt.Println("  • ALL configuration files")
	fmt.Println("  • ALL data, including the database")
	fmt.Println("  • The phishingclub user and group")
	if placed, err := installedConfig(); err == nil && placed != nil && placed.postgres {
		fmt.Println("The PostgreSQL database is not removed, drop it on the database server if needed.")
	}
	fmt.Println("\nThis operation CANNOT be undone!")

	reader := bufio.NewReader(os.Stdin)
	fmt.Print("\nType 'YES' (all caps) to confirm uninstallation: ")
	confirmation, _ := reader.ReadString('\n')
	confirmation = strings.TrimSpace(confirmation)

	if confirmation != "YES" {
		fmt.Println("Uninstallation cancelled.")
		return fmt.Errorf("uninstallation cancelled by user")
	}

	return performUninstall()
}

// UninstallNonInteractive performs uninstallation without confirmation prompts
func UninstallNonInteractive() error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("uninstallation must be run as root")
	}

	return performUninstall()
}

// performUninstall handles the actual uninstallation process
func performUninstall() error {
	fmt.Println("Uninstalling Phishing Club...")

	// Stop and disable service
	err := exec.Command("systemctl", "stop", serviceName).Run()
	if err != nil {
		fmt.Printf("Warning: Failed to stop service: %v\n", err)
		// Continue with uninstallation
	}

	err = exec.Command("systemctl", "disable", serviceName).Run()
	if err != nil {
		fmt.Printf("Warning: Failed to disable service: %v\n", err)
		// Continue with uninstallation
	}

	// Remove service file
	servicePath := filepath.Join("/etc/systemd/system", serviceName+".service")
	err = os.Remove(servicePath)
	if err != nil && !os.IsNotExist(err) {
		fmt.Printf("Warning: Failed to remove service unit file: %v\n", err)
		// Continue with uninstallation
	}

	// Reload systemd
	err = exec.Command("systemctl", "daemon-reload").Run()
	if err != nil {
		fmt.Printf("Warning: Failed to reload systemctl daemon: %v\n", err)
		// Continue with uninstallation
	}

	// Remove installation directory
	err = os.RemoveAll(installDir)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove install directory: %w", err)
	}

	// Remove user and group
	fmt.Printf("Removing user and group: %s\n", serviceUser)
	err = exec.Command("userdel", serviceUser).Run()
	if err != nil {
		fmt.Printf("Warning: Failed to delete user %s: %v\n", serviceUser, err)
		// Continue with uninstallation
	}

	_ = exec.Command("groupdel", serviceGroup).Run()
	// Group deletion errors are not critical

	fmt.Println("\n✅ Uninstallation completed successfully!")
	fmt.Println("All Phishing Club components have been removed from your system.")

	return nil
}

func createUserAndGroup() error {
	// Check if group exists
	if err := exec.Command("getent", "group", serviceGroup).Run(); err != nil {
		cmd := exec.Command("groupadd", serviceGroup)
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("failed to create group: %w", err)
		}
	}

	// Check if user exists
	if err := exec.Command("getent", "passwd", serviceUser).Run(); err != nil {
		cmd := exec.Command("useradd",
			"-r",
			"-g", serviceGroup,
			"-s", "/bin/false",
			"-m",
			"-d", "/var/lib/"+serviceUser,
			serviceUser,
		)
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("failed to create user: %w", err)
		}
	}

	return nil
}

// tempName returns a new random name in dir for a file named after name
func tempName(dir, name string) (string, error) {
	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		return "", err
	}
	return filepath.Join(dir, "."+name+".new-"+hex.EncodeToString(suffix)), nil
}

// replaceInstallFile writes the content of src to a new file in dir and
// renames it to name. The new file is made with O_EXCL and without
// following a symlink, so whatever the service user put at name is replaced
// and never written through. The mode, and the owner when uid or gid is not
// -1, are set on the open file.
func replaceInstallFile(dir, name string, src io.Reader, mode os.FileMode, uid, gid int) error {
	tmp, err := tempName(dir, name)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600) // #nosec G304 new file in the install directory
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if _, err := io.Copy(f, src); err != nil {
		return err
	}
	if uid != -1 || gid != -1 {
		if err := f.Chown(uid, gid); err != nil {
			return err
		}
	}
	if err := f.Chmod(mode); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		return err
	}
	ok = true
	return nil
}

// installSystemdService writes the unit. With postgres the service starts
// after a local postgresql.service, which systemd ignores when there is none.
func installSystemdService(postgres bool) error {
	serviceTemplate, err := installFiles.ReadFile("systemd.service")
	if err != nil {
		return fmt.Errorf("failed to read service template: %w", err)
	}

	// Create template data with all required fields
	data := struct {
		User       string
		Group      string
		InstallDir string
		BinaryPath string
		ConfigPath string
		DataDir    string
		Postgres   bool
	}{
		User:       serviceUser,
		Group:      serviceGroup,
		InstallDir: installDir,
		BinaryPath: filepath.Join(installDir, binaryName),
		ConfigPath: filepath.Join(installDir, "config.json"),
		DataDir:    filepath.Join(installDir, dataDir),
		Postgres:   postgres,
	}

	// Parse and execute the template
	tmpl, err := template.New("service").Parse(string(serviceTemplate))
	if err != nil {
		return fmt.Errorf("failed to parse service template: %w", err)
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return fmt.Errorf("failed to execute service template: %w", err)
	}

	servicePath := filepath.Join("/etc/systemd/system", serviceName+".service")
	// #nosec
	if err := os.WriteFile(servicePath, buf.Bytes(), 0644); err != nil {
		return fmt.Errorf("failed to write service file: %w", err)
	}

	if err := exec.Command("systemctl", "daemon-reload").Run(); err != nil {
		return fmt.Errorf("failed to reload systemd: %w", err)
	}

	return nil
}

// setPermissions restricts the modes in the install folder and gives the
// folder and everything in it to the service user
func setPermissions(l *layout) error {
	uid, gid, err := lookupServiceIDs()
	if err != nil {
		return fmt.Errorf("failed to set ownership: %w", err)
	}
	l.uid, l.gid = uid, gid
	if err := restrictInstallModes(l.dir, uid, l.firstInstall); err != nil {
		return err
	}
	if err := chownTree(l.dir, uid, gid, l.firstInstall); err != nil {
		return fmt.Errorf("failed to set ownership: %w", err)
	}
	return nil
}

// chownTree gives the folder at path and everything in it to uid and gid.
// The folder can belong to the service user, so each entry is opened from
// its opened folder without following a symlink and changed on the open
// file: a symlink or folder the service user swaps in can not point the
// change outside the tree. Symlinks and special files are left as they
// are. A regular file with more than one link is only changed when it
// already belongs to uid or shared is set (a first install, where only root
// made names in the folder), else it is skipped with a warning, as it can
// be a link to a file of root.
func chownTree(path string, uid, gid int, shared bool) error {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("failed to open %s: %w", path, err)
	}
	return chownOpenDir(fd, path, uid, gid, shared)
}

// chownOpenDir changes the open folder fd and everything in it, and closes
// fd
func chownOpenDir(fd int, path string, uid, gid int, shared bool) error {
	dir := os.NewFile(uintptr(fd), path) // #nosec G115 a file descriptor fits
	defer dir.Close()
	if err := syscall.Fchown(fd, uid, gid); err != nil {
		return fmt.Errorf("failed to change the owner of %s: %w", path, err)
	}
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", path, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		child := filepath.Join(path, name)
		if !entry.IsDir() && !entry.Type().IsRegular() {
			continue
		}
		cfd, err := syscall.Openat(fd, name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOENT) {
			// swapped for a symlink or removed since the folder was read
			continue
		}
		if err != nil {
			return fmt.Errorf("failed to open %s: %w", child, err)
		}
		var st syscall.Stat_t
		if err := syscall.Fstat(cfd, &st); err != nil {
			_ = syscall.Close(cfd)
			return fmt.Errorf("failed to read %s: %w", child, err)
		}
		switch st.Mode & syscall.S_IFMT {
		case syscall.S_IFDIR:
			if err := chownOpenDir(cfd, child, uid, gid, shared); err != nil {
				return err
			}
			continue
		case syscall.S_IFREG:
			if st.Nlink != 1 && !shared && int64(st.Uid) != int64(uid) {
				fmt.Printf("Warning: %s has more than one hard link, its owner is not changed\n", child)
				break
			}
			if err := syscall.Fchown(cfd, uid, gid); err != nil {
				_ = syscall.Close(cfd)
				return fmt.Errorf("failed to change the owner of %s: %w", child, err)
			}
		}
		_ = syscall.Close(cfd)
	}
	return nil
}

// restrictInstallModes sets the install folder to 0750 and the config file
// in it to 0600. The config can hold the database password, and a folder or
// a config placed before the install keeps the mode it was made with. The
// config is opened without following a symlink and the mode is set on the
// opened file, so no file elsewhere is changed. A config that is a symlink
// or not a regular file keeps its mode, as does one with more than one hard
// link unless it belongs to uid or shared is set (see chownTree); a note
// says so, the update or install goes on as the service reads it as before.
func restrictInstallModes(dir string, uid int, shared bool) error {
	if err := os.Chmod(dir, 0750); err != nil {
		return fmt.Errorf("failed to set the mode of %s: %w", dir, err)
	}
	path := filepath.Join(dir, "config.json")
	// no symlink, and a FIFO in place of the file must not block the open
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // #nosec G304 fixed path in the install directory
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if errors.Is(err, syscall.ELOOP) {
		fmt.Printf("Note: %s is a symlink, its mode is left as it is\n", path)
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", path, err)
	}
	defer f.Close()
	var st syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &st); err != nil { // #nosec G115 a file descriptor fits
		return fmt.Errorf("failed to read %s: %w", path, err)
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		fmt.Printf("Warning: %s is not a regular file, its mode is left as it is\n", path)
		return nil
	}
	if st.Nlink != 1 && !shared && int64(st.Uid) != int64(uid) {
		fmt.Printf("Warning: %s has more than one hard link and does not belong to the %s user, its mode is left as it is\n", path, serviceUser)
		return nil
	}
	if st.Mode&0077 != 0 {
		fmt.Printf("Warning: %s could be read by other users, its mode is now 0600\n", path)
	}
	if err := f.Chmod(0600); err != nil {
		return fmt.Errorf("failed to set the mode of %s: %w", path, err)
	}
	return nil
}

func outputCredentialsAndInfo() error {
	time.Sleep(3 * time.Second)
	fmt.Println()
	fmt.Println("<<< IMPORTANT >>>")

	steps := []string{
		"journalctl -u phishingclub.service -r -n 5000 --no-pager --output=cat | grep 'Username:' -m1",
		"journalctl -u phishingclub.service -r -n 5000 --no-pager --output=cat | grep 'Password:' -m1",
		"journalctl -u phishingclub.service -r -n 5000 --no-pager --output=cat | grep 'Phishing HTTPS' -m1 -B1 | tac",
		"journalctl -u phishingclub.service -r -n 5000 --no-pager --output=cat | grep 'Phishing HTTP server' -m1 -B1 | tac",
		"journalctl -u phishingclub.service -r -n 5000 --no-pager --output=cat | grep 'Admin server' -m1 -B1 | tac",
	}
	for _, t := range steps {
		cmd := exec.Command("sh", "-c", t)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("failed to get all install information: %w", err)
		}
	}
	return nil
}
