//go:build linux || windows

package server

import (
	"errors"
	"os"
	"path/filepath"
)

// NormalizedName queries filenames of the held object and share root. Only a
// relative path that still opens the same object beneath that root is returned.
func (fs *LocalFileSystem) NormalizedName(_ string, file File) (string, error) {
	local, ok := file.(*localFile)
	if !ok || local.fs != fs {
		return "", errors.ErrUnsupported
	}
	handle := local.file
	if local.directory {
		handle = local.directoryHandle
	}
	if handle == nil {
		return "", errors.ErrUnsupported
	}
	return fs.normalizedRelativeName(handle)
}

// DirectoryEntryPath resolves the parent through the share root and preserves
// the terminal name. The final symlink or hard link is a distinct entry, even
// when another name resolves to the same file.
func (fs *LocalFileSystem) DirectoryEntryPath(path string) (string, error) {
	parent, name := splitPath(path)
	if parent == "" {
		return path, nil
	}
	directory, err := fs.rootDir.OpenRoot(rel(parent))
	if err != nil {
		return "", translate(err)
	}
	defer directory.Close()
	handle, err := directory.Open(".")
	if err != nil {
		return "", translate(err)
	}
	defer handle.Close()
	parent, err = fs.normalizedRelativeName(handle)
	if err != nil {
		return "", err
	}
	return joinPath(parent, name), nil
}

// DirectoryRootPath returns the native name of the held share root.
func (fs *LocalFileSystem) DirectoryRootPath() (string, error) {
	root, err := fs.rootDir.Open(".")
	if err != nil {
		return "", translate(err)
	}
	defer root.Close()
	return normalizedHostName(root)
}

func (fs *LocalFileSystem) normalizedRelativeName(handle *os.File) (string, error) {
	held, err := handle.Stat()
	if err != nil {
		return "", translate(err)
	}
	rootName, err := fs.DirectoryRootPath()
	if err != nil {
		return "", err
	}
	openName, err := normalizedHostName(handle)
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(rootName, openName)
	if err != nil || !filepath.IsLocal(relative) {
		return "", errors.ErrUnsupported
	}
	named, err := fs.rootDir.Stat(relative)
	if err != nil {
		return "", translate(err)
	}
	if !os.SameFile(held, named) {
		return "", ErrNotFound
	}
	if relative == "." {
		return "", nil
	}
	return filepath.ToSlash(relative), nil
}
