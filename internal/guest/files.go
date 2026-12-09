package guest

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/inhere/gofer/internal/jobstore"
)

// textExts is the attachment suffix whitelist (设计「限额」: UTF-8 text only): documents, data and
// the usual source suffixes. The content is checked as UTF-8 too.
var textExts = map[string]bool{
	".md": true, ".txt": true, ".json": true, ".yaml": true, ".yml": true, ".toml": true, ".diff": true, ".patch": true,
	".go": true, ".py": true, ".js": true, ".ts": true, ".tsx": true, ".jsx": true, ".java": true, ".kt": true,
	".rs": true, ".c": true, ".h": true, ".cc": true, ".cpp": true, ".hpp": true, ".cs": true, ".rb": true,
	".php": true, ".swift": true, ".sh": true, ".sql": true, ".css": true, ".vue": true, ".proto": true,
	".ini": true, ".csv": true, ".log": true, ".xml": true, ".mod": true, ".sum": true,
}

// cleanFileName reduces a client-supplied name to a safe base name and checks the suffix.
func cleanFileName(raw string) (string, error) {
	base := path.Base(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"))
	var b strings.Builder
	for _, r := range base {
		switch {
		case r < 0x20 || r == 0x7f || strings.ContainsRune(`<>:"|?*`, r):
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	name := clip(b.String(), 100)
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") && !textExts[strings.ToLower(filepath.Ext(name))] {
		return "", fmt.Errorf("%w: a file needs a name with a text suffix", ErrInvalidInput)
	}
	if !textExts[strings.ToLower(filepath.Ext(name))] {
		return "", fmt.Errorf("%w: %q is not a text suffix gofer accepts (md, txt, json, yaml, toml, diff, patch, source files)", ErrInvalidInput, filepath.Ext(name))
	}
	return name, nil
}

// SaveFile stores one UTF-8 text file uploaded by a member. It is not attached to anything until a
// message names its id; the sweep deletes it after an hour otherwise.
func (s *Service) SaveFile(ctx context.Context, g Group, m Member, name string, r io.Reader) (FileRef, error) {
	return s.saveFile(g, m.ID, name, r, false)
}

// SaveOwnerFile stores a file the owner side attaches to a reply to one member.
func (s *Service) SaveOwnerFile(ctx context.Context, g Group, memberID, name string, r io.Reader) (FileRef, error) {
	if _, err := s.liveMember(g.ID, memberID); err != nil {
		return FileRef{}, err
	}
	return s.saveFile(g, memberID, name, r, true)
}

func (s *Service) saveFile(g Group, memberID, name string, r io.Reader, byOwner bool) (FileRef, error) {
	row, err := s.liveGroup(g.ID)
	if err != nil {
		return FileRef{}, err
	}
	if !byOwner {
		if _, err := s.liveMember(g.ID, memberID); err != nil {
			return FileRef{}, err
		}
	}
	g = groupOf(row)
	clean, err := cleanFileName(name)
	if err != nil {
		return FileRef{}, err
	}
	data, err := io.ReadAll(io.LimitReader(r, g.Limits.MaxFile+1))
	if err != nil {
		return FileRef{}, err
	}
	if int64(len(data)) > g.Limits.MaxFile {
		return FileRef{}, fmt.Errorf("%w: a file is at most %d bytes", ErrQuota, g.Limits.MaxFile)
	}
	if len(data) == 0 || !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return FileRef{}, fmt.Errorf("%w: a file has to be non-empty UTF-8 text", ErrInvalidInput)
	}
	unlock := s.locks.lock("g:" + g.ID + "|files")
	defer unlock()
	mu, err := s.store.GuestUsageOf(g.ID, memberID)
	if err != nil {
		return FileRef{}, err
	}
	gu, err := s.store.GuestUsageOf(g.ID, "")
	if err != nil {
		return FileRef{}, err
	}
	if mu.FileBytes+int64(len(data)) > g.Limits.MaxFilesPerMember || gu.FileBytes+int64(len(data)) > g.Limits.MaxFilesPerGroup {
		return FileRef{}, fmt.Errorf("%w: the file quota is used up", ErrQuota)
	}
	id := newFileID()
	dir := s.filesDir(g.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return FileRef{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, id), data, 0o600); err != nil {
		return FileRef{}, err
	}
	if _, err := s.store.InsertGuestFile(jobstore.GuestFile{ID: id, GroupID: g.ID, MemberID: memberID, Name: clean,
		Size: int64(len(data)), ByOwner: byOwner, CreatedAt: s.now().Unix()}); err != nil {
		_ = os.Remove(filepath.Join(dir, id))
		return FileRef{}, err
	}
	return FileRef{ID: id, Name: clean, Size: int64(len(data))}, nil
}

// OpenFile opens a stored file. A visitor (forOwner false) gets only a file of their own
// conversation — one they uploaded or one the owner side attached for them; the owner side gets
// any file of the group. Anything else is ErrNotFound, whether the id exists or not.
func (s *Service) OpenFile(ctx context.Context, g Group, memberID string, forOwner bool, fileID string) (FileRef, io.ReadCloser, error) {
	f, ok, err := s.store.GetGuestFile(g.ID, fileID)
	if err != nil {
		return FileRef{}, nil, err
	}
	if !ok || (!forOwner && f.MemberID != memberID) {
		return FileRef{}, nil, ErrNotFound
	}
	fh, err := os.Open(filepath.Join(s.filesDir(g.ID), f.ID))
	if err != nil {
		if os.IsNotExist(err) {
			return FileRef{}, nil, ErrNotFound
		}
		return FileRef{}, nil, err
	}
	return FileRef{ID: f.ID, Name: f.Name, Size: f.Size}, fh, nil
}

func (s *Service) readFile(groupID, fileID string) ([]byte, error) {
	return os.ReadFile(filepath.Join(s.filesDir(groupID), fileID))
}

// fileRefs resolves the file ids a message names into their references, requiring each to be an
// unattached upload of this member from the right side (the visitor's for an incoming message,
// the owner's for a reply). The store re-checks the same rule in the transaction that attaches
// them, so a race cannot slip one through.
func (s *Service) fileRefs(groupID, memberID string, byOwner bool, ids []string) ([]FileRef, error) {
	seen := map[string]bool{}
	refs := make([]FileRef, 0, len(ids))
	for _, id := range ids {
		if seen[id] {
			return nil, ErrFileInvalid
		}
		seen[id] = true
		f, ok, err := s.store.GetGuestFile(groupID, id)
		if err != nil {
			return nil, err
		}
		if !ok || f.MemberID != memberID || f.MsgID != 0 || f.ByOwner != byOwner {
			return nil, ErrFileInvalid
		}
		refs = append(refs, FileRef{ID: f.ID, Name: f.Name, Size: f.Size})
	}
	return refs, nil
}
