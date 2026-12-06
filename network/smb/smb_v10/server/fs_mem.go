package server

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/informationlevels"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/types"
	"github.com/TheManticoreProject/Manticore/windows/filesystem"
)

// MemoryFileSystem is a FileSystem held entirely in memory.
//
// It exists for two reasons. Tests get a backend with no disk and no cleanup, so
// a file-service test is about the protocol rather than about a temporary
// directory. And a caller can serve a share that touches no storage at all —
// useful when the point is to look like a file server rather than to be one.
//
// It is safe for concurrent use.
type MemoryFileSystem struct {
	mutex sync.RWMutex

	// entries holds every file and directory by its resolved path. The share root
	// is the empty path and is always present.
	entries map[string]*memoryEntry

	// nextFileID is the last file ID assigned, guarded by mutex.
	nextFileID uint64

	// volume describes the storage reported to a client. Its TotalBytes is also
	// the most file data the file system holds, all files together.
	volume VolumeInfo

	// used is the number of file-data bytes held, counting an entry once however
	// many names it has. It is kept under the lock above.
	used int64

	// watches are the change notifications registered on this file system, for
	// NT_TRANSACT_NOTIFY_CHANGE.
	//
	// A publish happens while a mutation still holds the lock above. That is
	// deliberate: the registry has its own lock and its sends never block, so the
	// order is always this lock then the registry's, and there is no inversion to
	// deadlock on.
	watches watchRegistry

	directoryInvalidators map[*directoryInvalidator]struct{}
}

// memoryEntry is one file or directory.
type memoryEntry struct {
	fileID uint64
	name   string
	isDir  bool
	data   []byte

	// links is the number of names the entry is reachable by. Its data is
	// released from the volume's usage when the last one goes, and a handle
	// still open on it fails from then on.
	links int

	readOnly bool
	hidden   bool
	system   bool
	created  time.Time
	accessed time.Time
	modified time.Time
	changed  time.Time
}

// NewMemoryFileSystem creates an empty in-memory file system.
//
// Parameters:
//   - label: the volume label reported to a client
//
// Returns:
//   - The file system, containing only its root
func NewMemoryFileSystem(label string) *MemoryFileSystem {
	now := time.Now().UTC()
	// A random serial per instance, like a volume serial assigned at format time.
	// A fixed constant here was a standalone Manticore fingerprint. The random
	// source rarely fails; a time-derived value keeps the serial non-constant if
	// it does.
	serial, err := randomUint32()
	if err != nil {
		serial = uint32(now.UnixNano())
	}
	return &MemoryFileSystem{
		entries: map[string]*memoryEntry{
			"": {fileID: 1, isDir: true, links: 1, created: now, accessed: now, modified: now, changed: now},
		},
		nextFileID: 1,
		volume: VolumeInfo{
			Label:                    label,
			FileSystemName:           "exFAT",
			SerialNumber:             serial,
			CreationTime:             now,
			TotalBytes:               1 << 30,
			FreeBytes:                1 << 30,
			SectorsPerAllocationUnit: defaultSectorsPerAllocationUnit,
			BytesPerSector:           defaultBytesPerSector,
		},
	}
}

// AddFile seeds a file, creating the directories above it. It is for a caller
// setting up a share before serving it, and for tests.
//
// Parameters:
//   - path: the share-relative path, slash separated
//   - contents: the file's contents
//
// Returns:
//   - An error if the path is unusable
func (fs *MemoryFileSystem) AddFile(path string, contents []byte) error {
	resolved, err := resolvePath(path)
	if err != nil {
		return err
	}
	if resolved == "" {
		return fmt.Errorf("cannot add a file at the share root")
	}

	fs.mutex.Lock()
	defer fs.mutex.Unlock()

	if err := fs.ensureParents(resolved); err != nil {
		return err
	}

	held, exists := fs.entries[resolved]
	// Dropping a directory's entry would orphan its children, whose data would
	// stay counted against the volume with no name to free it by.
	if exists && held.isDir {
		return ErrIsDirectory
	}
	// A file added over an existing one replaces it, so the old one's data no
	// longer counts against the room for the new one.
	room := fs.volume.TotalBytes - fs.used
	if exists && held.links == 1 {
		room += int64(len(held.data))
	}
	if int64(len(contents)) > room {
		return ErrDiskFull
	}
	if exists {
		fs.dropName(resolved)
	}

	now := time.Now().UTC()
	_, name := splitPath(resolved)
	stored := make([]byte, len(contents))
	copy(stored, contents)
	fs.entries[resolved] = &memoryEntry{
		fileID: fs.allocateFileID(), name: name, data: stored, links: 1,
		created: now, accessed: now, modified: now, changed: now,
	}
	fs.used += int64(len(stored))
	// Published like any other addition. This is a setup helper, but a caller
	// that adds a file to a share a client is already watching has changed the
	// share, and a watch that heard about a create through Open but not through
	// here would be reporting on how the file arrived rather than on the file.
	fs.publishChange(resolved, changeAdded, DirectoryLeaseOwner{})
	return nil
}

// AddDirectory seeds a directory, creating the directories above it.
func (fs *MemoryFileSystem) AddDirectory(path string) error {
	resolved, err := resolvePath(path)
	if err != nil {
		return err
	}
	if resolved == "" {
		return nil
	}

	fs.mutex.Lock()
	defer fs.mutex.Unlock()

	if err := fs.ensureParents(resolved); err != nil {
		return err
	}
	// Seeding a directory that already exists changes nothing. Seeding one over
	// a file would leave the file's data counted with no name to free it by.
	if held, ok := fs.entries[resolved]; ok {
		if held.isDir {
			return nil
		}
		return ErrExists
	}
	return fs.makeDirectory(resolved)
}

// ensureParents creates every missing directory above a path. The caller holds
// the lock.
func (fs *MemoryFileSystem) ensureParents(path string) error {
	parent, _ := splitPath(path)
	if parent == "" {
		return nil
	}

	built := ""
	for _, element := range strings.Split(parent, "/") {
		built = joinPath(built, element)
		if existing, ok := fs.entries[built]; ok {
			if !existing.isDir {
				return fmt.Errorf("%q is a file, so it cannot hold %q: %w", built, path, ErrNotDirectory)
			}
			continue
		}
		if err := fs.makeDirectory(built); err != nil {
			return err
		}
	}
	return nil
}

// makeDirectory records a directory. The caller holds the lock.
func (fs *MemoryFileSystem) makeDirectory(path string) error {
	now := time.Now().UTC()
	_, name := splitPath(path)
	fs.entries[path] = &memoryEntry{
		fileID: fs.allocateFileID(), name: name, isDir: true, links: 1,
		created: now, accessed: now, modified: now, changed: now,
	}
	fs.publishChange(path, changeAdded, DirectoryLeaseOwner{})
	return nil
}

// allocateFileID assigns an ID to a new entry. The caller holds the lock.
func (fs *MemoryFileSystem) allocateFileID() uint64 {
	fs.nextFileID++
	return fs.nextFileID
}

// entryAttr renders an entry. The caller holds the lock.
func (fs *MemoryFileSystem) entryAttr(e *memoryEntry) FileAttr {
	return FileAttr{
		Name:           e.name,
		IsDir:          e.isDir,
		FileID:         e.fileID,
		VolumeID:       uint64(fs.volume.SerialNumber),
		Size:           int64(len(e.data)),
		AllocationSize: roundFileAllocation(int64(len(e.data))),
		ReadOnly:       e.readOnly,
		Hidden:         e.hidden,
		System:         e.system,
		Created:        e.created,
		Accessed:       e.accessed,
		Modified:       e.modified,
		Changed:        e.changed,
	}
}

// Open opens or creates a file.
func (fs *MemoryFileSystem) Open(path string, flags OpenFlags) (File, error) {
	return fs.open(path, flags, DirectoryLeaseOwner{})
}

func (fs *MemoryFileSystem) open(path string, flags OpenFlags, owner DirectoryLeaseOwner) (File, error) {
	fs.mutex.Lock()
	defer fs.mutex.Unlock()

	entry, exists := fs.entries[path]

	switch {
	case exists && flags.CreateNew:
		return nil, ErrExists
	case !exists && !flags.Create:
		return nil, ErrNotFound
	}

	if exists {
		if entry.isDir && flags.NonDirectory {
			return nil, ErrIsDirectory
		}
		if !entry.isDir && flags.Directory {
			return nil, ErrNotDirectory
		}
		// A file carrying the read-only attribute refuses an open for writing
		// and an overwrite with STATUS_ACCESS_DENIED, [MS-FSA] section
		// 2.1.5.1.2.1. The truncate is checked too: an overwrite asking only
		// for read access emptied the file below.
		if (flags.Write || flags.Truncate) && entry.readOnly && !entry.isDir {
			return nil, ErrAccessDenied
		}
		if flags.Truncate && !entry.isDir {
			fs.used -= int64(len(entry.data))
			entry.data = nil
			entry.modified = time.Now().UTC()
			fs.invalidateDirectoryListings(path, entry, owner)
		}
		return &memoryFile{fs: fs, path: path, held: entry, owner: owner}, nil
	}

	// Creating: published below, once the entry is in place.
	//
	// The parent has to exist: a create does not build a tree.
	parent, name := splitPath(path)
	if parent != "" {
		holder, ok := fs.entries[parent]
		if !ok {
			return nil, ErrNotFound
		}
		if !holder.isDir {
			return nil, ErrNotDirectory
		}
	}

	now := time.Now().UTC()
	created := &memoryEntry{
		fileID: fs.allocateFileID(), name: name, isDir: flags.Directory, links: 1,
		created: now, accessed: now, modified: now, changed: now,
	}
	fs.entries[path] = created
	fs.publishChange(path, changeAdded, owner)
	return &memoryFile{fs: fs, path: path, held: created, owner: owner}, nil
}

// Link gives an existing entry a second name.
//
// The two names share one *memoryEntry, which is what makes this a link rather
// than a copy: a write through either name is visible through both, and removing
// one leaves the other working.
//
// Parameters:
//   - existing: the entry to link to
//   - target: the new name
//
// Returns:
//   - An error if either path is unusable
func (fs *MemoryFileSystem) Link(existing, target string) error {
	fs.mutex.Lock()
	defer fs.mutex.Unlock()

	entry, present := fs.entries[existing]
	if !present {
		return ErrNotFound
	}
	if entry.isDir {
		return ErrIsDirectory
	}
	if _, taken := fs.entries[target]; taken {
		return ErrExists
	}

	// The parent has to exist, as it does for a create: a link does not build a
	// tree.
	parent, _ := splitPath(target)
	if parent != "" {
		holder, ok := fs.entries[parent]
		if !ok {
			return ErrNotFound
		}
		if !holder.isDir {
			return ErrNotDirectory
		}
	}

	fs.entries[target] = entry
	entry.links++
	fs.invalidateDirectoryListings(target, nil, DirectoryLeaseOwner{})
	return nil
}

// Stat describes a path.
func (fs *MemoryFileSystem) Stat(path string) (FileAttr, error) {
	fs.mutex.RLock()
	defer fs.mutex.RUnlock()

	entry, ok := fs.entries[path]
	if !ok {
		return FileAttr{}, ErrNotFound
	}
	return fs.entryAttr(entry), nil
}

// SetAttr applies the selected fields.
func (fs *MemoryFileSystem) SetAttr(path string, attr FileAttr, mask AttrMask) error {
	return fs.setAttr(path, attr, mask, DirectoryLeaseOwner{})
}

func (fs *MemoryFileSystem) setAttr(path string, attr FileAttr, mask AttrMask, owner DirectoryLeaseOwner) error {
	fs.mutex.Lock()
	defer fs.mutex.Unlock()

	entry, ok := fs.entries[path]
	if !ok {
		return ErrNotFound
	}

	if mask.Size && !entry.isDir {
		if err := fs.resize(entry, attr.Size); err != nil {
			return err
		}
	}
	if mask.ReadOnly {
		entry.readOnly = attr.ReadOnly
	}
	if mask.Hidden {
		entry.hidden = attr.Hidden
	}
	if mask.System {
		entry.system = attr.System
	}
	if mask.Created {
		entry.created = attr.Created
	}
	if mask.Accessed {
		entry.accessed = attr.Accessed
	}
	if mask.Modified {
		entry.modified = attr.Modified
	}
	if mask.Changed {
		entry.changed = attr.Changed
	}
	fs.publishChange(path, changeModified, owner)
	return nil
}

// maxSize is the largest entry may grow to: its current size plus what the
// volume has left. File data is held in memory, so without a ceiling a request
// naming a far end of file or a far offset, or a few files each grown to the
// volume's size, would have the server try to allocate that much and die. The
// caller holds the lock.
func (fs *MemoryFileSystem) maxSize(entry *memoryEntry) int64 {
	return fs.volume.TotalBytes - fs.used + int64(len(entry.data))
}

// setData replaces an entry's contents, keeping the volume's usage in step. The
// caller holds the lock and has checked the new size against maxSize.
func (fs *MemoryFileSystem) setData(entry *memoryEntry, data []byte) {
	fs.used += int64(len(data)) - int64(len(entry.data))
	entry.data = data
}

// dropName removes one name of an entry, releasing its data from the volume's
// usage if that was the last name. The caller holds the lock.
func (fs *MemoryFileSystem) dropName(path string) {
	entry, ok := fs.entries[path]
	if !ok {
		return
	}
	delete(fs.entries, path)
	entry.links--
	if entry.links <= 0 {
		fs.used -= int64(len(entry.data))
	}
}

// resize grows or shrinks an entry's contents. The caller holds the lock.
//
// It fails with ErrDiskFull, leaving the entry alone, if the volume has no room
// for the growth.
func (fs *MemoryFileSystem) resize(entry *memoryEntry, size int64) error {
	switch {
	case size < 0:
		return nil
	case size > fs.maxSize(entry):
		return ErrDiskFull
	case size <= int64(len(entry.data)):
		fs.setData(entry, entry.data[:size])
	default:
		grown := make([]byte, size)
		copy(grown, entry.data)
		fs.setData(entry, grown)
	}
	entry.modified = time.Now().UTC()
	return nil
}

// Remove deletes a file.
func (fs *MemoryFileSystem) Remove(path string) error {
	return fs.remove(path, DirectoryLeaseOwner{})
}

func (fs *MemoryFileSystem) remove(path string, owner DirectoryLeaseOwner) error {
	fs.mutex.Lock()
	defer fs.mutex.Unlock()

	entry, ok := fs.entries[path]
	if !ok {
		return ErrNotFound
	}
	if entry.isDir {
		return ErrIsDirectory
	}
	if entry.readOnly {
		return ErrCannotDelete
	}
	fs.dropName(path)
	fs.publishChange(path, changeRemoved, owner)
	return nil
}

// Rename moves a file or directory, and everything beneath a directory with it.
func (fs *MemoryFileSystem) Rename(oldPath, newPath string, replace bool) error {
	return fs.rename(oldPath, newPath, replace, DirectoryLeaseOwner{})
}

func (fs *MemoryFileSystem) rename(oldPath, newPath string, replace bool, owner DirectoryLeaseOwner) error {
	fs.mutex.Lock()
	defer fs.mutex.Unlock()

	entry, ok := fs.entries[oldPath]
	if !ok {
		return ErrNotFound
	}
	// Renaming an entry onto its own name changes nothing; going on would drop
	// the name as the replaced target and then delete it as the source.
	if oldPath == newPath {
		return nil
	}
	// A directory moved beneath itself would lose its parent chain: the move
	// cuts it off from the tree, and its data would stay counted against the
	// volume with no name left to free it through.
	if entry.isDir && isBeneath(newPath, oldPath) {
		return ErrAccessDenied
	}
	if target, taken := fs.entries[newPath]; taken {
		if !replace {
			return ErrExists
		}
		// Replacing a directory would drop only its own entry and orphan its
		// children, whose bytes would stay counted against the volume.
		if target.isDir {
			return ErrAccessDenied
		}
		fs.dropName(newPath)
	}

	// The destination's parent has to exist, or the entry would be unreachable.
	if parent, _ := splitPath(newPath); parent != "" {
		holder, ok := fs.entries[parent]
		if !ok {
			return ErrNotFound
		}
		if !holder.isDir {
			return ErrNotDirectory
		}
	}

	// Move the entry, then everything beneath it if it is a directory. Collected
	// first, because the map is being written while it is walked.
	_, newName := splitPath(newPath)
	entry.name = newName
	fs.entries[newPath] = entry
	delete(fs.entries, oldPath)

	// A rename is two notifications, and the pair is what tells a client the
	// entry moved rather than that one vanished and an unrelated one appeared.
	fs.publishChange(oldPath, uint32(filesystem.FileActionRenamedOldName), owner)
	// The invalidator checks the original directory ID. A different
	// destination directory never inherits the source parent's lease key.
	fs.publishChange(newPath, uint32(filesystem.FileActionRenamedNewName), owner)

	if !entry.isDir {
		return nil
	}
	fs.invalidateDirectory(entry.fileID, DirectoryLeaseOwner{})
	prefix := oldPath + "/"
	moved := map[string]*memoryEntry{}
	for path, held := range fs.entries {
		if strings.HasPrefix(path, prefix) {
			moved[newPath+"/"+strings.TrimPrefix(path, prefix)] = held
		}
	}
	for path := range fs.entries {
		if strings.HasPrefix(path, prefix) {
			delete(fs.entries, path)
		}
	}
	for path, held := range moved {
		fs.entries[path] = held
		if held.isDir {
			fs.invalidateDirectory(held.fileID, DirectoryLeaseOwner{})
		}
	}
	return nil
}

// Mkdir creates a directory.
func (fs *MemoryFileSystem) Mkdir(path string) error {
	fs.mutex.Lock()
	defer fs.mutex.Unlock()

	if _, taken := fs.entries[path]; taken {
		return ErrExists
	}
	if parent, _ := splitPath(path); parent != "" {
		holder, ok := fs.entries[parent]
		if !ok {
			return ErrNotFound
		}
		if !holder.isDir {
			return ErrNotDirectory
		}
	}
	// makeDirectory publishes the addition, so nothing more is needed here.
	return fs.makeDirectory(path)
}

// Rmdir removes an empty directory.
func (fs *MemoryFileSystem) Rmdir(path string) error {
	return fs.rmdir(path, DirectoryLeaseOwner{})
}

func (fs *MemoryFileSystem) rmdir(path string, owner DirectoryLeaseOwner) error {
	fs.mutex.Lock()
	defer fs.mutex.Unlock()

	entry, ok := fs.entries[path]
	if !ok {
		return ErrNotFound
	}
	if !entry.isDir {
		return ErrNotDirectory
	}
	if path == "" {
		return ErrAccessDenied
	}

	prefix := path + "/"
	for held := range fs.entries {
		if strings.HasPrefix(held, prefix) {
			return ErrNotEmpty
		}
	}
	delete(fs.entries, path)
	entry.links--
	fs.publishChange(path, changeRemoved, owner)
	fs.invalidateDirectory(entry.fileID, DirectoryLeaseOwner{})
	return nil
}

// ReadDir lists the immediate children of a directory that match pattern.
func (fs *MemoryFileSystem) ReadDir(path, pattern string) ([]DirEntry, error) {
	fs.mutex.RLock()
	defer fs.mutex.RUnlock()

	holder, ok := fs.entries[path]
	if !ok {
		return nil, ErrNotFound
	}
	if !holder.isDir {
		return nil, ErrNotDirectory
	}

	prefix := ""
	if path != "" {
		prefix = path + "/"
	}

	listed := []DirEntry{}
	for held, entry := range fs.entries {
		if held == path || !strings.HasPrefix(held, prefix) {
			continue
		}
		// Immediate children only.
		name := strings.TrimPrefix(held, prefix)
		if strings.Contains(name, "/") {
			continue
		}
		if !matchPattern(pattern, name) {
			continue
		}
		attr := fs.entryAttr(entry)
		attr.Name = name
		listed = append(listed, DirEntry{Attr: attr})
	}

	// A stable order, since a map has none and a client enumerating twice should
	// see the same thing.
	sort.Slice(listed, func(i, j int) bool { return listed[i].Attr.Name < listed[j].Attr.Name })
	return listed, nil
}

// VolumeInfo describes the storage.
func (fs *MemoryFileSystem) VolumeInfo() (VolumeInfo, error) {
	fs.mutex.RLock()
	defer fs.mutex.RUnlock()
	volume := fs.volume
	volume.FreeBytes = volume.TotalBytes - fs.used
	return volume, nil
}

// memoryFile is an open handle onto a MemoryFileSystem entry. It holds the entry
// rather than the path, so it follows the file through a rename, as a handle on a
// real file system does, and never reaches a different file later created at the
// name it was opened with. Once the entry has lost its last name it fails, so
// nothing is written to data the volume no longer counts.
type memoryFile struct {
	fs    *MemoryFileSystem
	held  *memoryEntry
	owner DirectoryLeaseOwner

	// path is a name of the entry, last seen when the handle published a
	// change. It is only read and updated under the file system's write lock.
	path string

	closed bool
}

// NormalizedName verifies the tracked name still refers to this open's entry.
// The memory filesystem's keys preserve the exact name on each hard link.
func (fs *MemoryFileSystem) NormalizedName(path string, file File) (string, error) {
	memory, ok := file.(*memoryFile)
	if !ok || memory.fs != fs {
		return "", errors.ErrUnsupported
	}
	fs.mutex.RLock()
	defer fs.mutex.RUnlock()
	entry, err := memory.entry()
	if err != nil {
		return "", err
	}
	if fs.entries[path] != entry {
		return "", ErrNotFound
	}
	return path, nil
}

// FileCompressionInformation describes the memory backend's uncompressed data.
func (fs *MemoryFileSystem) FileCompressionInformation(_ string, file File) (informationlevels.SMB_QUERY_FILE_COMRESSION_INFO, error) {
	var info informationlevels.SMB_QUERY_FILE_COMRESSION_INFO
	memory, ok := file.(*memoryFile)
	if !ok || memory.fs != fs {
		return info, errors.ErrUnsupported
	}
	attr, err := memory.Stat()
	if err != nil {
		return info, err
	}
	if !attr.IsDir {
		info.Compressedfilesize = types.LARGE_INTEGER{QuadPart: uint64(attr.Size)}
	}
	return info, nil
}

// entry returns the handle's entry, reporting the failure a vanished file gives
// once it has no name left.
func (f *memoryFile) entry() (*memoryEntry, error) {
	if f.closed {
		return nil, ErrAccessDenied
	}
	if f.held.links <= 0 {
		return nil, ErrNotFound
	}
	return f.held, nil
}

// currentPath returns a name the entry is reachable by now, which a rename of it
// or of a directory above it may have changed since the handle last looked. The
// caller holds the write lock.
func (f *memoryFile) currentPath() string {
	if f.fs.entries[f.path] == f.held {
		return f.path
	}
	for path, entry := range f.fs.entries {
		if entry == f.held {
			f.path = path
			break
		}
	}
	return f.path
}

func (f *memoryFile) ReadAt(p []byte, off int64) (int, error) {
	f.fs.mutex.RLock()
	defer f.fs.mutex.RUnlock()

	entry, err := f.entry()
	if err != nil {
		return 0, err
	}
	if entry.isDir {
		return 0, ErrIsDirectory
	}
	if off < 0 {
		return 0, fmt.Errorf("negative offset %d", off)
	}
	if off >= int64(len(entry.data)) {
		return 0, io.EOF
	}
	return copy(p, entry.data[off:]), nil
}

func (f *memoryFile) WriteAt(p []byte, off int64) (int, error) {
	f.fs.mutex.Lock()
	defer f.fs.mutex.Unlock()

	entry, err := f.entry()
	if err != nil {
		return 0, err
	}
	if entry.isDir {
		return 0, ErrIsDirectory
	}
	if entry.readOnly {
		return 0, ErrReadOnly
	}
	if off < 0 {
		return 0, fmt.Errorf("negative offset %d", off)
	}

	// A write that would end beyond what the volume has room for is refused
	// before anything is allocated. Checked as off > max-len(p) so a huge offset
	// cannot overflow the sum.
	if limit := f.fs.maxSize(entry); int64(len(p)) > limit || off > limit-int64(len(p)) {
		return 0, ErrDiskFull
	}

	// A write past the end extends the file, with the gap reading as zeroes.
	if end := off + int64(len(p)); end > int64(len(entry.data)) {
		grown := make([]byte, end)
		copy(grown, entry.data)
		f.fs.setData(entry, grown)
	}
	written := copy(entry.data[off:], p)
	entry.modified = time.Now().UTC()
	f.fs.publishChange(f.currentPath(), changeModified, f.owner)
	return written, nil
}

func (f *memoryFile) Truncate(size int64) error {
	f.fs.mutex.Lock()
	defer f.fs.mutex.Unlock()

	entry, err := f.entry()
	if err != nil {
		return err
	}
	if entry.isDir {
		return ErrIsDirectory
	}
	if entry.readOnly {
		return ErrReadOnly
	}
	if err := f.fs.resize(entry, size); err != nil {
		return err
	}
	f.fs.invalidateDirectoryListings(f.currentPath(), entry, f.owner)
	return nil
}

// Sync is a no-op: there is nothing behind memory to commit to.
func (f *memoryFile) Sync() error {
	if f.closed {
		return ErrAccessDenied
	}
	return nil
}

func (f *memoryFile) Stat() (FileAttr, error) {
	f.fs.mutex.RLock()
	defer f.fs.mutex.RUnlock()

	entry, err := f.entry()
	if err != nil {
		return FileAttr{}, err
	}
	return f.fs.entryAttr(entry), nil
}

func (f *memoryFile) Close() error {
	f.closed = true
	return nil
}

// Compile-time assurance that the backend satisfies the contracts.
var (
	_ FileSystem = (*MemoryFileSystem)(nil)
	_ File       = (*memoryFile)(nil)
)
