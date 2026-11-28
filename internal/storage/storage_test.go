package storage

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestService(t *testing.T, maxFileSize int64) *Service {
	t.Helper()
	root := t.TempDir()
	tmp := filepath.Join(root, ".uploads-tmp")
	svc, err := New(root, tmp, []string{".epub", ".pdf", ".cbz"}, false, maxFileSize)
	if err != nil {
		t.Fatalf("storage.New failed: %v", err)
	}
	return svc
}

func assertTempDirEmpty(t *testing.T, tempDir string) {
	t.Helper()
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		t.Fatalf("read temp dir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("expected temp dir to be empty, found %d leftover file(s)", len(entries))
	}
}

func TestStartupCleansStaleTempFiles(t *testing.T) {
	root := t.TempDir()
	tmp := filepath.Join(root, ".uploads-tmp")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(tmp, "upload-stale123")
	if err := os.WriteFile(stale, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}

	svc, err := New(root, tmp, []string{".epub"}, false, 0)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	assertTempDirEmpty(t, svc.TempDir())
}

func TestResolveSafePathRejectsTraversalAndSymlinks(t *testing.T) {
	svc := newTestService(t, 0)

	// Create an external directory and symlink inside root pointing outside.
	outside := t.TempDir()
	escapeLink := filepath.Join(svc.RootDir(), "escape")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatalf("symlink failed: %v", err)
	}

	badPaths := []string{
		"../secret.epub",
		"manga/../../etc/passwd",
		"/etc/passwd",
		"foo\x00bar",
		".uploads-tmp",
		".uploads-tmp/file.epub",
		"escape",
		"escape/book.epub",
	}

	for _, p := range badPaths {
		if _, err := svc.ResolveSafePath(p); err == nil {
			t.Errorf("ResolveSafePath(%q) succeeded, expected error", p)
		}
	}

	if got, err := svc.ResolveSafePath(""); err != nil || got != svc.RootDir() {
		t.Errorf("ResolveSafePath(\"\") = (%q, %v), want (%q, nil)", got, err, svc.RootDir())
	}
}

func TestSaveStreamSuccessAndPipeStreaming(t *testing.T) {
	svc := newTestService(t, 0)

	// Stream 2 MiB through an io.Pipe so the data is never held as a single slice in memory.
	const totalBytes = 2 * 1024 * 1024
	pr, pw := io.Pipe()
	go func() {
		chunk := bytes.Repeat([]byte("A"), 16*1024)
		for written := 0; written < totalBytes; written += len(chunk) {
			if _, err := pw.Write(chunk); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
		}
		_ = pw.Close()
	}()

	entry, err := svc.SaveStream("", "One Piece Vol 1.cbz", pr, false)
	if err != nil {
		t.Fatalf("SaveStream failed: %v", err)
	}
	if entry.Name != "One Piece Vol 1.cbz" || entry.Size != totalBytes {
		t.Errorf("unexpected entry: %+v", entry)
	}
	assertTempDirEmpty(t, svc.TempDir())

	// Duplicate without overwrite must fail cleanly.
	_, err = svc.SaveStream("", "One Piece Vol 1.cbz", strings.NewReader("new"), false)
	if !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("expected ErrAlreadyExists, got %v", err)
	}
	assertTempDirEmpty(t, svc.TempDir())

	// Duplicate with overwrite=true replaces file.
	entry, err = svc.SaveStream("", "One Piece Vol 1.cbz", strings.NewReader("replaced"), true)
	if err != nil {
		t.Fatalf("SaveStream overwrite failed: %v", err)
	}
	if entry.Size != int64(len("replaced")) {
		t.Errorf("expected overwritten size %d, got %d", len("replaced"), entry.Size)
	}
	assertTempDirEmpty(t, svc.TempDir())
}

func TestSaveStreamEnforcesExtensionsAndMaxSizeAndCleanup(t *testing.T) {
	svc := newTestService(t, 1024) // 1 KiB limit

	// Disallowed extension
	if _, err := svc.SaveStream("", "notes.txt", strings.NewReader("hello"), false); !errors.Is(err, ErrDisallowedExtension) {
		t.Errorf("expected ErrDisallowedExtension, got %v", err)
	}
	assertTempDirEmpty(t, svc.TempDir())

	// Exceeds max size
	oversize := bytes.NewReader(bytes.Repeat([]byte("x"), 2048))
	if _, err := svc.SaveStream("", "big.epub", oversize, false); !errors.Is(err, ErrFileTooLarge) {
		t.Errorf("expected ErrFileTooLarge, got %v", err)
	}
	assertTempDirEmpty(t, svc.TempDir())

	// Reader error mid-stream cleans up temp file
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte("partial"))
		_ = pw.CloseWithError(errors.New("network disconnect"))
	}()
	if _, err := svc.SaveStream("", "interrupted.pdf", pr, false); err == nil {
		t.Errorf("expected error on interrupted stream, got nil")
	}
	assertTempDirEmpty(t, svc.TempDir())
}

func TestListSortingAndDirLifecycle(t *testing.T) {
	svc := newTestService(t, 0)

	// Create series folders
	if _, err := svc.CreateDir("", "Manga"); err != nil {
		t.Fatalf("CreateDir Manga failed: %v", err)
	}
	if _, err := svc.CreateDir("Manga", "Berserk"); err != nil {
		t.Fatalf("CreateDir Berserk failed: %v", err)
	}

	// Save two books with distinct timestamps
	if _, err := svc.SaveStream("", "beta.epub", strings.NewReader("b"), false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveStream("", "alpha.pdf", strings.NewReader("a"), false); err != nil {
		t.Fatal(err)
	}

	older := time.Now().Add(-2 * time.Hour)
	newer := time.Now().Add(-1 * time.Hour)
	_ = os.Chtimes(filepath.Join(svc.RootDir(), "alpha.pdf"), older, older)
	_ = os.Chtimes(filepath.Join(svc.RootDir(), "beta.epub"), newer, newer)

	// Default date desc: directories first, then newest file first
	entries, err := svc.List("", "date", "desc")
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 entries (hiding .uploads-tmp), got %d: %+v", len(entries), entries)
	}
	if entries[0].Name != "Manga" || !entries[0].IsDir {
		t.Errorf("expected Manga dir first, got %+v", entries[0])
	}
	if entries[1].Name != "beta.epub" || entries[2].Name != "alpha.pdf" {
		t.Errorf("expected beta.epub then alpha.pdf for date desc, got %s then %s", entries[1].Name, entries[2].Name)
	}

	// Name asc: directories first, then alpha.pdf then beta.epub
	entries, err = svc.List("", "name", "asc")
	if err != nil {
		t.Fatal(err)
	}
	if entries[1].Name != "alpha.pdf" || entries[2].Name != "beta.epub" {
		t.Errorf("expected alpha.pdf then beta.epub for name asc, got %s then %s", entries[1].Name, entries[2].Name)
	}

	// Non-empty directory deletion must fail
	if err := svc.Delete("Manga"); !errors.Is(err, ErrNotEmpty) {
		t.Errorf("expected ErrNotEmpty for Manga, got %v", err)
	}

	// Empty directory and file deletion succeed
	if err := svc.Delete("Manga/Berserk"); err != nil {
		t.Errorf("Delete empty dir failed: %v", err)
	}
	if err := svc.Delete("Manga"); err != nil {
		t.Errorf("Delete now-empty dir failed: %v", err)
	}
	if err := svc.Delete("alpha.pdf"); err != nil {
		t.Errorf("Delete file failed: %v", err)
	}

	// Root & tempDir deletion must be rejected
	if err := svc.Delete(""); !errors.Is(err, ErrProtectedPath) {
		t.Errorf("expected ErrProtectedPath for root, got %v", err)
	}
	if err := svc.Delete(".uploads-tmp"); !errors.Is(err, ErrProtectedPath) {
		t.Errorf("expected ErrProtectedPath for tempDir, got %v", err)
	}
}

func TestRenameFileAndDirectory(t *testing.T) {
	svc := newTestService(t, 0)

	if _, err := svc.CreateDir("", "Manga"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveStream("Manga", "vol1.cbz", strings.NewReader("data"), false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveStream("Manga", "vol2.cbz", strings.NewReader("data2"), false); err != nil {
		t.Fatal(err)
	}

	// Rename file within subfolder
	newRel, err := svc.Rename("Manga/vol1.cbz", "Vol 01.cbz")
	if err != nil {
		t.Fatalf("Rename file failed: %v", err)
	}
	if newRel != "Manga/Vol 01.cbz" {
		t.Errorf("newRel = %q, want Manga/Vol 01.cbz", newRel)
	}

	// Disallowed extension on file rename
	if _, err := svc.Rename("Manga/Vol 01.cbz", "Vol 01.txt"); !errors.Is(err, ErrDisallowedExtension) {
		t.Errorf("expected ErrDisallowedExtension, got %v", err)
	}

	// Collision with existing file
	if _, err := svc.Rename("Manga/Vol 01.cbz", "vol2.cbz"); !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("expected ErrAlreadyExists, got %v", err)
	}

	// Invalid name containing path separator
	if _, err := svc.Rename("Manga/Vol 01.cbz", "../evil.cbz"); !errors.Is(err, ErrInvalidName) {
		t.Errorf("expected ErrInvalidName, got %v", err)
	}

	// Rename non-empty directory
	dirRel, err := svc.Rename("Manga", "Comics")
	if err != nil {
		t.Fatalf("Rename dir failed: %v", err)
	}
	if dirRel != "Comics" {
		t.Errorf("dirRel = %q, want Comics", dirRel)
	}
	if _, err := os.Stat(filepath.Join(svc.RootDir(), "Comics", "Vol 01.cbz")); err != nil {
		t.Errorf("expected child book inside renamed dir: %v", err)
	}

	// Protected paths cannot be renamed
	if _, err := svc.Rename("", "newroot"); !errors.Is(err, ErrProtectedPath) {
		t.Errorf("expected ErrProtectedPath for root, got %v", err)
	}
	if _, err := svc.Rename(".uploads-tmp", "other"); !errors.Is(err, ErrProtectedPath) {
		t.Errorf("expected ErrProtectedPath for tempDir, got %v", err)
	}
}

func TestMoveFileAndDirectory(t *testing.T) {
	svc := newTestService(t, 0)

	if _, err := svc.CreateDir("", "Manga"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateDir("Manga", "OnePiece"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateDir("", "Archive"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveStream("", "ch1.cbz", strings.NewReader("c1"), false); err != nil {
		t.Fatal(err)
	}

	// Move file into nested subfolder
	moved, err := svc.Move("ch1.cbz", "Manga/OnePiece")
	if err != nil {
		t.Fatalf("Move into subfolder failed: %v", err)
	}
	if moved != "Manga/OnePiece/ch1.cbz" {
		t.Errorf("moved = %q, want Manga/OnePiece/ch1.cbz", moved)
	}

	// Move file back up to root
	moved, err = svc.Move("Manga/OnePiece/ch1.cbz", "")
	if err != nil {
		t.Fatalf("Move to root failed: %v", err)
	}
	if moved != "ch1.cbz" {
		t.Errorf("moved = %q, want ch1.cbz", moved)
	}

	// Cannot move a directory into itself or its descendant
	if _, err := svc.Move("Manga", "Manga"); !errors.Is(err, ErrMoveIntoSelf) {
		t.Errorf("expected ErrMoveIntoSelf for self move, got %v", err)
	}
	if _, err := svc.Move("Manga", "Manga/OnePiece"); !errors.Is(err, ErrMoveIntoSelf) {
		t.Errorf("expected ErrMoveIntoSelf for descendant move, got %v", err)
	}

	// Move directory into sibling folder
	moved, err = svc.Move("Manga/OnePiece", "Archive")
	if err != nil {
		t.Fatalf("Move dir into sibling failed: %v", err)
	}
	if moved != "Archive/OnePiece" {
		t.Errorf("moved = %q, want Archive/OnePiece", moved)
	}

	// Moving into a non-directory fails
	if _, err := svc.Move("Archive/OnePiece", "ch1.cbz"); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("expected ErrInvalidPath moving into file, got %v", err)
	}

	// Duplicate collision fails
	if _, err := svc.SaveStream("Archive", "ch1.cbz", strings.NewReader("dup"), false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Move("ch1.cbz", "Archive"); !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("expected ErrAlreadyExists on collision, got %v", err)
	}

	// Moving above/outside REPO_DIR must be rejected
	if _, err := svc.Move("ch1.cbz", ".."); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("expected ErrInvalidPath moving to .., got %v", err)
	}
	if _, err := svc.Move("Archive/ch1.cbz", "../../outside"); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("expected ErrInvalidPath escaping root, got %v", err)
	}
}
