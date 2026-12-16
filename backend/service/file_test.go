package service

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"go.uber.org/zap"
)

// TestRemoveEmptyFolderStaysInRoot checks that empty folders are removed up to
// the root, and that a symlinked folder pointing outside the root is neither
// followed nor removed.
func TestRemoveEmptyFolderStaysInRoot(t *testing.T) {
	f := &File{Common: Common{Logger: zap.NewNop().Sugar()}}
	base := t.TempDir()
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(filepath.Join(outside, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	rootDir := filepath.Join(base, "root")
	if err := os.MkdirAll(filepath.Join(rootDir, "a", "b"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(rootDir, "link")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	defer root.Close()

	if err := f.RemoveEmptyFolderRecursively(root, "link/sub"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := f.RemoveEmptyFolderRecursively(root, "link"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "sub")); err != nil {
		t.Fatalf("folder outside the root was removed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(rootDir, "link")); err != nil {
		t.Fatalf("symlink was removed: %v", err)
	}

	if err := f.RemoveEmptyFolderRecursively(root, "a/b"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rootDir, "a")); !os.IsNotExist(err) {
		t.Fatalf("empty folders kept: %v", err)
	}
	if _, err := os.Stat(rootDir); err != nil {
		t.Fatalf("root removed: %v", err)
	}

	// a delete through the root cannot reach outside it.
	if err := os.WriteFile(filepath.Join(outside, "keep.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := f.Delete(root, "link/keep.txt"); err == nil {
		t.Fatalf("delete through a symlink out of the root succeeded")
	}
	if err := f.Delete(root, "../outside/keep.txt"); err == nil {
		t.Fatalf("delete with a parent segment succeeded")
	}
	if _, err := os.Stat(filepath.Join(outside, "keep.txt")); err != nil {
		t.Fatalf("file outside the root was removed: %v", err)
	}
}

// TestUploadFileExclusive checks that a write without overwrite never replaces
// an existing file and that overwrite does.
func TestUploadFileExclusive(t *testing.T) {
	f := &File{Common: Common{Logger: zap.NewNop().Sugar()}}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	defer root.Close()
	read := func() string {
		b, err := os.ReadFile(filepath.Join(dir, "x", "y.txt"))
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		return string(b)
	}
	if err := f.UploadFile(root, "x/y.txt", bytes.NewBufferString("first"), false); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := f.UploadFile(root, "x/y.txt", bytes.NewBufferString("second"), false); err == nil {
		t.Fatalf("write without overwrite replaced an existing file")
	}
	if got := read(); got != "first" {
		t.Fatalf("file changed: %q", got)
	}
	if err := f.UploadFile(root, "x/y.txt", bytes.NewBufferString("third"), true); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	if got := read(); got != "third" {
		t.Fatalf("overwrite did not apply: %q", got)
	}
	if err := f.UploadFile(root, "../escape.txt", bytes.NewBufferString("x"), false); err == nil {
		t.Fatalf("write outside the root succeeded")
	}
}

// uploadHeader builds a multipart file header with the given content
func uploadHeader(t *testing.T, name string, content string) *multipart.FileHeader {
	t.Helper()
	body := &bytes.Buffer{}
	w := multipart.NewWriter(body)
	part, err := w.CreateFormFile("file", name)
	if err != nil {
		t.Fatalf("form file: %v", err)
	}
	if _, err := part.Write([]byte(content)); err != nil {
		t.Fatalf("write part: %v", err)
	}
	w.Close()
	req := httptest.NewRequest(http.MethodPost, "/", body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	if err := req.ParseMultipartForm(1 << 20); err != nil {
		t.Fatalf("parse form: %v", err)
	}
	return req.MultipartForm.File["file"][0]
}

// TestUploadRemovesWrittenFilesOnFailure checks a failed upload removes the
// files it wrote and never the file that was already there
func TestUploadRemovesWrittenFilesOnFailure(t *testing.T) {
	f := &File{Common: Common{Logger: zap.NewNop().Sugar()}}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	defer root.Close()
	if err := os.WriteFile(filepath.Join(dir, "taken.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	files := []*RootFileUpload{
		NewRootFileUpload(root, "sub/a.txt", uploadHeader(t, "a.txt", "a")),
		NewRootFileUpload(root, "b.txt", uploadHeader(t, "b.txt", "b")),
		NewRootFileUpload(root, "taken.txt", uploadHeader(t, "taken.txt", "other")),
	}
	if _, err := f.Upload(nil, files); err == nil {
		t.Fatal("upload to an existing path must fail")
	}
	for _, name := range []string{"sub/a.txt", "b.txt"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s was left behind: %v", name, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "taken.txt")); err != nil || string(b) != "mine" {
		t.Fatalf("the existing file changed: %q %v", b, err)
	}
	// the same upload without the taken path now works
	if _, err := f.Upload(nil, files[:2]); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

// TestRemoveUploadsKeepsOthers checks only the given files are removed
func TestRemoveUploadsKeepsOthers(t *testing.T) {
	f := &File{Common: Common{Logger: zap.NewNop().Sugar()}}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	defer root.Close()
	for _, n := range []string{"keep.txt", "drop.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	f.RemoveUploads([]*RootFileUpload{
		NewRootFileUpload(root, "drop.txt", nil),
		NewRootFileUpload(root, "missing.txt", nil),
	})
	if _, err := os.Stat(filepath.Join(dir, "drop.txt")); !os.IsNotExist(err) {
		t.Fatalf("drop.txt kept: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "keep.txt")); err != nil {
		t.Fatalf("keep.txt removed: %v", err)
	}
}
