package server

import (
	"math"
	"slices"
	"sync"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
)

// byteRangeFile identifies the underlying file even when opens use different
// hard links or shares. For a store without IDs, use its share-relative path.
type byteRangeFile struct {
	volume, file uint64
	share        *Share
	path         string
}

func lockFileIdentity(open *Open, attr smb1.FileAttr) byteRangeFile {
	if attr.VolumeID != 0 && attr.FileID != 0 && attr.FileID != math.MaxUint64 {
		return byteRangeFile{volume: attr.VolumeID, file: attr.FileID}
	}
	return byteRangeFile{share: open.tree.Share, path: open.currentPath()}
}

type byteRange struct {
	offset, length uint64
}

func (r byteRange) valid() bool {
	return r.length == 0 || r.length-1 <= math.MaxUint64-r.offset
}

func (r byteRange) last() uint64 {
	if !r.valid() {
		return math.MaxUint64
	}
	return r.offset + r.length - 1
}

// overlaps follows MS-FSA 2.1.4.10. {0, 0} is inert. Other zero-length
// ranges can conflict with a range that crosses their byte boundary.
func (r byteRange) overlaps(other byteRange) bool {
	return r != (byteRange{}) && other != (byteRange{}) &&
		r.offset <= other.last() && other.offset <= r.last()
}

type heldByteRange struct {
	bytes     byteRange
	exclusive bool
	owner     *Open
}

type byteRangeLocks struct {
	mutex sync.Mutex
	files map[byteRangeFile]*fileByteRangeLocks
}

// All opens of one object share a fileByteRangeLocks. Its mutex serializes
// grants with that file's I/O without holding the registry or any other file.
type fileByteRangeLocks struct {
	mutex   sync.RWMutex
	held    []heldByteRange
	pending []*pendingByteRangeLock

	// Membership and renames are protected by the registry mutex.
	key       byteRangeFile
	openCount int

	// Only path-keyed opens use this state, under Server.renameDeleteMutex.
	pathDeleted bool
}

func newByteRangeLocks() *byteRangeLocks {
	return &byteRangeLocks{files: make(map[byteRangeFile]*fileByteRangeLocks)}
}

func (t *byteRangeLocks) addOpen(open *Open, attr smb1.FileAttr) {
	key := lockFileIdentity(open, attr)
	t.mutex.Lock()
	defer t.mutex.Unlock()
	locks := t.files[key]
	if locks == nil {
		locks = &fileByteRangeLocks{key: key}
		t.files[key] = locks
	}
	locks.openCount++
	open.byteLocks = locks
}

// conflicts checks the access matrix in MS-FSA 2.1.4.10. The caller holds at
// least the table's read lock, through the file I/O for a read or write.
func conflictsWithByteRange(held []heldByteRange, open *Open, bytes byteRange, exclusive, locking bool) bool {
	for _, current := range held {
		if !bytes.overlaps(current.bytes) {
			continue
		}
		if current.exclusive && (current.owner != open || exclusive && locking) ||
			!current.exclusive && exclusive {
			return true
		}
	}
	return false
}

// locksIntersectAllocation reports whether a held lock precludes a new read
// cache grant (MS-FSA 2.1.5.18). If allocation is unavailable, caching is declined.
func (f *fileByteRangeLocks) locksIntersectAllocation(open *Open) bool {
	if len(f.held) == 0 {
		return false
	}
	attr, err := open.file.Stat()
	if err != nil || attr.AllocationSize < 0 {
		return true
	}
	for _, lock := range f.held {
		if lock.bytes.offset < uint64(attr.AllocationSize) {
			return true
		}
	}
	return false
}

func (f *fileByteRangeLocks) acquire(c *Connection, open *Open, elements []commands.LockElement) nt_status.NT_STATUS {
	if !c.adjustLockCount(open, len(elements)) {
		return nt_status.NT_STATUS_INSUFFICIENT_RESOURCES
	}
	f.mutex.Lock()
	defer f.mutex.Unlock()
	ranges := f.held
	before := len(ranges)
	for _, element := range elements {
		bytes := byteRange{offset: element.Offset, length: element.Length}
		exclusive := element.Flags&commands.SMB2_LOCKFLAG_EXCLUSIVE_LOCK != 0
		c.server.oplocks.breakForLock(open, bytes.offset)
		if conflictsWithByteRange(ranges, open, bytes, exclusive, true) {
			// A conflict rolls back only the locks from this request.
			clear(ranges[before:])
			c.adjustLockCount(open, -len(elements))
			return nt_status.NT_STATUS_LOCK_NOT_GRANTED
		}
		ranges = append(ranges, heldByteRange{bytes: bytes, exclusive: exclusive, owner: open})
	}
	f.held = ranges
	return nt_status.NT_STATUS_SUCCESS
}

func (f *fileByteRangeLocks) unlock(c *Connection, open *Open, elements []commands.LockElement) nt_status.NT_STATUS {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	ranges := f.held
	status := nt_status.NT_STATUS_SUCCESS
	for _, element := range elements {
		if element.Flags != commands.SMB2_LOCKFLAG_UNLOCK {
			status = nt_status.NT_STATUS_INVALID_PARAMETER
			break
		}
		bytes := byteRange{offset: element.Offset, length: element.Length}
		index := slices.IndexFunc(ranges, func(current heldByteRange) bool {
			return current.owner == open && current.bytes == bytes
		})
		if index < 0 {
			status = nt_status.NT_STATUS_RANGE_NOT_LOCKED
			break
		}
		ranges = slices.Delete(ranges, index, index+1)
		c.adjustLockCount(open, -1)
	}
	// A failure does not roll back preceding unlocks.
	released := len(f.held) != len(ranges)
	f.held = ranges
	if released {
		f.grantPending(c.server.oplocks)
	}
	return status
}

func (t *byteRangeLocks) closeOpen(c *Connection, open *Open) {
	f := open.byteLocks
	f.mutex.Lock()
	before := len(f.held)
	f.held = slices.DeleteFunc(f.held, func(current heldByteRange) bool { return current.owner == open })
	released := before - len(f.held)
	c.adjustLockCount(open, -released)
	if released != 0 {
		f.grantPending(c.server.oplocks)
	}
	f.mutex.Unlock()

	t.mutex.Lock()
	defer t.mutex.Unlock()
	f.openCount--
	// A replacing rename can publish a different file under a closing path.
	if f.openCount == 0 && t.files[f.key] == f {
		delete(t.files, f.key)
	}
}

// renameOpen moves a path-keyed file state. The share's path mutex prevents a
// new open of the target until the rename and registry update finish.
func (t *byteRangeLocks) renameOpen(open *Open, path string) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	f := open.byteLocks
	if f.key.share == nil || f.key.path == path || t.files[f.key] != f {
		return
	}
	delete(t.files, f.key)
	f.key.path = path
	t.files[f.key] = f
}

// removePath detaches the deleted entry from its fallback path. The earlier
// opens keep their own lock state. A later CREATE of the same name starts fresh.
func (t *byteRangeLocks) removePath(f *fileByteRangeLocks) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	f.pathDeleted = true
	if t.files[f.key] == f {
		delete(t.files, f.key)
	}
}

// lock answers LOCK operations on a disk file.
func (c *Connection) lock(r *request, resp *response) nt_status.NT_STATUS {
	req := r.command.(*commands.LockRequest)
	open, status := c.openFor(r, req.FileId)
	if !status.IsSuccess() {
		return status
	}
	if open.isDir || len(req.Locks) == 0 || req.StructureSize != commands.LockRequestStructureSize {
		return nt_status.NT_STATUS_INVALID_PARAMETER
	}
	if req.Locks[0].Flags&commands.SMB2_LOCKFLAG_UNLOCK != 0 {
		status = open.byteLocks.unlock(c, open, req.Locks)
	} else {
		for _, element := range req.Locks {
			flags := element.Flags
			mode := flags &^ commands.SMB2_LOCKFLAG_FAIL_IMMEDIATELY
			if mode != commands.SMB2_LOCKFLAG_SHARED_LOCK && mode != commands.SMB2_LOCKFLAG_EXCLUSIVE_LOCK ||
				len(req.Locks) > 1 && flags&commands.SMB2_LOCKFLAG_FAIL_IMMEDIATELY == 0 {
				return nt_status.NT_STATUS_INVALID_PARAMETER
			}
			if !(byteRange{offset: element.Offset, length: element.Length}).valid() {
				return nt_status.NT_STATUS_INVALID_LOCK_RANGE
			}
		}
		status = open.byteLocks.acquire(c, open, req.Locks)
		if status == nt_status.NT_STATUS_LOCK_NOT_GRANTED && req.Locks[0].Flags&commands.SMB2_LOCKFLAG_FAIL_IMMEDIATELY == 0 {
			// Windows refuses a blocked LOCK with a following command in its
			// compound (MS-SMB2 3.3.5.2.7 product behavior).
			if r.header.NextCommand != 0 {
				return nt_status.NT_STATUS_INTERNAL_ERROR
			}
			return c.waitForByteRange(r, resp, open, req.Locks[0])
		}
	}
	if status.IsSuccess() {
		resp.command = commands.NewLockResponse()
	}
	return status
}
