package server

import (
	"strings"
	"sync"

	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
)

// openRegistry records every open on the server, across connections, so a
// rename can move each open of the renamed file to its new name. Without it an
// open on another connection kept the old name, and its delete-on-close then
// removed whatever file was later created there.
type openRegistry struct {
	mutex sync.Mutex
	opens map[*Open]struct{}
	links map[openPath]*openLink
}

type openPath struct {
	share *Share
	path  string
}

// openLink tracks a single name, even if its file also has other hard links.
// The registry mutex protects the fields.
type openLink struct {
	key           openPath
	count         int
	pendingDelete *Open // original deleting open, kept for its entry identity
}

func newOpenRegistry() *openRegistry {
	return &openRegistry{opens: make(map[*Open]struct{}), links: make(map[openPath]*openLink)}
}

// add records an open.
func (r *openRegistry) add(open *Open, path string) {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	r.opens[open] = struct{}{}
	key := openPath{share: open.tree.namespace(), path: path}
	link := r.links[key]
	if link == nil {
		link = &openLink{key: key}
		r.links[key] = link
	}
	link.count++
	open.link = link
}

func directoryEntryPath(fs smb1.FileSystem, path string) string {
	if backend, ok := fs.(smb1.DirectoryEntryPathProvider); ok {
		if name, err := backend.DirectoryEntryPath(path); err == nil {
			return name
		}
	}
	return path
}

func (r *openRegistry) hasPendingEntry(scope *Share, path, entry string, includeParents bool) bool {
	return r.hasPendingPath(scope, entry, includeParents) ||
		path != entry && r.hasPendingPath(scope, path, includeParents)
}

// close forgets an open and returns the original deleting open on the last close.
// The caller holds the share's path mutex to exclude CREATE and rename.
func (r *openRegistry) close(open *Open, markDelete bool) *Open {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	delete(r.opens, open)
	link := open.link
	if markDelete && link.pendingDelete == nil {
		link.pendingDelete = open
	}
	link.count--
	if link.count != 0 {
		return nil
	}
	if r.links[link.key] == link {
		delete(r.links, link.key)
	}
	return link.pendingDelete
}

func (r *openRegistry) hasPendingPath(share *Share, path string, includeParents bool) bool {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	for {
		if link := r.links[openPath{share: share, path: path}]; link != nil && link.pendingDelete != nil {
			return true
		}
		if !includeParents || path == "" {
			return false
		}
		path = path[:max(strings.LastIndexByte(path, '/'), 0)]
	}
}

func (r *openRegistry) hasPendingOpen(open *Open) bool {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	return open.deleteOnClose || open.link.pendingDelete != nil
}

// holdsAt reports whether any open in the namespace names a path or lies beneath it.
func (r *openRegistry) holdsAt(scope *Share, path string) bool {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	for open := range r.opens {
		if _, under := renamedPath(open.currentPath(), path, path); open.tree.namespace() == scope && under {
			return true
		}
	}
	return false
}

// renameOpens moves every open of a renamed file to its new name: the file
// itself and, for a directory, everything beneath it. The path-keyed entries
// move in the same step so their keys match the path the open reports. The
// caller holds the share's path mutex across the rename.
func (s *Server) renameOpens(scope *Share, from, to, fromEntry, toEntry string) {
	s.shareModes.mutex.Lock()
	defer s.shareModes.mutex.Unlock()
	s.openFiles.mutex.Lock()
	defer s.openFiles.mutex.Unlock()

	type pathMove struct {
		open        *Open
		path, entry string
	}
	var moves []pathMove
	// Compute every move before changing the key shared by sibling opens.
	for open := range s.openFiles.opens {
		if open.tree.namespace() != scope {
			continue
		}
		old := open.currentPath()
		moved, spellingMoved := renamedPath(old, from, to)
		link := open.link
		entry, entryMoved := renamedPath(link.key.path, fromEntry, toEntry)
		entryMoved = entryMoved && s.openFiles.links[link.key] == link
		if !spellingMoved && !entryMoved {
			continue
		}
		if !spellingMoved {
			moved = to + entry[len(toEntry):]
		}
		if !entryMoved {
			entry = link.key.path
		}
		moves = append(moves, pathMove{open: open, path: moved, entry: entry})
	}
	for _, move := range moves {
		open, moved := move.open, move.path
		old := open.currentPath()
		oldKey, newKey := fileKey(open.tree.Share, old), fileKey(open.tree.Share, moved)
		if _, held := s.shareModes.opens[oldKey][open]; held {
			delete(s.shareModes.opens[oldKey], open)
			if len(s.shareModes.opens[oldKey]) == 0 {
				delete(s.shareModes.opens, oldKey)
			}
			if s.shareModes.opens[newKey] == nil {
				s.shareModes.opens[newKey] = make(map[*Open]struct{})
			}
			s.shareModes.opens[newKey][open] = struct{}{}
		}
		s.byteLocks.renameOpen(open, moved)
		link := open.link
		if link.key.path != move.entry {
			if s.openFiles.links[link.key] == link {
				delete(s.openFiles.links, link.key)
			}
			link.key.path = move.entry
			s.openFiles.links[link.key] = link
		}
		open.renamed.Store(&moved)
	}
}

// renamedPath returns where path is after from was renamed to to, and whether
// the rename moved it at all: path is from itself, or lies beneath it. The match
// is exact, case included, as the backends resolve a rename's source.
func renamedPath(path, from, to string) (string, bool) {
	if path == from {
		return to, true
	}
	if from != "" && strings.HasPrefix(path, from+"/") {
		return to + path[len(from):], true
	}
	return "", false
}
