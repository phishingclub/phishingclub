package install

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// After an install the service user owns the install folder and can put
// symlinks, hard links and FIFOs in it. Root follows a symlink only when the
// service user could not have made or swapped it: the link is owned by root,
// has one link, and every folder it sits in is owned by root and not
// writable by group or others. The folder a followed link points to must sit
// in such folders too. Every other symlink is not followed.

// maxLinkFollows bounds the symlinks followed for one path
const maxLinkFollows = 40

// ownedByTrusted is true when the owner of info is root (or a user a test
// added to trustedOwners)
func ownedByTrusted(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && slices.Contains(trustedOwners, st.Uid)
}

// ownerOf returns the user id of info, or -1
func ownerOf(info os.FileInfo) int64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return int64(st.Uid)
	}
	return -1
}

// folderNotTrusted returns why a user other than root could add, move or
// replace the entry child in the folder dir at path, empty when only root
// can. A folder writable by others with the sticky bit (as /tmp) is fine
// when child belongs to root, as others can not move or replace it.
func folderNotTrusted(path string, dir, child os.FileInfo) string {
	if dir.Mode()&os.ModeSymlink != 0 {
		return fmt.Sprintf("%s is a symlink", path)
	}
	if !dir.IsDir() {
		return fmt.Sprintf("%s is not a folder", path)
	}
	if !ownedByTrusted(dir) {
		return fmt.Sprintf("%s is owned by user %d, not root", path, ownerOf(dir))
	}
	if dir.Mode().Perm()&0022 != 0 && (dir.Mode()&os.ModeSticky == 0 || !ownedByTrusted(child)) {
		return fmt.Sprintf("%s is writable by group or others", path)
	}
	return ""
}

// chainNotTrusted returns why a user other than root could move, remove or
// replace the entry at path, empty when only root can. Every folder above
// it is checked with folderNotTrusted. The folders above must be real
// folders, the entry itself can be anything.
func chainNotTrusted(path string) string {
	if !filepath.IsAbs(path) {
		return fmt.Sprintf("%s is not an absolute path", path)
	}
	path = filepath.Clean(path)
	if path == "/" {
		return ""
	}
	dir := "/"
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		return "/ can not be read"
	}
	for _, name := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		child := filepath.Join(dir, name)
		childInfo, err := os.Lstat(child)
		if err != nil {
			return fmt.Sprintf("%s can not be read", child)
		}
		if reason := folderNotTrusted(dir, dirInfo, childInfo); reason != "" {
			return reason
		}
		dir, dirInfo = child, childInfo
	}
	return ""
}

// linkNotTrusted returns why the symlink at path, with info from Lstat,
// could have been made or swapped by a user other than root, empty when not.
// A hard link to a symlink of root would give it a second link, so the link
// must have one.
func linkNotTrusted(path string, info os.FileInfo) string {
	if !ownedByTrusted(info) {
		return fmt.Sprintf("the symlink %s is owned by user %d, not root", path, ownerOf(info))
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || st.Nlink != 1 {
		return fmt.Sprintf("the symlink %s has more than one hard link", path)
	}
	if reason := chainNotTrusted(path); reason != "" {
		return fmt.Sprintf("the symlink %s can be changed by a user other than root: %s", path, reason)
	}
	return ""
}

// errLinkNotTrusted is returned for a symlink that is not followed
var errLinkNotTrusted = errors.New("refusing to follow a symlink that a user other than root could have made")

// resolveTrusted returns the real path of path. Each symlink on the way is
// followed only when linkNotTrusted finds nothing, else the error wraps
// errLinkNotTrusted. Since such a link and the folders it sits in can only
// be changed by root, reading its target by path is safe. A missing part
// gives an error that wraps os.ErrNotExist.
func resolveTrusted(path string) (string, error) {
	real, _, err := resolveTrustedLinks(path)
	return real, err
}

// resolveTrustedLinks is resolveTrusted, it also returns whether a symlink
// was followed
func resolveTrustedLinks(path string) (string, bool, error) {
	if !filepath.IsAbs(path) {
		return "", false, fmt.Errorf("%s is not an absolute path", path)
	}
	pending := strings.Split(path, "/")
	resolved := "/"
	follows := 0
	for len(pending) > 0 {
		name := pending[0]
		pending = pending[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, name)
		info, err := os.Lstat(next)
		if err != nil {
			return "", false, err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			if !info.IsDir() && slices.ContainsFunc(pending, isPathStep) {
				return "", false, fmt.Errorf("%s is not a folder", next)
			}
			resolved = next
			continue
		}
		if reason := linkNotTrusted(next, info); reason != "" {
			return "", false, fmt.Errorf("%w: %s", errLinkNotTrusted, reason)
		}
		follows++
		if follows > maxLinkFollows {
			return "", false, fmt.Errorf("%s: too many symlinks", path)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", false, err
		}
		if filepath.IsAbs(target) {
			resolved = "/"
		}
		pending = append(strings.Split(target, "/"), pending...)
	}
	return resolved, follows > 0, nil
}

// isPathStep is true for a path part that names an entry or the parent
func isPathStep(name string) bool {
	return name != "" && name != "."
}

// followTrusted returns the real path of path like resolveTrusted. When a
// symlink was followed it also refuses a result that a user other than root
// could move or replace, so the place root's link points to can be used by
// path afterwards. A path without symlinks is returned as it is.
func followTrusted(path string) (string, error) {
	real, followed, err := resolveTrustedLinks(path)
	if err != nil {
		return "", err
	}
	if !followed {
		return real, nil
	}
	if reason := chainNotTrusted(real); reason != "" {
		return "", fmt.Errorf("%w: %s points to %s, and %s", errLinkNotTrusted, path, real, reason)
	}
	return real, nil
}

// layout is what the checks before an install or update found. All checks
// that can refuse run before the service is stopped or a file is changed.
type layout struct {
	// dir is the real path of the install folder
	dir string
	// firstInstall is true when the phishingclub user and the unit file
	// did not exist before this run and only root could change the install
	// folder. Then every name in the folder was made by root, so a file
	// with more than one hard link is changed like any other.
	firstInstall bool
	// uid and gid of the service user, -1 before it exists
	uid, gid int
	// binary is the path the binary is written to, in dir or where a
	// trusted symlink in dir points
	binary string
	// old is the installed binary, opened for the backup and to put it back
	// when a later step fails. nil when there is none.
	old     *os.File
	oldStat syscall.Stat_t
}

// close closes the installed binary
func (l *layout) close() {
	if l.old != nil {
		_ = l.old.Close()
	}
}

// lookupServiceIDs returns the user and group id of the service user
var lookupServiceIDs = func() (int, int, error) {
	owner, err := user.Lookup(serviceUser)
	if err != nil {
		return -1, -1, err
	}
	group, err := user.LookupGroup(serviceGroup)
	if err != nil {
		return -1, -1, err
	}
	uid, err := strconv.Atoi(owner.Uid)
	if err != nil {
		return -1, -1, err
	}
	gid, err := strconv.Atoi(group.Gid)
	if err != nil {
		return -1, -1, err
	}
	return uid, gid, nil
}

// newBinaryPath returns the binary that is installed, the running one
var newBinaryPath = os.Executable

// checkLayout checks the install folder before an install (update false)
// or an update. An install makes the folder when it is missing.
func checkLayout(update bool) (*layout, error) {
	first := notFirstInstall() == ""
	if !update {
		if _, err := os.Lstat(installDir); errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(installDir, 0750); err != nil {
				return nil, fmt.Errorf("failed to create directory %s: %w", installDir, err)
			}
		}
	}
	return checkLayoutAt(installDir, first, update)
}

// checkLayoutAt checks the install folder at path, see checkLayout
func checkLayoutAt(path string, first, update bool) (*layout, error) {
	dir, err := followTrusted(path)
	if err != nil {
		return nil, fmt.Errorf("install folder %s: %w", path, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a folder", dir)
	}
	l := &layout{dir: dir, uid: -1, gid: -1, binary: filepath.Join(dir, binaryName)}
	l.firstInstall = first && ownedByTrusted(info) && info.Mode().Perm()&0022 == 0
	if uid, gid, err := lookupServiceIDs(); err == nil {
		l.uid, l.gid = uid, gid
	} else if update {
		return nil, fmt.Errorf("the %s user or group can not be found: %w", serviceUser, err)
	}
	ok := false
	defer func() {
		if !ok {
			l.close()
		}
	}()
	if err := l.checkBinary(update); err != nil {
		return nil, err
	}
	if update {
		if err := l.checkUpdateSpace(); err != nil {
			return nil, err
		}
	}
	ok = true
	return l, nil
}

// checkBinary finds where the binary is written and opens the installed
// one. An update needs it for the backup and refuses what it can not read
// safely. An install replaces whatever is there, and only keeps a binary
// it can read safely to put back on a failure.
func (l *layout) checkBinary(update bool) error {
	info, err := os.Lstat(l.binary)
	if errors.Is(err, os.ErrNotExist) {
		if update {
			return fmt.Errorf("%s does not exist", l.binary)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := followTrusted(l.binary)
		if err != nil {
			return fmt.Errorf("binary %s: %w, put the binary there instead of the symlink", l.binary, err)
		}
		l.binary = target
	}
	f, err := os.OpenFile(l.binary, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // #nosec G304 path checked above
	if err != nil {
		if update {
			return fmt.Errorf("failed to read current binary: %w", err)
		}
		return nil
	}
	var st syscall.Stat_t
	reason := ""
	if err := syscall.Fstat(int(f.Fd()), &st); err != nil { // #nosec G115 a file descriptor fits
		reason = err.Error()
	} else if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		reason = fmt.Sprintf("%s is not a regular file", l.binary)
	} else if !l.mayChangeShared(&st) && !serviceCanRead(&st, l.uid, l.gid) {
		reason = fmt.Sprintf("%s has more than one hard link and the %s user can not read it, refusing to copy it", l.binary, serviceUser)
	}
	if reason != "" {
		_ = f.Close()
		if update {
			return errors.New(reason)
		}
		return nil
	}
	l.old, l.oldStat = f, st
	return nil
}

// mayChangeShared is true when a file with stat st in the install folder
// can be changed even if it has more than one hard link: it has one, it
// already belongs to the service user, which can change it itself, or this
// is a first install, where only root made names in the folder. Else the
// other link can be a file of root that the service user linked there.
func (l *layout) mayChangeShared(st *syscall.Stat_t) bool {
	return st.Nlink == 1 || (l.uid >= 0 && int64(st.Uid) == int64(l.uid)) || l.firstInstall
}

// serviceCanRead is true when the mode bits of st let the service user read
// the file, then copying it gives it nothing new
func serviceCanRead(st *syscall.Stat_t, uid, gid int) bool {
	switch {
	case uid >= 0 && int64(st.Uid) == int64(uid):
		return st.Mode&0400 != 0
	case gid >= 0 && int64(st.Gid) == int64(gid):
		return st.Mode&0040 != 0
	default:
		return st.Mode&0004 != 0
	}
}

// checkUpdateSpace checks the new binary can be read and that the folders
// of the backup and of the binary can take the new files
func (l *layout) checkUpdateSpace() error {
	exe, err := newBinaryPath()
	if err != nil {
		return fmt.Errorf("failed to get executable path: %w", err)
	}
	newInfo, err := os.Stat(exe)
	if err != nil {
		return fmt.Errorf("failed to read new binary: %w", err)
	}
	need := map[string]int64{}
	need[l.dir] += l.oldStat.Size
	need[filepath.Dir(l.binary)] += newInfo.Size()
	for dir, size := range need {
		var fs syscall.Statfs_t
		if err := syscall.Statfs(dir, &fs); err != nil {
			return fmt.Errorf("failed to read the free space of %s: %w", dir, err)
		}
		free := uint64(fs.Bavail) * uint64(fs.Bsize) // #nosec G115 block counts and sizes are positive
		if free < uint64(size)+(1<<20) {             // #nosec G115 sizes are positive
			return fmt.Errorf("%s has %d bytes free, the update needs %d", dir, free, size+(1<<20))
		}
		if err := checkWritable(dir); err != nil {
			return fmt.Errorf("%s can not be written: %w", dir, err)
		}
	}
	return nil
}

// checkWritable makes and removes a new file in dir
func checkWritable(dir string) error {
	name, err := tempName(dir, "check")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600) // #nosec G304 new file in a checked folder
	if err != nil {
		return err
	}
	_ = f.Close()
	return os.Remove(name)
}

// writeBinary puts the new binary at l.binary as a new file renamed over
// the name, so whatever the service user put there is replaced and not
// written through. In the install folder it is made 0750 for root and
// setPermissions gives it to the service user. Where a trusted symlink
// points it keeps the owner and permission bits of the installed binary,
// without write for group and others.
func (l *layout) writeBinary() error {
	exe, err := newBinaryPath()
	if err != nil {
		return fmt.Errorf("failed to get executable path: %w", err)
	}
	// #nosec G304 the executable root runs
	f, err := os.Open(exe)
	if err != nil {
		return fmt.Errorf("failed to read executable: %w", err)
	}
	defer f.Close()
	mode, uid, gid := os.FileMode(0750), -1, -1
	if l.old != nil && filepath.Dir(l.binary) != l.dir {
		mode = os.FileMode(l.oldStat.Mode & 0755)
		uid, gid = int(l.oldStat.Uid), int(l.oldStat.Gid)
	}
	if err := replaceInstallFile(filepath.Dir(l.binary), filepath.Base(l.binary), f, mode, uid, gid); err != nil {
		return fmt.Errorf("failed to write binary: %w", err)
	}
	return nil
}

// backup copies the installed binary to its backup in the install folder
func (l *layout) backup() error {
	if l.old == nil {
		return errors.New("no installed binary")
	}
	if _, err := l.old.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("failed to read current binary: %w", err)
	}
	if err := replaceInstallFile(l.dir, binaryName+".backup", l.old, 0600, -1, -1); err != nil {
		return fmt.Errorf("failed to write backup binary: %w", err)
	}
	return nil
}

// restoreBinary puts the installed binary back with its owner and mode
func (l *layout) restoreBinary() error {
	if l.old == nil {
		return errors.New("no installed binary")
	}
	if _, err := l.old.Seek(0, io.SeekStart); err != nil {
		return err
	}
	mode := os.FileMode(l.oldStat.Mode & 0777)
	return replaceInstallFile(filepath.Dir(l.binary), filepath.Base(l.binary), l.old, mode, int(l.oldStat.Uid), int(l.oldStat.Gid))
}

// recover runs after a step failed. With restore it puts the installed
// binary back first, then it starts the service again. It returns the error
// of the step with what was done.
func (l *layout) recover(stepErr error, restore bool) error {
	err := stepErr
	if restore && l.old != nil {
		if rerr := l.restoreBinary(); rerr != nil {
			err = fmt.Errorf("%w; putting the previous binary back failed: %v", err, rerr)
		} else {
			fmt.Println("The previous binary was put back")
		}
	}
	if serr := startService(); serr != nil {
		return fmt.Errorf("%w; starting the service again failed: %v", err, serr)
	}
	fmt.Println("The service was started again")
	return err
}

// replace stops the service, makes the backup, writes the new binary, sets
// the permissions and starts the service. When a step fails the service is
// started again, with the previous binary once the new one was written.
func (l *layout) replace() error {
	steps := []struct {
		name    string
		fn      func() error
		restore bool
	}{
		{"stop service", stopService, false},
		{"backup current binary", l.backup, false},
		{"update binary", l.writeBinary, true},
		{"set permissions", func() error { return setPermissions(l) }, true},
		{"start service", startService, true},
	}
	for _, step := range steps {
		fmt.Printf("Step: %s\n", step.name)
		if err := step.fn(); err != nil {
			return l.recover(fmt.Errorf("%s: %w", step.name, err), step.restore)
		}
	}
	return nil
}

// runInstallSteps runs the install steps. When a step from the binary write
// on fails and a binary was installed before, the previous binary is put
// back and the service is started again, so a failed rerun does not leave
// a binary the service user can not run.
func (l *layout) runInstallSteps(steps []installStep) error {
	written := false
	for _, step := range steps {
		fmt.Printf("Step: %s\n", step.name)
		written = written || step.writesBinary
		if err := step.fn(); err != nil {
			err = fmt.Errorf("%s: %w", step.name, err)
			if written && !step.afterStart && l.old != nil {
				return l.recover(err, true)
			}
			return err
		}
	}
	return nil
}

// installFolders are the folders made below the install folder
var installFolders = []string{
	dataDir,
	filepath.Join(dataDir, "assets"),
	filepath.Join(dataDir, "assets", "shared"),
	filepath.Join(dataDir, "attachments"),
	filepath.Join(dataDir, "attachments", "shared"),
	filepath.Join(dataDir, "certs"),
	filepath.Join(dataDir, "certs", "own-managed"),
}

// createDirectories makes the folders below the install folder
func createDirectories(l *layout) error {
	warned := map[string]bool{}
	for _, rel := range installFolders {
		if err := ensureFolder(l.dir, rel, warned); err != nil {
			return fmt.Errorf("failed to create directory %s: %w", filepath.Join(l.dir, rel), err)
		}
	}
	return nil
}

// ensureFolder makes the folder rel below the real folder base. Each part
// is opened from the folder above it through an os.Root, so a symlink the
// service user puts in place is never followed out of it. A symlink that
// only root could have made (see followTrusted) is followed. Below any other
// symlink nothing is made and a warning is printed once, as the folders
// there were made when the link was put in place.
func ensureFolder(base, rel string, warned map[string]bool) error {
	root, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	cur := base
	for _, name := range strings.Split(rel, string(filepath.Separator)) {
		next := filepath.Join(cur, name)
		info, err := root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			if err := root.Mkdir(name, 0750); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
			info, err = root.Lstat(name)
		}
		if err != nil {
			return err
		}
		var sub *os.Root
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, err := followTrusted(next)
			if err != nil {
				if !warned[next] {
					warned[next] = true
					fmt.Printf("Warning: %s is a symlink that is not followed, no folder is made below it: %v\n", next, err)
				}
				return nil
			}
			sub, err = os.OpenRoot(target)
			if err != nil {
				return err
			}
			next = target
		case info.IsDir():
			sub, err = root.OpenRoot(name)
			if err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s is not a folder", next)
		}
		_ = root.Close()
		root, cur = sub, next
	}
	return nil
}
