package storage

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

const (
	tempFilePrefix = "upload-"
	copyBufferSize = 32 * 1024 // 32 KiB fixed streaming buffer
)

var (
	ErrInvalidPath         = errors.New("invalid path")
	ErrInvalidName         = errors.New("invalid name")
	ErrDisallowedExtension = errors.New("file type is not allowed")
	ErrFileTooLarge        = errors.New("file exceeds maximum allowed size")
	ErrAlreadyExists       = errors.New("target already exists")
	ErrNotFound            = errors.New("not found")
	ErrNotEmpty            = errors.New("directory is not empty")
	ErrProtectedPath       = errors.New("protected path cannot be modified")
	ErrMoveIntoSelf        = errors.New("cannot move a directory into itself")
)

// Entry represents a single file or subdirectory in the Kavita repository.
type Entry struct {
	Name    string
	RelPath string
	IsDir   bool
	Size    int64
	ModTime time.Time
}

// Service manages safe filesystem operations and disk-buffered streaming uploads.
type Service struct {
	rootDir            string
	tempDir            string
	allowedExtensions  map[string]struct{}
	allowAllExtensions bool
	maxFileSize        int64
}

// New initializes the storage service, ensures rootDir and tempDir exist,
// and cleans up any leftover temporary upload files from previous runs.
func New(rootDir, tempDir string, allowedExts []string, allowAll bool, maxFileSize int64) (*Service, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, fmt.Errorf("resolve root dir: %w", err)
	}
	absTemp, err := filepath.Abs(tempDir)
	if err != nil {
		return nil, fmt.Errorf("resolve temp dir: %w", err)
	}

	if err := os.MkdirAll(absRoot, 0o755); err != nil {
		return nil, fmt.Errorf("create root dir: %w", err)
	}
	if err := os.MkdirAll(absTemp, 0o755); err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}

	canonicalRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return nil, fmt.Errorf("eval symlinks on root dir: %w", err)
	}
	canonicalTemp, err := filepath.EvalSymlinks(absTemp)
	if err != nil {
		return nil, fmt.Errorf("eval symlinks on temp dir: %w", err)
	}

	extMap := make(map[string]struct{}, len(allowedExts))
	for _, ext := range allowedExts {
		ext = strings.ToLower(strings.TrimSpace(ext))
		if ext == "" {
			continue
		}
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		extMap[ext] = struct{}{}
	}

	svc := &Service{
		rootDir:            canonicalRoot,
		tempDir:            canonicalTemp,
		allowedExtensions:  extMap,
		allowAllExtensions: allowAll,
		maxFileSize:        maxFileSize,
	}

	svc.cleanupStaleTempFiles()
	return svc, nil
}

// RootDir returns the canonical repository root path.
func (s *Service) RootDir() string {
	return s.rootDir
}

// TempDir returns the canonical disk buffer directory path.
func (s *Service) TempDir() string {
	return s.tempDir
}

// ResolveSafePath validates a relative path and returns its absolute path inside rootDir.
// It rejects traversal attempts, null bytes, symlink escapes, and access to tempDir.
func (s *Service) ResolveSafePath(relPath string) (string, error) {
	cleanRel, err := normalizeRelPath(relPath)
	if err != nil {
		return "", err
	}

	full := s.rootDir
	if cleanRel != "" {
		full = filepath.Join(s.rootDir, filepath.FromSlash(cleanRel))
	}

	if !isWithin(s.rootDir, full) {
		return "", ErrInvalidPath
	}

	if s.isTempPath(full) {
		return "", ErrProtectedPath
	}

	if err := s.verifySymlinkContainment(full); err != nil {
		return "", err
	}

	return full, nil
}

// List returns the entries inside relDir, with directories listed first.
// sortBy may be "name" or "date" (default "date"); order may be "asc" or "desc".
func (s *Service) List(relDir, sortBy, order string) ([]Entry, error) {
	cleanRel, err := normalizeRelPath(relDir)
	if err != nil {
		return nil, err
	}

	fullDir, err := s.ResolveSafePath(cleanRel)
	if err != nil {
		return nil, err
	}

	info, err := os.Stat(fullDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if !info.IsDir() {
		return nil, ErrInvalidPath
	}

	dirEntries, err := os.ReadDir(fullDir)
	if err != nil {
		return nil, fmt.Errorf("read directory: %w", err)
	}

	entries := make([]Entry, 0, len(dirEntries))
	for _, de := range dirEntries {
		entryFull := filepath.Join(fullDir, de.Name())
		if s.isTempPath(entryFull) {
			continue
		}

		// Skip symlinks pointing outside rootDir for safety.
		if err := s.verifySymlinkContainment(entryFull); err != nil {
			continue
		}

		fi, err := de.Info()
		if err != nil {
			continue
		}

		entryRel := de.Name()
		if cleanRel != "" {
			entryRel = path.Join(cleanRel, de.Name())
		}

		entries = append(entries, Entry{
			Name:    de.Name(),
			RelPath: entryRel,
			IsDir:   fi.IsDir(),
			Size:    fi.Size(),
			ModTime: fi.ModTime(),
		})
	}

	sortEntries(entries, sortBy, order)
	return entries, nil
}

// SaveStream streams r directly to a temporary file on disk using a fixed 32 KiB buffer
// and atomically moves it into relDir/filename upon completion.
func (s *Service) SaveStream(relDir, rawFilename string, r io.Reader, overwrite bool) (Entry, error) {
	cleanRel, err := normalizeRelPath(relDir)
	if err != nil {
		return Entry{}, err
	}

	targetDir, err := s.ResolveSafePath(cleanRel)
	if err != nil {
		return Entry{}, err
	}

	dirInfo, err := os.Stat(targetDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Entry{}, ErrNotFound
		}
		return Entry{}, err
	}
	if !dirInfo.IsDir() {
		return Entry{}, ErrInvalidPath
	}

	filename, err := sanitizeFilename(rawFilename)
	if err != nil {
		return Entry{}, err
	}

	if !s.isAllowedExtension(filename) {
		return Entry{}, fmt.Errorf("%w: %s", ErrDisallowedExtension, filepath.Ext(filename))
	}

	entryRel := filename
	if cleanRel != "" {
		entryRel = path.Join(cleanRel, filename)
	}

	targetPath, err := s.ResolveSafePath(entryRel)
	if err != nil {
		return Entry{}, err
	}

	// Fast-fail before streaming if target is a directory or already exists (when !overwrite).
	if fi, err := os.Lstat(targetPath); err == nil {
		if fi.IsDir() {
			return Entry{}, ErrAlreadyExists
		}
		if !overwrite {
			return Entry{}, ErrAlreadyExists
		}
	}

	tmpFile, err := os.CreateTemp(s.tempDir, tempFilePrefix+"*")
	if err != nil {
		return Entry{}, fmt.Errorf("create temp upload file: %w", err)
	}
	tmpPath := tmpFile.Name()

	committed := false
	defer func() {
		_ = tmpFile.Close()
		if !committed {
			_ = os.Remove(tmpPath)
		}
	}()

	src := r
	if s.maxFileSize > 0 {
		src = io.LimitReader(r, s.maxFileSize+1)
	}

	buf := make([]byte, copyBufferSize)
	written, err := io.CopyBuffer(tmpFile, src, buf)
	if err != nil {
		return Entry{}, fmt.Errorf("stream upload to disk: %w", err)
	}
	if s.maxFileSize > 0 && written > s.maxFileSize {
		return Entry{}, ErrFileTooLarge
	}

	if err := tmpFile.Sync(); err != nil {
		return Entry{}, fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return Entry{}, fmt.Errorf("close temp file: %w", err)
	}
	// Make uploaded books world-readable (0644) so Kavita can scan them across container UIDs.
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return Entry{}, fmt.Errorf("chmod temp file: %w", err)
	}

	if err := moveFile(tmpPath, targetPath, overwrite); err != nil {
		return Entry{}, err
	}
	committed = true

	fi, err := os.Stat(targetPath)
	if err != nil {
		return Entry{}, fmt.Errorf("stat saved file: %w", err)
	}

	return Entry{
		Name:    filename,
		RelPath: entryRel,
		IsDir:   false,
		Size:    fi.Size(),
		ModTime: fi.ModTime(),
	}, nil
}

// CreateDir creates a single subdirectory named rawName inside relParent.
func (s *Service) CreateDir(relParent, rawName string) (string, error) {
	cleanParent, err := normalizeRelPath(relParent)
	if err != nil {
		return "", err
	}

	parentFull, err := s.ResolveSafePath(cleanParent)
	if err != nil {
		return "", err
	}
	parentInfo, err := os.Stat(parentFull)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", ErrNotFound
		}
		return "", err
	}
	if !parentInfo.IsDir() {
		return "", ErrInvalidPath
	}

	name, err := sanitizeSingleName(rawName)
	if err != nil {
		return "", err
	}

	entryRel := name
	if cleanParent != "" {
		entryRel = path.Join(cleanParent, name)
	}

	targetPath, err := s.ResolveSafePath(entryRel)
	if err != nil {
		return "", err
	}

	if err := os.Mkdir(targetPath, 0o755); err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", ErrAlreadyExists
		}
		return "", fmt.Errorf("create directory: %w", err)
	}

	return entryRel, nil
}

// Delete removes a file or an empty subdirectory at relPath.
func (s *Service) Delete(relPath string) error {
	cleanRel, err := normalizeRelPath(relPath)
	if err != nil {
		return err
	}
	if cleanRel == "" {
		return ErrProtectedPath
	}

	targetPath, err := s.ResolveSafePath(cleanRel)
	if err != nil {
		return err
	}

	fi, err := os.Lstat(targetPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}

	if fi.IsDir() {
		children, err := os.ReadDir(targetPath)
		if err != nil {
			return fmt.Errorf("inspect directory before delete: %w", err)
		}
		if len(children) > 0 {
			return ErrNotEmpty
		}
	}

	if err := os.Remove(targetPath); err != nil {
		return fmt.Errorf("remove entry: %w", err)
	}
	return nil
}

// Rename renames a file or directory at relPath to rawNewName within the same parent directory.
// File renames must keep an allowed extension.
func (s *Service) Rename(relPath, rawNewName string) (string, error) {
	cleanRel, err := normalizeRelPath(relPath)
	if err != nil {
		return "", err
	}
	if cleanRel == "" {
		return "", ErrProtectedPath
	}

	srcPath, err := s.ResolveSafePath(cleanRel)
	if err != nil {
		return "", err
	}

	fi, err := os.Lstat(srcPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", ErrNotFound
		}
		return "", err
	}

	newName, err := sanitizeSingleName(rawNewName)
	if err != nil {
		return "", err
	}

	if !fi.IsDir() && !s.isAllowedExtension(newName) {
		return "", fmt.Errorf("%w: %s", ErrDisallowedExtension, filepath.Ext(newName))
	}

	parentRel := path.Dir(cleanRel)
	if parentRel == "." {
		parentRel = ""
	}

	newRel := newName
	if parentRel != "" {
		newRel = path.Join(parentRel, newName)
	}
	if newRel == cleanRel {
		return newRel, nil
	}

	dstPath, err := s.ResolveSafePath(newRel)
	if err != nil {
		return "", err
	}

	if _, err := os.Lstat(dstPath); err == nil {
		return "", ErrAlreadyExists
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	if err := os.Rename(srcPath, dstPath); err != nil {
		return "", fmt.Errorf("rename entry: %w", err)
	}
	return newRel, nil
}

// Move moves a file or directory at srcRel into the existing directory dstDirRel
// (an empty dstDirRel moves the entry into the repository root).
func (s *Service) Move(srcRel, dstDirRel string) (string, error) {
	cleanSrc, err := normalizeRelPath(srcRel)
	if err != nil {
		return "", err
	}
	if cleanSrc == "" {
		return "", ErrProtectedPath
	}

	cleanDstDir, err := normalizeRelPath(dstDirRel)
	if err != nil {
		return "", err
	}

	srcPath, err := s.ResolveSafePath(cleanSrc)
	if err != nil {
		return "", err
	}
	dstDirPath, err := s.ResolveSafePath(cleanDstDir)
	if err != nil {
		return "", err
	}

	srcInfo, err := os.Lstat(srcPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", ErrNotFound
		}
		return "", err
	}

	dstDirInfo, err := os.Stat(dstDirPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", ErrNotFound
		}
		return "", err
	}
	if !dstDirInfo.IsDir() {
		return "", ErrInvalidPath
	}

	if srcInfo.IsDir() && isWithin(srcPath, dstDirPath) {
		return "", ErrMoveIntoSelf
	}

	baseName := path.Base(cleanSrc)
	dstRel := baseName
	if cleanDstDir != "" {
		dstRel = path.Join(cleanDstDir, baseName)
	}
	if dstRel == cleanSrc {
		return dstRel, nil
	}

	dstPath, err := s.ResolveSafePath(dstRel)
	if err != nil {
		return "", err
	}

	if _, err := os.Lstat(dstPath); err == nil {
		return "", ErrAlreadyExists
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	if err := os.Rename(srcPath, dstPath); err != nil {
		return "", fmt.Errorf("move entry: %w", err)
	}
	return dstRel, nil
}

func (s *Service) isAllowedExtension(filename string) bool {
	if s.allowAllExtensions {
		return true
	}
	ext := strings.ToLower(filepath.Ext(filename))
	if ext == "" {
		return false
	}
	_, ok := s.allowedExtensions[ext]
	return ok
}

func (s *Service) isTempPath(absPath string) bool {
	return isWithin(s.tempDir, absPath)
}

func (s *Service) verifySymlinkContainment(full string) error {
	// Walk up to the deepest existing path component and resolve symlinks.
	cur := full
	for {
		_, err := os.Lstat(cur)
		if err == nil {
			resolved, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				return ErrInvalidPath
			}
			if !isWithin(s.rootDir, resolved) {
				return ErrInvalidPath
			}
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ErrInvalidPath
		}
		cur = parent
	}
}

func (s *Service) cleanupStaleTempFiles() {
	entries, err := os.ReadDir(s.tempDir)
	if err != nil {
		return
	}
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		if strings.HasPrefix(de.Name(), tempFilePrefix) {
			_ = os.Remove(filepath.Join(s.tempDir, de.Name()))
		}
	}
}

func normalizeRelPath(rel string) (string, error) {
	if strings.ContainsRune(rel, 0) {
		return "", ErrInvalidPath
	}
	rel = strings.TrimSpace(rel)
	if rel == "" || rel == "." {
		return "", nil
	}
	if strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "\\") {
		return "", ErrInvalidPath
	}

	slashed := strings.ReplaceAll(rel, "\\", "/")
	for _, seg := range strings.Split(slashed, "/") {
		if seg == ".." {
			return "", ErrInvalidPath
		}
	}

	cleaned := path.Clean(slashed)
	if cleaned == "." {
		return "", nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", ErrInvalidPath
	}
	return cleaned, nil
}

func sanitizeFilename(raw string) (string, error) {
	if strings.ContainsRune(raw, 0) {
		return "", ErrInvalidName
	}
	normalized := strings.ReplaceAll(raw, "\\", "/")
	base := strings.TrimSpace(path.Base(normalized))
	return sanitizeSingleName(base)
}

func sanitizeSingleName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" || name == "." || name == ".." {
		return "", ErrInvalidName
	}
	if strings.ContainsAny(name, "/\\") {
		return "", ErrInvalidName
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", ErrInvalidName
		}
	}
	return name, nil
}

func isWithin(base, target string) bool {
	base = filepath.Clean(base)
	target = filepath.Clean(target)
	if target == base {
		return true
	}
	return strings.HasPrefix(target, base+string(os.PathSeparator))
}

func sortEntries(entries []Entry, sortBy, order string) {
	if sortBy != "name" && sortBy != "date" {
		sortBy = "date"
	}
	if order != "asc" && order != "desc" {
		if sortBy == "name" {
			order = "asc"
		} else {
			order = "desc"
		}
	}

	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		// Always list directories before files.
		if a.IsDir != b.IsDir {
			return a.IsDir
		}

		var less bool
		if sortBy == "name" {
			la, lb := strings.ToLower(a.Name), strings.ToLower(b.Name)
			if la != lb {
				less = la < lb
			} else {
				less = a.Name < b.Name
			}
		} else {
			if !a.ModTime.Equal(b.ModTime) {
				less = a.ModTime.Before(b.ModTime)
			} else {
				less = strings.ToLower(a.Name) < strings.ToLower(b.Name)
			}
		}

		if order == "desc" {
			return !less
		}
		return less
	})
}

func moveFile(src, dst string, overwrite bool) error {
	if !overwrite {
		// Atomic no-clobber link on POSIX filesystems.
		err := os.Link(src, dst)
		if err == nil {
			_ = os.Remove(src)
			return nil
		}
		if errors.Is(err, os.ErrExist) {
			return ErrAlreadyExists
		}
		if !isCrossDeviceErr(err) {
			// Fall back to stat + rename for filesystems without hardlink support.
			if _, statErr := os.Lstat(dst); statErr == nil {
				return ErrAlreadyExists
			}
			if renameErr := os.Rename(src, dst); renameErr == nil {
				return nil
			} else if !isCrossDeviceErr(renameErr) {
				return fmt.Errorf("move uploaded file: %w", renameErr)
			}
		}
		return crossDeviceMove(src, dst, false)
	}

	if err := os.Rename(src, dst); err != nil {
		if isCrossDeviceErr(err) {
			return crossDeviceMove(src, dst, true)
		}
		return fmt.Errorf("move uploaded file: %w", err)
	}
	return nil
}

func isCrossDeviceErr(err error) bool {
	return errors.Is(err, syscall.EXDEV)
}

func crossDeviceMove(src, dst string, overwrite bool) error {
	if !overwrite {
		if _, err := os.Lstat(dst); err == nil {
			return ErrAlreadyExists
		}
	}

	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open temp file for cross-device move: %w", err)
	}
	defer func() { _ = in.Close() }()

	stageFile, err := os.CreateTemp(filepath.Dir(dst), "."+tempFilePrefix+"*")
	if err != nil {
		return fmt.Errorf("create staging file in target dir: %w", err)
	}
	stagePath := stageFile.Name()
	committed := false
	defer func() {
		_ = stageFile.Close()
		if !committed {
			_ = os.Remove(stagePath)
		}
	}()

	buf := make([]byte, copyBufferSize)
	if _, err := io.CopyBuffer(stageFile, in, buf); err != nil {
		return fmt.Errorf("copy across filesystems: %w", err)
	}
	if err := stageFile.Sync(); err != nil {
		return err
	}
	if err := stageFile.Close(); err != nil {
		return err
	}
	if err := os.Chmod(stagePath, 0o644); err != nil {
		return err
	}

	if err := os.Rename(stagePath, dst); err != nil {
		return fmt.Errorf("finalize cross-device move: %w", err)
	}
	committed = true
	_ = os.Remove(src)
	return nil
}
