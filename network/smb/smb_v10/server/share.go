package server

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/informationlevels"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/filesystem/infoclass"
)

// ShareType is the Service string a tree connect reports, describing what kind of
// resource the tree names ([MS-CIFS] 2.2.4.55.2).
type ShareType string

const (
	// ShareTypeDisk is a file-system share.
	ShareTypeDisk ShareType = "A:"
	// ShareTypeNamedPipe is the IPC$ share, over which named pipes are reached.
	ShareTypeNamedPipe ShareType = "IPC"
	// ShareTypePrinter is a print queue.
	ShareTypePrinter ShareType = "LPT1:"
	// ShareTypeAny matches any type, which a client may send to mean "whatever
	// this name is".
	ShareTypeAny ShareType = "?????"
)

// Share is a named resource a client can connect a tree to.
type Share struct {
	// Name is the share name, matched case-insensitively as Windows does.
	Name string

	// Type is what the share is. A disk share requires FS to be set.
	Type ShareType

	// Comment is the description a share enumeration would report.
	Comment string

	// ReadOnly refuses every modifying operation on the share, whatever access
	// the client asked for. It is enforced in the handlers rather than left to
	// the backend, so a backend cannot forget it.
	ReadOnly bool

	// FS is the storage behind a disk share.
	FS FileSystem

	// Security supplies the share's security descriptors. Nil refuses the
	// security-descriptor subcommands, which is the honest answer for a share
	// with no access-control model to describe.
	Security SecurityProvider

	// Pipes serves the named pipes on an IPC share. Nil refuses every pipe
	// operation.
	Pipes PipeHandler

	// locks holds the byte-range locks granted on this share's files.
	//
	// It belongs to the share because a lock is a statement about a file and the
	// handles it excludes may be on other connections. AddShare creates it, so a
	// share reached through the server always has one.
	locks *lockTable

	// oplocks holds the level II oplocks granted on this share's files, for the
	// same reason: the handles a break has to notify are on other connections as
	// much as this one. AddShare creates it too.
	oplocks *oplockTable

	// opens holds every handle open on this share, on any connection, so a
	// rename can move each handle on the renamed file to its new name. AddShare
	// creates it too.
	opens *openRegistry
}

// isReadOnly includes a backend's independent write policy when it exposes one.
func (s *Share) isReadOnly() bool {
	if s.ReadOnly {
		return true
	}
	backend, ok := s.FS.(interface{ IsReadOnly() bool })
	return ok && backend.IsReadOnly()
}

// OpenFlags describe what an open is for. They are the subset of the client's
// requested access and options that a backend needs in order to open the file:
// share modes and the finer access bits are enforced above the backend.
type OpenFlags struct {
	// Read and Write are the access the open needs.
	Read  bool
	Write bool

	// Create allows the open to create the file if it does not exist, and
	// CreateNew requires that it did not exist.
	Create    bool
	CreateNew bool

	// Truncate empties an existing file on open.
	Truncate bool

	// Directory requires the target to be a directory, and NonDirectory requires
	// that it is not. Both set is a contradiction and is refused above.
	Directory    bool
	NonDirectory bool
}

// FileAttr describes a file or directory.
type FileAttr struct {
	// Name is the entry's own name, without any path.
	Name string

	// IsDir reports whether the entry is a directory.
	IsDir bool

	// FileID identifies the entry within its volume. Zero means the backend
	// does not support file IDs. All bits set means an ID was unavailable for
	// this entry.
	FileID uint64

	// VolumeID identifies the storage volume containing this entry. Zero
	// means the backend does not have a volume identifier.
	VolumeID uint64

	// Size is the length in bytes, and AllocationSize the space reserved for it.
	// A backend that does not distinguish the two reports the same value twice.
	Size           int64
	AllocationSize int64

	// ReadOnly reports that the entry cannot be modified.
	ReadOnly bool

	// Hidden and System report the SMB_FILE_ATTRIBUTE_HIDDEN (0x02) and
	// SMB_FILE_ATTRIBUTE_SYSTEM (0x04) attributes. A backend that cannot
	// represent them (for example a POSIX host) leaves them false. They are what
	// SearchAttributes filters on, alongside the directory bit.
	Hidden bool
	System bool

	// Created, Accessed, Modified and Changed are the four timestamps SMB
	// carries. A backend without a distinct value for one repeats another.
	Created  time.Time
	Accessed time.Time
	Modified time.Time
	Changed  time.Time
}

// ForDirectoryListing returns metadata for the entry's default data stream.
// The storage used for a directory's index is visible through handle queries.
func (attr FileAttr) ForDirectoryListing() FileAttr {
	if attr.IsDir {
		attr.Size = 0
		attr.AllocationSize = 0
	}
	return attr
}

// AttrMask selects which fields of a FileAttr a SetAttr call applies, so that
// setting one timestamp does not overwrite the others with zeroes.
type AttrMask struct {
	Size     bool
	ReadOnly bool
	Hidden   bool
	System   bool
	Created  bool
	Accessed bool
	Modified bool
	Changed  bool
}

// DirEntry is one entry of a directory listing.
type DirEntry struct {
	Attr FileAttr
}

// VolumeInfo describes the storage behind a share.
type VolumeInfo struct {
	// Label and FileSystemName are reported to a client that asks about the
	// volume.
	Label          string
	FileSystemName string

	// SerialNumber identifies the volume.
	SerialNumber uint32

	// CreationTime is when the volume was created. A backend that does not know
	// leaves it the zero value, which the encoders render as a zero FILETIME.
	CreationTime time.Time

	// TotalBytes and FreeBytes describe capacity. A backend that does not know
	// reports zero for both.
	TotalBytes int64
	FreeBytes  int64

	// SectorsPerAllocationUnit and BytesPerSector describe the allocation
	// geometry a client uses to turn sizes into cluster counts.
	SectorsPerAllocationUnit uint32
	BytesPerSector           uint32
}

// File is an open file on a FileSystem.
//
// Offsets are explicit on every call: SMB carries the offset in the request, so a
// backend needs no cursor of its own and two opens of the same file cannot
// interfere through a shared position.
type File interface {
	// ReadAt reads into p starting at off. It returns io.EOF only when nothing
	// could be read; a short read at the end of the file is not an error, because
	// SMB reports a short read rather than a failure.
	ReadAt(p []byte, off int64) (int, error)

	// WriteAt writes p at off, extending the file if needed.
	WriteAt(p []byte, off int64) (int, error)

	// Truncate sets the file's length.
	Truncate(size int64) error

	// Sync commits any buffered contents.
	Sync() error

	// Stat describes the open file.
	Stat() (FileAttr, error)

	// Close releases the handle.
	Close() error
}

// FileIDInformationProvider is an optional filesystem capability for SMB2
// FileIdInformation. It returns the native volume serial number and 128-bit
// file ID for an open. path is the current share-relative name for directory
// opens whose backend handle does not retain an OS file descriptor.
// Return errors.ErrUnsupported if the filesystem has no 128-bit file IDs.
// If no unique ID can be established for an entry, return the all-ones ID
// with no error. Other errors follow the usual FileSystem contract.
type FileIDInformationProvider interface {
	FileIDInformation(path string, file File) (volumeID uint64, fileID [16]byte, err error)
}

// FileCompressionInformationProvider reports actual compression metadata for
// an open. The record has the same wire layout in MS-CIFS and MS-FSCC.
// Return errors.ErrUnsupported when the backend cannot supply the metadata.
type FileCompressionInformationProvider interface {
	FileCompressionInformation(path string, file File) (informationlevels.SMB_QUERY_FILE_COMRESSION_INFO, error)
}

// NormalizedNameProvider returns the open's canonical name relative to the
// share root, using forward slashes and the backing store's exact casing.
// The share root is the empty name. A backend can return errors.ErrUnsupported
// if it cannot determine a canonical name.
type NormalizedNameProvider interface {
	NormalizedName(path string, file File) (string, error)
}

// DirectoryEntryProvider describes the named entry without following a final
// symlink. The snapshot can be compared later with os.SameFile.
type DirectoryEntryProvider interface {
	Lstat(path string) (os.FileInfo, error)
}

// DirectoryEntryPathProvider resolves alternate names of a parent directory
// while leaving the terminal entry name intact.
type DirectoryEntryPathProvider interface {
	DirectoryEntryPath(path string) (string, error)
}

// DirectoryRootPathProvider returns the current absolute host name of the
// held share root for comparisons between exports.
type DirectoryRootPathProvider interface {
	DirectoryRootPath() (string, error)
}

// DirectoryEmptyProvider checks for physical children, including names omitted
// from a client's directory listing.
type DirectoryEmptyProvider interface {
	DirectoryEmpty(path string) (bool, error)
}

// VolumeMetadataProvider queries FileFsControlInformation or
// FileFsObjectIdInformation for the volume containing the open. The
// result is a fixed-size MS-FSCC record, or the backing store's status.
type VolumeMetadataProvider interface {
	QueryVolumeMetadata(file File, class infoclass.FsInformationClass) ([]byte, nt_status.NT_STATUS)
}

// VolumeQuotaProvider queries the volume hosting a held open. The optional SID
// list is a validated FILE_GET_QUOTA_INFORMATION chain. StartSid is a packed SID
// and is supplied only without a list. A SID-list lookup must not move the
// enumeration cursor held by the file. An initial enumeration requests restart.
// Write complete FILE_QUOTA_INFORMATION records within output and return their
// byte count, or the backing store's status. Return NOT_SUPPORTED for a volume
// without quotas. If a record will not fit, return BUFFER_TOO_SMALL without
// advancing the cursor. The output buffer can be empty.
type VolumeQuotaProvider interface {
	QueryVolumeQuota(file File, sidList, startSID []byte, returnSingle, restartScan bool, output []byte) (int, nt_status.NT_STATUS)
}

// FileSystem is the storage behind a disk share.
//
// Every path reaching a FileSystem has already been resolved by the server:
// forward-slash separated, relative to the share root, with no empty, "." or ".."
// element, and never absolute. A backend does not have to defend against
// traversal, and MUST NOT try to interpret a path as anything other than that
// form — the containment guarantee lives in one place so it can be reviewed in
// one place.
//
// A backend reports failure with the sentinel errors below where they apply, so
// the server can map an outcome to the right protocol status.
type FileSystem interface {
	// Open opens or creates a file according to flags.
	Open(path string, flags OpenFlags) (File, error)

	// Stat describes a path without opening it.
	Stat(path string) (FileAttr, error)

	// SetAttr applies the fields of attr that mask selects.
	SetAttr(path string, attr FileAttr, mask AttrMask) error

	// Remove deletes a file. It refuses a directory, which Rmdir handles.
	Remove(path string) error

	// Rename moves a file or directory. When replace is false it fails if the
	// destination exists. Moving a directory beneath itself, the share root
	// included, fails with ErrAccessDenied.
	Rename(oldPath, newPath string, replace bool) error

	// Mkdir creates a directory. Its parent must exist.
	Mkdir(path string) error

	// Rmdir removes an empty directory.
	Rmdir(path string) error

	// ReadDir lists the entries of a directory whose names match pattern, which
	// may contain the SMB wildcards "*" and "?". An empty pattern matches
	// everything.
	ReadDir(path, pattern string) ([]DirEntry, error)

	// VolumeInfo describes the storage.
	VolumeInfo() (VolumeInfo, error)
}

// ChangeNotification is one change a Watcher reports.
type ChangeNotification struct {
	// Action is what happened, as an [MS-FSCC] FILE_ACTION_* value.
	Action uint32

	// Name is the entry that changed, relative to the watched directory and
	// separated by backslashes, which is how FILE_NOTIFY_INFORMATION carries it.
	Name string
}

// Watcher is implemented by a FileSystem that can report changes under a
// directory.
//
// Like Linker it is a separate interface rather than a method on FileSystem, so
// that adding it does not break a backend outside this repository: one that cannot
// be watched simply does not implement it, and NT_TRANSACT_NOTIFY_CHANGE is
// refused for its shares.
type Watcher interface {
	// Watch begins watching a directory and returns a channel of changes and a
	// function that stops the watch.
	//
	// The channel is buffered and lossy by design: a watch that fell behind and
	// blocked would hold up whatever made the change. A caller that misses a
	// notification is expected to re-enumerate, which is exactly what the
	// protocol tells a client to do when more changed than would fit in a
	// response.
	//
	// The stop function must be called, and is safe to call more than once.
	//
	// Parameters:
	//   - path: the share-relative directory to watch, empty for the share root
	//   - recursive: whether to report changes below the directory as well
	//
	// Returns:
	//   - A channel of changes, a stop function, and an error if the path cannot
	//     be watched
	Watch(path string, recursive bool) (<-chan ChangeNotification, func(), error)
}

// Linker is implemented by a FileSystem that can give an existing file a second
// name.
//
// It is a separate interface rather than a method on FileSystem so that adding it
// does not break a backend outside this repository: a FileSystem that cannot link
// simply does not implement it, and the server answers STATUS_NOT_SUPPORTED. A
// hard link is also the one operation here with no sensible approximation —
// copying the bytes instead would produce a second file rather than a second name,
// and the two diverge the moment either is written.
type Linker interface {
	// Link gives the file at existing a second name at target.
	//
	// It fails with ErrExists if target is taken, and with ErrNotFound if
	// existing is not there. Linking a directory is refused with
	// ErrIsDirectory: a directory hard link is not something the protocol asks
	// for and not something most storage allows.
	Link(existing, target string) error
}

// Sentinel errors a FileSystem returns so the server can answer with the right
// protocol status. A backend may wrap them.
var (
	// ErrNotFound reports that the path does not exist.
	ErrNotFound = fmt.Errorf("no such file or directory")

	// ErrExists reports that the path already exists where it must not.
	ErrExists = fmt.Errorf("file or directory already exists")

	// ErrNotDirectory reports that a path element that had to be a directory is
	// not one, or that a directory operation was asked of a file.
	ErrNotDirectory = fmt.Errorf("not a directory")

	// ErrIsDirectory reports that a file operation was asked of a directory.
	ErrIsDirectory = fmt.Errorf("is a directory")

	// ErrNotEmpty reports that a directory being removed still has entries.
	ErrNotEmpty = fmt.Errorf("directory not empty")

	// ErrAccessDenied reports that the operation is not permitted.
	ErrAccessDenied = fmt.Errorf("access denied")

	// ErrReadOnly reports that the share or the entry refuses modification.
	ErrReadOnly = fmt.Errorf("read-only")

	// ErrCannotDelete reports that a file carrying the read-only attribute was
	// asked to be deleted. It is an ErrReadOnly, so a caller testing for that
	// still sees it, but answers STATUS_CANNOT_DELETE, the status [MS-FSA]
	// sections 2.1.5.1.2.1 and 2.1.5.15.3 name for it.
	ErrCannotDelete = fmt.Errorf("%w: cannot delete a read-only file", ErrReadOnly)

	// ErrDiskFull reports that the storage cannot hold the size a write or a
	// resize asks for.
	ErrDiskFull = fmt.Errorf("disk full")
)

// AddShare registers a share on the server. Share names are matched
// case-insensitively, so two that differ only in case collide.
//
// Parameters:
//   - share: the share to serve
//
// Returns:
//   - An error if the share is not usable or its name is already taken
func (s *Server) AddShare(share *Share) error {
	if share == nil {
		return fmt.Errorf("cannot add a nil share")
	}
	if share.Name == "" {
		return fmt.Errorf("a share must have a name")
	}
	if strings.ContainsAny(share.Name, `\/:*?"<>|`) {
		return fmt.Errorf("share name %q contains a character a share name cannot carry", share.Name)
	}
	if share.Type == "" {
		share.Type = ShareTypeDisk
	}
	if share.Type == ShareTypeDisk && share.FS == nil {
		return fmt.Errorf("disk share %q has no file system", share.Name)
	}

	// Every share gets a lock table and an oplock table, so a handler never has
	// to ask whether the share it was given can hold either.
	if share.locks == nil {
		share.locks = newLockTable()
	}
	if share.oplocks == nil {
		share.oplocks = newOplockTable()
	}
	if share.opens == nil {
		share.opens = newOpenRegistry()
	}

	key := strings.ToUpper(share.Name)

	s.mutex.Lock()
	defer s.mutex.Unlock()
	if s.shares == nil {
		s.shares = make(map[string]*Share)
	}
	if _, taken := s.shares[key]; taken {
		return fmt.Errorf("a share named %q is already registered", share.Name)
	}
	s.shares[key] = share
	return nil
}

// Share returns the share a name refers to, or nil when none does.
func (s *Server) Share(name string) *Share {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	return s.shares[strings.ToUpper(name)]
}

// Shares returns the registered shares.
func (s *Server) Shares() []*Share {
	s.mutex.RLock()
	defer s.mutex.RUnlock()

	registered := make([]*Share, 0, len(s.shares))
	for _, share := range s.shares {
		registered = append(registered, share)
	}
	return registered
}

// matchPattern reports whether a name matches an SMB wildcard pattern, where "*"
// stands for any run of characters and "?" for exactly one. Matching is
// case-insensitive, as the file system commands are.
//
// An empty pattern, and the "*" and "*.*" forms a client sends to mean
// "everything", match every name.
func matchPattern(pattern, name string) bool {
	if pattern == "" || pattern == "*" || pattern == "*.*" {
		return true
	}
	return wildcardMatch(strings.ToUpper(pattern), strings.ToUpper(name))
}

// wildcardMatch matches a pattern against a name, both already folded to one
// case. It walks the two with a backtrack point for the most recent "*", which
// matches without recursion and cannot be made to blow up by a pattern full of
// stars.
func wildcardMatch(pattern, name string) bool {
	patternIndex, nameIndex := 0, 0
	starPattern, starName := -1, 0

	for nameIndex < len(name) {
		switch {
		case patternIndex < len(pattern) && (pattern[patternIndex] == '?' || pattern[patternIndex] == name[nameIndex]):
			patternIndex++
			nameIndex++
		case patternIndex < len(pattern) && pattern[patternIndex] == '*':
			starPattern = patternIndex
			starName = nameIndex
			patternIndex++
		case starPattern >= 0:
			// Backtrack: let the last star swallow one more character.
			patternIndex = starPattern + 1
			starName++
			nameIndex = starName
		default:
			return false
		}
	}

	// Any remaining pattern must be stars.
	for patternIndex < len(pattern) && pattern[patternIndex] == '*' {
		patternIndex++
	}
	return patternIndex == len(pattern)
}

// errEOF is returned by a backend read that reached the end of the file. It is
// separate from the sentinels above because it is not a failure.
var errEOF = io.EOF
