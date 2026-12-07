package server

type directoryInvalidator struct {
	invalidate func(fileID uint64, owner DirectoryLeaseOwner)
}

// DirectoryLeaseScope distinguishes servers sharing one memory filesystem.
type DirectoryLeaseScope struct{ _ byte }

// DirectoryLeaseOwner identifies the parent lease a mutation acts through.
// DirectoryID binds the key to the original parent of the open.
type DirectoryLeaseOwner struct {
	Scope       *DirectoryLeaseScope
	ClientGUID  [16]byte
	Key         [16]byte
	DirectoryID uint64
}

// RegisterDirectoryInvalidation registers a lossless listener for changes that
// affect a memory filesystem directory listing. The listener receives the
// directory's file ID during the mutation and must not call the filesystem.
// The returned function removes the listener and waits for callbacks to finish.
func (fs *MemoryFileSystem) RegisterDirectoryInvalidation(invalidate func(fileID uint64, owner DirectoryLeaseOwner)) func() {
	listener := &directoryInvalidator{invalidate: invalidate}
	fs.mutex.Lock()
	if fs.directoryInvalidators == nil {
		fs.directoryInvalidators = make(map[*directoryInvalidator]struct{})
	}
	fs.directoryInvalidators[listener] = struct{}{}
	fs.mutex.Unlock()
	return func() {
		fs.mutex.Lock()
		delete(fs.directoryInvalidators, listener)
		fs.mutex.Unlock()
	}
}

func (fs *MemoryFileSystem) publishChange(path string, action uint32, owner DirectoryLeaseOwner) {
	fs.watches.publish(path, action)
	var changed *memoryEntry
	if action == changeModified {
		changed = fs.entries[path]
	}
	fs.invalidateDirectoryListings(path, changed, owner)
}

// invalidateDirectoryListings runs under the filesystem write lock. Metadata
// changes are visible through all names of a hard-linked file.
func (fs *MemoryFileSystem) invalidateDirectoryListings(path string, changed *memoryEntry, owner DirectoryLeaseOwner) {
	if len(fs.directoryInvalidators) == 0 {
		return
	}
	parent, _ := splitPath(path)
	if directory := fs.entries[parent]; directory != nil {
		// An owner only knows about the change through its own child
		// name. A hard-linked file can change other cached entries too.
		if changed != nil && changed.links > 1 {
			owner = DirectoryLeaseOwner{}
		}
		fs.invalidateDirectory(directory.fileID, owner)
	}
	if changed == nil {
		return
	}
	if changed.isDir {
		fs.invalidateDirectory(changed.fileID, DirectoryLeaseOwner{})
	}
	if changed.links > 1 {
		for alias, entry := range fs.entries {
			if entry == changed {
				if other, _ := splitPath(alias); other != parent {
					fs.invalidateDirectory(fs.entries[other].fileID, DirectoryLeaseOwner{})
				}
			}
		}
	}
}

func (fs *MemoryFileSystem) invalidateDirectory(fileID uint64, owner DirectoryLeaseOwner) {
	if owner.DirectoryID != fileID {
		owner = DirectoryLeaseOwner{}
	}
	for listener := range fs.directoryInvalidators {
		listener.invalidate(fileID, owner)
	}
}

// ForDirectoryLease returns a view that carries a parent lease through
// mutations on its associated open. Ordinary backend callers use the
// original filesystem and invalidate every affected lease.
func (fs *MemoryFileSystem) ForDirectoryLease(owner DirectoryLeaseOwner) FileSystem {
	return &directoryLeaseFileSystem{MemoryFileSystem: fs, owner: owner}
}

type directoryLeaseFileSystem struct {
	*MemoryFileSystem
	owner DirectoryLeaseOwner
}

func (fs *directoryLeaseFileSystem) Open(path string, flags OpenFlags) (File, error) {
	return fs.open(path, flags, fs.owner)
}

func (fs *directoryLeaseFileSystem) SetAttr(path string, attr FileAttr, mask AttrMask) error {
	return fs.setAttr(path, attr, mask, fs.owner)
}

func (fs *directoryLeaseFileSystem) Remove(path string) error {
	return fs.remove(path, fs.owner)
}

func (fs *directoryLeaseFileSystem) Rename(oldPath, newPath string, replace bool) error {
	return fs.rename(oldPath, newPath, replace, fs.owner)
}

func (fs *directoryLeaseFileSystem) Rmdir(path string) error {
	return fs.rmdir(path, fs.owner)
}
