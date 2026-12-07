package server

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"strings"
	"sync/atomic"

	"github.com/TheManticoreProject/Manticore/logger"
	"github.com/TheManticoreProject/Manticore/network/smb/common/dfs"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/capabilities"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/createcontext"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/types"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
	"github.com/TheManticoreProject/Manticore/windows/fileflags"
	"github.com/TheManticoreProject/Manticore/windows/filesystem"
)

// maximumAllowed asks for whatever access the share grants.
const maximumAllowed uint32 = 0x02000000

// CREATE actions reported in the response.
const (
	fileOpened      = 1
	fileCreated     = 2
	fileOverwritten = 3
)

// Open is a handle on a file or directory.
type Open struct {
	// id is the Volatile half of the FileId on the wire and the key in the
	// open table. persistent is the Persistent half, an independent random value:
	// Windows returns two unrelated numbers here, so equal halves counting from
	// one per connection (which is what a plain counter gives) is a fingerprint.
	id             uint64
	persistent     uint64
	session        *Session
	tree           *Tree
	path           string
	file           smb1.File
	leaseStore     smb1.FileSystem
	isDir          bool
	access         uint32 // granted rights
	shareAccess    uint32 // FILE_SHARE_* the open allows others
	link           *openLink
	byteLocks      *fileByteRangeLocks
	directoryLease directoryLeaseFile
	deleteOnClose  bool
	search         *search
	quotaScanned   bool
	notifies       []*pendingNotify

	// The namespace lock protects the operation path and its rename generation.
	spelling       string
	pathGeneration uint64

	// deleteEntry identifies the name opened for DELETE access, including a
	// final symlink that can name the same file as a different entry.
	deleteEntry os.FileInfo

	// pipe is set on a named-pipe open on IPC$, which has no file.
	pipe *pipeOpen

	// renamed is where a rename moved the file after path was resolved. It is
	// written by whichever connection renamed the file, so it is atomic.
	renamed atomic.Pointer[string]
}

// fs returns the backend the open lives on.
func (o *Open) fs() smb1.FileSystem {
	if o.leaseStore != nil {
		return o.leaseStore
	}
	return o.tree.Share.FS
}

// currentPath returns the share-relative path the open's file has now, which
// a rename through any open of it, or of a directory above it, changes.
func (o *Open) currentPath() string {
	if renamed := o.renamed.Load(); renamed != nil {
		return *renamed
	}
	return o.path
}

// lockBackendPath keeps a rename from changing the entry during a path operation.
func (o *Open) lockBackendPath() (string, func(), error) {
	lock := &o.tree.namespace().pathMutex
	lock.RLock()
	if o.tree.nativeRoot == nil {
		return o.currentPath(), lock.RUnlock, nil
	}
	path, err := o.tree.relativeNamespacePath(o.link.key.path)
	if err != nil {
		lock.RUnlock()
		return "", nil, err
	}
	return path, lock.RUnlock, nil
}

// lookupOpen resolves the FileId of a request to one of the tree's handles. A
// related compounded request names the previous request's handle.
func (c *Connection) lookupOpen(r *request, id types.SMB2_FILEID) *Open {
	if id == relatedFileID {
		id = r.fileID
	}
	open := c.opensFor(r.session)[id.Volatile]
	if open == nil || open.tree != r.tree || open.session != r.session || id.Persistent != open.persistent {
		return nil
	}
	return open
}

func (c *Connection) openFor(r *request, id types.SMB2_FILEID) (*Open, nt_status.NT_STATUS) {
	open := c.lookupOpen(r, id)
	if open == nil {
		return nil, nt_status.NT_STATUS_FILE_CLOSED
	}
	// A pipe has no file behind it, so only the commands that move messages
	// through it, and CLOSE, act on a pipe handle.
	if open.pipe != nil && !pipeCommands[r.header.Command] {
		return nil, nt_status.NT_STATUS_INVALID_DEVICE_REQUEST
	}
	r.fileID = open.fileID()
	return open, nt_status.NT_STATUS_SUCCESS
}

// create answers CREATE (MS-SMB2 3.3.5.9).
func (c *Connection) create(r *request, resp *response) nt_status.NT_STATUS {
	req := r.command.(*commands.CreateRequest)
	share := r.tree.Share
	if share == nil {
		// IPC$: the name is a named pipe.
		return c.createPipe(r, resp, req)
	}
	if !c.adjustOpenCount(r.session, 1) {
		return nt_status.NT_STATUS_INSUFFICIENT_RESOURCES
	}
	published := false
	defer func() {
		if !published {
			c.adjustOpenCount(r.session, -1)
		}
	}()
	path, err := smb1.ResolvePath(req.Name)
	if err != nil {
		return nt_status.NT_STATUS_OBJECT_NAME_INVALID
	}

	readOnly := r.tree.readOnly()
	access, status := grantedAccess(req.DesiredAccess, readOnly)
	if !status.IsSuccess() {
		return status
	}
	// MAXIMUM_ALLOWED on a file carrying the read-only attribute is granted
	// everything but the right to change its data, [MS-FSA] section 2.1.5.1.2.1.
	// Only the rights MAXIMUM_ALLOWED added are dropped: asking for the right to
	// change the data explicitly is still refused by the backend.
	if req.DesiredAccess&maximumAllowed != 0 {
		if attr, err := share.FS.Stat(path); err == nil && !attr.IsDir && attr.ReadOnly {
			explicit, _ := grantedAccess(req.DesiredAccess&^maximumAllowed, false)
			access &^= writeDataRights &^ explicit
		}
	}
	flags, status := smb1.OpenFlagsFor(access, req.CreateDisposition, req.CreateOptions)
	if !status.IsSuccess() {
		return status
	}
	deleteOnClose := req.CreateOptions&fileflags.FILE_DELETE_ON_CLOSE != 0
	if deleteOnClose && access&fileflags.DELETE == 0 || readOnly && (flags.Create || flags.Truncate) {
		return nt_status.NT_STATUS_ACCESS_DENIED
	}

	requestContexts, _ := createcontext.Parse(req.CreateContexts)
	lease, offered := requestedLease(c.dialect, requestContexts)
	offered = offered && req.RequestedOplockLevel == commands.SMB2_OPLOCK_LEVEL_LEASE
	identity := leaseIdentity{client: c.clientGUID, key: lease.LeaseKey}
	checkLease := offered && c.server.config.EnableDirectoryLeasing
	if checkLease {
		release := c.server.oplocks.reserveLeaseCreate(identity)
		defer release()
	}

	open := &Open{
		session: r.session, tree: r.tree, path: path,
		access: access, shareAccess: req.ShareAccess, deleteOnClose: deleteOnClose,
	}
	scope := r.tree.namespace()
	scope.pathMutex.RLock()
	defer scope.pathMutex.RUnlock()
	spelling, entry, err := r.tree.namespacePaths(path)
	if err != nil {
		return smb1.StatusForFSError(err)
	}
	existing, statErr := share.FS.Stat(path)
	existed := statErr == nil
	memory, isMemory := share.FS.(*smb1.MemoryFileSystem)
	directoryLeasing := isMemory && c.capabilities.Has(capabilities.SMB2_GLOBAL_CAP_DIRECTORY_LEASING)
	var boundDirectory directoryLeaseFile
	if checkLease {
		var active bool
		boundDirectory, active = c.server.oplocks.leaseDirectory(identity)
		if boundDirectory.store != nil {
			if memory != boundDirectory.store || !existed || !existing.IsDir || existing.FileID != boundDirectory.id {
				return nt_status.NT_STATUS_INVALID_PARAMETER
			}
			// A direct backend mutation between the check and open must
			// not turn this reuse of a directory key into a file overwrite.
			flags.Directory, flags.Create = true, false
		} else if active && directoryLeasing && lease.v2 && (flags.Directory || existing.IsDir) {
			return nt_status.NT_STATUS_INVALID_PARAMETER
		}
	}
	if c.server.openFiles.hasPendingEntry(scope, spelling, entry, true) {
		return nt_status.NT_STATUS_DELETE_PENDING
	}
	// Checked before the backend opens anything, so a refused open cannot truncate.
	if !c.server.shareModes.acquire(open) {
		return nt_status.NT_STATUS_SHARING_VIOLATION
	}
	if directoryLeasing && offered && lease.v2 && lease.LeaseFlags&createcontext.SMB2_LEASE_FLAG_PARENT_LEASE_KEY_SET != 0 &&
		lease.ParentLeaseKey != ([16]byte{}) {
		parent := ""
		if slash := strings.LastIndexByte(path, '/'); slash >= 0 {
			parent = path[:slash]
		}
		if dir, err := memory.Stat(parent); err == nil && dir.IsDir {
			open.leaseStore = memory.ForDirectoryLease(smb1.DirectoryLeaseOwner{
				Scope: &c.server.directoryLeaseScope, ClientGUID: c.clientGUID,
				Key: lease.ParentLeaseKey, DirectoryID: dir.FileID,
			})
		}
	}
	file, err := open.fs().Open(path, flags)
	if err != nil {
		c.server.shareModes.release(open)
		return smb1.StatusForFSError(err)
	}
	attr, err := file.Stat()
	if err != nil {
		file.Close()
		c.server.shareModes.release(open)
		return smb1.StatusForFSError(err)
	}
	if boundDirectory.store != nil && attr.FileID != boundDirectory.id {
		file.Close()
		c.server.shareModes.release(open)
		return nt_status.NT_STATUS_INVALID_PARAMETER
	}
	// A file carrying the read-only attribute cannot be opened delete-on-close,
	// [MS-FSA] section 2.1.5.1.2.1.
	if deleteOnClose && !attr.IsDir && attr.ReadOnly {
		file.Close()
		c.server.shareModes.release(open)
		return smb1.StatusForFSError(smb1.ErrCannotDelete)
	}
	if entries, ok := share.FS.(smb1.DirectoryEntryProvider); ok && access&fileflags.DELETE != 0 {
		open.deleteEntry, err = entries.Lstat(path)
		if err != nil {
			file.Close()
			c.server.shareModes.release(open)
			return smb1.StatusForFSError(err)
		}
	}

	open.id, open.persistent = c.newFileID(r.session)
	open.file, open.isDir = file, attr.IsDir
	if attr.IsDir && directoryLeasing {
		open.directoryLease = directoryLeaseFile{store: memory, id: attr.FileID}
	}
	c.server.byteLocks.addOpen(open, attr)
	c.addOpen(open)
	published = true
	c.server.openFiles.add(open, spelling, entry)
	r.fileID = open.fileID()

	answer := commands.NewCreateResponse()
	writeOpen := flags.Write || flags.Truncate || deleteOnClose
	oplock, responseContexts := c.server.oplocks.grant(c, open, req.RequestedOplockLevel, requestContexts, resp, writeOpen)
	answer.OplockLevel = oplock
	answer.CreateAction = fileOpened
	switch {
	case !existed:
		answer.CreateAction = fileCreated
	case flags.Truncate:
		answer.CreateAction = fileOverwritten
	}
	answer.CreationTime, answer.LastAccessTime = filetime(attr.Created), filetime(attr.Accessed)
	answer.LastWriteTime, answer.ChangeTime = filetime(attr.Modified), filetime(attr.Changed)
	maximalAccess, requested := maximalAccessContext(requestContexts, answer.ChangeTime, func() (uint32, nt_status.NT_STATUS) {
		access, status := grantedAccess(maximumAllowed, readOnly)
		if attr.ReadOnly && !attr.IsDir {
			access &^= writeDataRights
		}
		return access, status
	})
	if requested {
		responseContexts = append(responseContexts, maximalAccess)
	}
	if onDiskID, ok := onDiskIDContext(requestContexts, attr); ok {
		responseContexts = append(responseContexts, onDiskID)
	}
	answer.CreateContexts, _ = createcontext.Marshal(responseContexts)
	answer.AllocationSize, answer.EndOfFile = uint64(attr.AllocationSize), uint64(attr.Size)
	answer.FileAttributes = attributesOf(attr)
	answer.FileId = open.fileID()
	resp.command = answer
	logger.Debugf("SMB2 server: %s opened %q on %q", c.remote, path, share.Name)
	return nt_status.NT_STATUS_SUCCESS
}

// onDiskIDContext answers QFid with the opened object's storage identifiers.
// Durable reconnects skip this context (MS-SMB2 3.3.5.9.9).
func onDiskIDContext(contexts []createcontext.CreateContext, attr smb1.FileAttr) (createcontext.CreateContext, bool) {
	requested := false
	for _, context := range contexts {
		switch {
		case bytes.Equal(context.Name, createcontext.NameDurableHandleRecon),
			bytes.Equal(context.Name, createcontext.NameDurableHandleReconV2):
			return createcontext.CreateContext{}, false
		case bytes.Equal(context.Name, createcontext.NameQueryOnDiskID) && len(context.Data) == 0:
			requested = true
		}
	}
	if !requested {
		return createcontext.CreateContext{}, false
	}
	data := make([]byte, 32)
	binary.LittleEndian.PutUint64(data, attr.FileID)
	binary.LittleEndian.PutUint64(data[8:], attr.VolumeID)
	return createcontext.CreateContext{Name: createcontext.NameQueryOnDiskID, Data: data}, true
}

// maximalAccessContext answers MxAc for the opened object (MS-SMB2 3.3.5.9.5).
func maximalAccessContext(contexts []createcontext.CreateContext, changeTime uint64, query func() (uint32, nt_status.NT_STATUS)) (createcontext.CreateContext, bool) {
	for _, context := range contexts {
		if !bytes.Equal(context.Name, createcontext.NameQueryMaximalAccess) {
			continue
		}
		var access uint32
		var status nt_status.NT_STATUS
		if len(context.Data) == 8 && binary.LittleEndian.Uint64(context.Data) == changeTime {
			status = nt_status.NT_STATUS_NONE_MAPPED
		} else {
			access, status = query()
		}
		data := binary.LittleEndian.AppendUint32(nil, uint32(status))
		data = binary.LittleEndian.AppendUint32(data, access)
		return createcontext.CreateContext{Name: createcontext.NameQueryMaximalAccess, Data: data}, true
	}
	return createcontext.CreateContext{}, false
}

// fileID is the SMB2_FILEID naming the open on the wire.
func (o *Open) fileID() types.SMB2_FILEID {
	return types.SMB2_FILEID{Persistent: o.persistent, Volatile: o.id}
}

// newFileID mints the two halves of a FileId for a new open: a Volatile value
// unique among the live handles in the chosen open table, and a Persistent
// value unrelated to it. Both are random and non-zero, so a capture shows two
// independent numbers the way Windows does, not a counter whose halves are equal
// and start at one. The relatedFileID sentinel (all ones) is avoided so a real
// handle can never be mistaken for the "same as the previous request" marker.
func (c *Connection) newFileID(session *Session) (volatile, persistent uint64) {
	for {
		volatile = randomFileIDHalf()
		if volatile == relatedFileID.Volatile {
			continue
		}
		if _, taken := c.opensFor(session)[volatile]; !taken {
			break
		}
	}
	for {
		persistent = randomFileIDHalf()
		if persistent != relatedFileID.Persistent {
			return volatile, persistent
		}
	}
}

// randomFileIDHalf returns a non-zero random 64-bit value. crypto/rand.Read does
// not fail as of Go 1.24 (it panics if the OS entropy source does), so there is
// no error to propagate.
func randomFileIDHalf() uint64 {
	for {
		var b [8]byte
		_, _ = rand.Read(b[:])
		if v := binary.LittleEndian.Uint64(b[:]); v != 0 {
			return v
		}
	}
}

// close answers CLOSE.
func (c *Connection) close(r *request, resp *response) nt_status.NT_STATUS {
	req := r.command.(*commands.CloseRequest)
	open, status := c.openFor(r, req.FileId)
	if !status.IsSuccess() {
		return status
	}

	answer := commands.NewCloseResponse()
	if open.pipe == nil && req.Flags&commands.SMB2_CLOSE_FLAG_POSTQUERY_ATTRIB != 0 {
		if path, unlock, err := open.lockBackendPath(); err == nil {
			attr, statErr := open.fs().Stat(path)
			unlock()
			if statErr == nil {
				answer.Flags = commands.SMB2_CLOSE_FLAG_POSTQUERY_ATTRIB
				answer.CreationTime, answer.LastAccessTime = filetime(attr.Created), filetime(attr.Accessed)
				answer.LastWriteTime, answer.ChangeTime = filetime(attr.Modified), filetime(attr.Changed)
				answer.AllocationSize, answer.EndOfFile = uint64(attr.AllocationSize), uint64(attr.Size)
				answer.FileAttributes = attributesOf(attr)
			}
		}
	}
	if err := c.closeOpen(open); err != nil {
		return smb1.StatusForFSError(err)
	}
	resp.command = answer
	return nt_status.NT_STATUS_SUCCESS
}

// closeOpen releases a handle, applying a pending delete.
func (c *Connection) closeOpen(open *Open) error {
	delete(c.opensFor(open.session), open.id)
	c.adjustOpenCount(open.session, -1)
	if open.pipe != nil {
		return open.pipe.session.Close()
	}
	scope := open.tree.namespace()
	scope.pathMutex.Lock()
	if !c.server.openFiles.hasPendingOpen(open) {
		c.server.openFiles.close(open, false)
		c.server.shareModes.release(open)
		scope.pathMutex.Unlock()
		c.releaseDiskOpen(open)
		return nil
	}
	// Renames lock the server before the share. Keep that order for a close
	// that may delete a name.
	scope.pathMutex.Unlock()
	c.server.renameDeleteMutex.Lock()
	defer c.server.renameDeleteMutex.Unlock()
	scope.pathMutex.Lock()
	defer scope.pathMutex.Unlock()
	// A directory alias in the client's spelling can move independently of
	// the opened link. Delete through the recorded entry path.
	path := open.link.key.path
	markDelete := open.deleteOnClose
	if markDelete && open.isDir {
		// MS-FSA 2.1.5.5 marks a directory only while it is empty.
		// If listing is unavailable, the final Rmdir still checks emptiness
		// and may succeed with permission to modify just the parent.
		if relative, err := open.tree.relativeNamespacePath(path); err == nil {
			empty, err := directoryEmpty(open.fs(), relative)
			markDelete = !errors.Is(err, smb1.ErrNotFound) && (err != nil || empty)
		} else {
			markDelete = false
		}
	}
	deleting := c.server.openFiles.close(open, markDelete)
	c.server.shareModes.release(open)
	c.releaseDiskOpen(open)
	if deleting == nil {
		return nil
	}
	relative, err := deleting.tree.relativeNamespacePath(path)
	if errors.Is(err, smb1.ErrAccessDenied) || errors.Is(err, smb1.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return c.deleteClosedPath(deleting, relative)
}

func directoryEmpty(fs smb1.FileSystem, path string) (bool, error) {
	if backend, ok := fs.(smb1.DirectoryEmptyProvider); ok {
		return backend.DirectoryEmpty(path)
	}
	entries, err := fs.ReadDir(path, "")
	return len(entries) == 0, err
}

func (c *Connection) releaseDiskOpen(open *Open) {
	c.cleanupNotifies(open)
	c.server.oplocks.release(open)
	c.closePendingByteRangeLocks(open)
	c.server.byteLocks.closeOpen(c, open)
	open.file.Close()
}

// deleteClosedPath verifies the original deleting open's identity at the
// current entry path. Both close and rename locks are held.
func (c *Connection) deleteClosedPath(open *Open, path string) error {
	share := open.tree.Share
	if open.byteLocks.pathDeleted {
		return nil
	}
	// CLOSE deletes the original directory entry. Different terminal symlinks
	// can name the same file, so a followed Stat alone cannot verify the name.
	if entries, ok := share.FS.(smb1.DirectoryEntryProvider); ok && open.deleteEntry != nil {
		current, err := entries.Lstat(path)
		if errors.Is(err, smb1.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if !os.SameFile(open.deleteEntry, current) {
			return nil
		}
	}
	// An alias on a case-insensitive backend can replace the same entry
	// under a name that the path registry did not match.
	if original := open.byteLocks.key; original.file != 0 {
		attr, err := share.FS.Stat(path)
		if errors.Is(err, smb1.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if current := lockFileIdentity(open, attr); current.file != 0 && current != original {
			return nil
		}
	}
	var err error
	if open.isDir {
		err = open.fs().Rmdir(path)
	} else {
		err = open.fs().Remove(path)
	}
	if err == nil && open.byteLocks.key.share != nil {
		c.server.byteLocks.removePath(open.byteLocks)
	}
	return err
}

// read answers READ.
func (c *Connection) read(r *request, resp *response) nt_status.NT_STATUS {
	req := r.command.(*commands.ReadRequest)
	open, status := c.openFor(r, req.FileId)
	if !status.IsSuccess() {
		return status
	}
	if !c.hasPayloadCredits(r.header.CreditCharge, uint64(req.Length)) {
		return nt_status.NT_STATUS_INVALID_PARAMETER
	}
	if open.pipe != nil {
		return c.readPipe(open, req, resp)
	}
	if open.isDir {
		return nt_status.NT_STATUS_INVALID_DEVICE_REQUEST
	}
	if status := open.require(readDataRights); !status.IsSuccess() {
		return status
	}
	limit := c.negotiatedReadLimit()
	if req.Length > limit || req.Offset > uint64(math.MaxInt64)-uint64(req.Length) {
		return nt_status.NT_STATUS_INVALID_PARAMETER
	}

	locks := open.byteLocks
	locks.mutex.RLock()
	defer locks.mutex.RUnlock()
	bytes := byteRange{offset: req.Offset, length: uint64(req.Length)}
	// MS-FSA 2.1.5.3 checks the full requested range before handling EOF.
	if req.Length != 0 && conflictsWithByteRange(locks.held, open, bytes, false, false) {
		return nt_status.NT_STATUS_FILE_LOCK_CONFLICT
	}

	data := make([]byte, req.Length)
	n, err := open.file.ReadAt(data, int64(req.Offset))
	if err != nil && !errors.Is(err, io.EOF) {
		return smb1.StatusForFSError(err)
	}
	if n == 0 && req.Length > 0 || uint32(n) < req.MinimumCount {
		return nt_status.NT_STATUS_END_OF_FILE
	}

	answer := commands.NewReadResponse()
	answer.Data = data[:n]
	resp.command = answer
	return nt_status.NT_STATUS_SUCCESS
}

// write answers WRITE.
func (c *Connection) write(r *request, resp *response) nt_status.NT_STATUS {
	req := r.command.(*commands.WriteRequest)
	open, status := c.openFor(r, req.FileId)
	if !status.IsSuccess() {
		return status
	}
	if !c.hasPayloadCredits(r.header.CreditCharge, uint64(len(req.Data))) {
		return nt_status.NT_STATUS_INVALID_PARAMETER
	}
	if open.pipe != nil {
		return c.writePipe(open, req, resp)
	}
	if status := open.require(writeDataRights); !status.IsSuccess() {
		return status
	}
	if open.isDir {
		return nt_status.NT_STATUS_INVALID_DEVICE_REQUEST
	}
	if uint32(len(req.Data)) > c.negotiatedWriteLimit() ||
		req.Offset > uint64(math.MaxInt64)-uint64(len(req.Data)) {
		return nt_status.NT_STATUS_INVALID_PARAMETER
	}
	if len(req.Data) == 0 {
		// MS-FSA 2.1.5.4 returns success before performing backing I/O.
		resp.command = commands.NewWriteResponse()
		return nt_status.NT_STATUS_SUCCESS
	}

	c.server.oplocks.breakOthers(open)
	locks := open.byteLocks
	locks.mutex.RLock()
	defer locks.mutex.RUnlock()
	bytes := byteRange{offset: req.Offset, length: uint64(len(req.Data))}
	if conflictsWithByteRange(locks.held, open, bytes, true, false) {
		return nt_status.NT_STATUS_FILE_LOCK_CONFLICT
	}
	n, err := open.file.WriteAt(req.Data, int64(req.Offset))
	if err != nil {
		return smb1.StatusForFSError(err)
	}
	answer := commands.NewWriteResponse()
	answer.Count = uint32(n)
	resp.command = answer
	return nt_status.NT_STATUS_SUCCESS
}

// flush answers FLUSH.
func (c *Connection) flush(r *request, resp *response) nt_status.NT_STATUS {
	req := r.command.(*commands.FlushRequest)
	open, status := c.openFor(r, req.FileId)
	if !status.IsSuccess() {
		return status
	}
	if err := open.file.Sync(); err != nil {
		return smb1.StatusForFSError(err)
	}
	resp.command = commands.NewFlushResponse()
	return nt_status.NT_STATUS_SUCCESS
}

// ioctl answers IOCTL. The secure negotiate validation and the named-pipe
// transceive are served.
func (c *Connection) ioctl(r *request, resp *response) nt_status.NT_STATUS {
	req := r.command.(*commands.IoctlRequest)
	if req.Flags != commands.SMB2_0_IOCTL_IS_FSCTL {
		return nt_status.NT_STATUS_NOT_SUPPORTED
	}
	// MS-SMB2 3.3.5.15: these connection-scoped controls use the all-ones
	// FileId sentinel rather than an open handle.
	switch req.CtlCode {
	case filesystem.FSCTL_DFS_GET_REFERRALS,
		filesystem.FSCTL_DFS_GET_REFERRALS_EX,
		filesystem.FSCTL_QUERY_NETWORK_INTERFACE_INFO,
		filesystem.FSCTL_VALIDATE_NEGOTIATE_INFO,
		filesystem.FSCTL_PIPE_WAIT:
		if req.FileId != relatedFileID {
			return nt_status.NT_STATUS_INVALID_PARAMETER
		}
	}
	switch req.CtlCode {
	case filesystem.FSCTL_VALIDATE_NEGOTIATE_INFO:
	case filesystem.FSCTL_PIPE_TRANSCEIVE:
		return c.transceivePipe(r, req, resp)
	case filesystem.FSCTL_QUERY_NETWORK_INTERFACE_INFO:
		return c.queryNetworkInterfaces(r, req, resp)
	case filesystem.FSCTL_DFS_GET_REFERRALS, filesystem.FSCTL_DFS_GET_REFERRALS_EX:
		config := c.server.config
		return dfs.EmptyNamespaceStatus(req.Input, req.CtlCode == filesystem.FSCTL_DFS_GET_REFERRALS_EX,
			config.DomainName, config.DNSDomainName)
	default:
		return nt_status.NT_STATUS_NOT_SUPPORTED
	}
	output, ok := c.validateNegotiateInfo(req.Input)
	if !ok {
		// MS-SMB2 3.3.5.15.12: the connection is terminated.
		c.terminate = true
		return nt_status.NT_STATUS_ACCESS_DENIED
	}
	answer := commands.NewIoctlResponse()
	answer.CtlCode = req.CtlCode
	answer.FileId = req.FileId
	answer.Output = output
	resp.command = answer
	return nt_status.NT_STATUS_SUCCESS
}
