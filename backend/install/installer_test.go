package install

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"text/template"
)

// TestReplaceInstallFileMode checks the new file gets the mode asked for
func TestReplaceInstallFileMode(t *testing.T) {
	dir := t.TempDir()
	if err := replaceInstallFile(dir, binaryName, strings.NewReader("NEW"), 0750, -1, -1); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(filepath.Join(dir, binaryName))
	if err != nil || info.Mode().Perm() != 0750 {
		t.Fatalf("mode %v %v", info.Mode(), err)
	}
}

// TestChownTreeOwnUser checks the walk changes a tree with a symlink, a FIFO
// and a hard link to the owner it already has without error. The owner
// change itself is checked as root by the security probes.
func TestChownTreeOwnUser(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "data", "assets")
	if err := os.MkdirAll(sub, 0750); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(sub, "a.txt")
	if err := os.WriteFile(file, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(file, filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(dir, "data", "etc")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := chownTree(dir, os.Getuid(), os.Getgid(), false); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if err := chownTree(link, os.Getuid(), os.Getgid(), false); err == nil {
		t.Fatal("symlink root followed")
	}
}

func TestInstallStepsPerEngine(t *testing.T) {
	hasSQLiteStep := func(postgres bool) bool {
		for _, s := range installSteps(postgres, &layout{}) {
			if s.name == "check sqlite dependency" {
				return true
			}
		}
		return false
	}
	if !hasSQLiteStep(false) {
		t.Fatal("sqlite must install sqlite")
	}
	if hasSQLiteStep(true) {
		t.Fatal("postgres must not install sqlite")
	}
}

func TestSystemdUnitPostgresOrder(t *testing.T) {
	raw, err := installFiles.ReadFile("systemd.service")
	if err != nil {
		t.Fatal(err)
	}
	tmpl := template.Must(template.New("service").Parse(string(raw)))
	render := func(postgres bool) string {
		var buf bytes.Buffer
		err := tmpl.Execute(&buf, map[string]any{
			"User": "u", "Group": "g", "InstallDir": "/i", "BinaryPath": "/i/b",
			"ConfigPath": "/i/c.json", "DataDir": "/i/d", "Postgres": postgres,
		})
		if err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	if s := render(false); s != sqliteUnit {
		t.Fatalf("sqlite unit changed:\n%s", s)
	}
	pg := render(true)
	for _, want := range []string{
		"After=network.target network-online.target postgresql.service\n",
		"Wants=network.target network-online.target\n",
		"RestartSec=5s\nStartLimitInterval=0\n\n[Install]",
	} {
		if !strings.Contains(pg, want) {
			t.Fatalf("postgres unit has no %q:\n%s", want, pg)
		}
	}
	if strings.Contains(pg, "StartLimitBurst") {
		t.Fatalf("postgres unit keeps the start limit:\n%s", pg)
	}
}

// sqliteUnit is the unit as it was before postgres support
const sqliteUnit = `[Unit]
Description=Phishing Club
After=network.target
Wants=network.target

[Service]
Type=simple
User=u
Group=g
AmbientCapabilities=CAP_NET_BIND_SERVICE
WorkingDirectory=/i
ExecStart=/i/b --config=/i/c.json --files=/i/d --systemd
PrivateTmp=true
NoNewPrivileges=true
ProtectSystem=full
ProtectHome=true
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK
RestrictRealtime=true
RestrictSUIDSGID=true
Restart=always
RestartSec=5s
StartLimitBurst=3
StartLimitInterval=60s

[Install]
WantedBy=multi-user.target
`

// TestRestrictInstallModes checks a folder and config placed with the
// default umask are made private, and a symlink, FIFO or hard linked config
// of another user keeps its mode without an error
func TestRestrictInstallModes(t *testing.T) {
	uid := os.Getuid()
	dir := filepath.Join(t.TempDir(), "install")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := restrictInstallModes(dir, uid, false); err != nil {
		t.Fatalf("no config: %v", err)
	}
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := restrictInstallModes(dir, uid, false); err != nil {
		t.Fatalf("restrict: %v", err)
	}
	for p, want := range map[string]os.FileMode{dir: 0750, path: 0600} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Fatalf("%s: mode %o, want %o", p, info.Mode().Perm(), want)
		}
	}
	targetMode := func(target string) os.FileMode {
		t.Helper()
		info, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if err := restrictInstallModes(dir, uid, false); err != nil {
		t.Fatalf("symlink config: %v", err)
	}
	if m := targetMode(target); m != 0644 {
		t.Fatalf("symlink target mode changed to %o", m)
	}
	// a FIFO in place of the config keeps its mode without blocking
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0644); err != nil {
		t.Fatal(err)
	}
	if err := restrictInstallModes(dir, uid, false); err != nil {
		t.Fatalf("FIFO config: %v", err)
	}
	// a hard linked config of another user keeps its mode, also through
	// the other name
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(target, path); err != nil {
		t.Fatal(err)
	}
	if err := restrictInstallModes(dir, uid+1, false); err != nil {
		t.Fatalf("hard linked config: %v", err)
	}
	if m := targetMode(target); m != 0644 {
		t.Fatalf("hard link target mode changed to %o", m)
	}
	// of the service user, or on a first install, it is made private
	if err := restrictInstallModes(dir, uid, false); err != nil {
		t.Fatalf("own hard linked config: %v", err)
	}
	if m := targetMode(target); m != 0600 {
		t.Fatalf("own hard linked config mode %o", m)
	}
	if err := os.Chmod(target, 0644); err != nil {
		t.Fatal(err)
	}
	if err := restrictInstallModes(dir, uid+1, true); err != nil {
		t.Fatalf("first install hard linked config: %v", err)
	}
	if m := targetMode(target); m != 0600 {
		t.Fatalf("first install hard linked config mode %o", m)
	}
}
