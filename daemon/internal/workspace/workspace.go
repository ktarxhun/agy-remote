// Package workspace provides allowlisted project browsing, symlink-safe path
// validation, Git diff inspection, .gitignore-aware file search, and a
// permission-hardened attachment vault.
package workspace

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

const (
	// DefaultMaxAttachBytes is the default 10 MB attachment size limit.
	DefaultMaxAttachBytes int64 = 10 * 1024 * 1024
	// MaxDiffBytes caps unified diff payloads returned by GetFileDiff at 512 KB.
	MaxDiffBytes = 512 * 1024

	defaultSearchLimit = 50
	maxSymlinkHops     = 40
)

// DefaultAllowedRoot returns the default workspace root allowed for browsing
// ($HOME/Projects when that directory exists, falling back to $HOME).
func DefaultAllowedRoot() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		if cwd, cwdErr := os.Getwd(); cwdErr == nil && cwd != "" {
			return cwd
		}
		return "."
	}
	projects := filepath.Join(home, "Projects")
	if info, statErr := os.Stat(projects); statErr == nil && info.IsDir() {
		return projects
	}
	return home
}

var (
	// ErrPathOutsideWorkspace is returned when a path escapes all allowed roots.
	ErrPathOutsideWorkspace = errors.New("workspace: path outside allowed workspace")
	// ErrAttachmentTooLarge is returned when an attachment exceeds maxAttachBytes.
	ErrAttachmentTooLarge = errors.New("workspace: attachment exceeds maximum allowed size")
	// ErrInvalidSessionID is returned when SaveAttachment receives an unsafe session ID.
	ErrInvalidSessionID = errors.New("workspace: invalid session id")
	// ErrInvalidRelativePath is returned when GetFileDiff receives an unsafe relative path.
	ErrInvalidRelativePath = errors.New("workspace: invalid relative file path")
	// ErrNotGitRepo is returned when git inspection is requested for a non-git directory.
	ErrNotGitRepo = errors.New("workspace: directory is not a git repository")
)

// ProjectInfo summarizes one discovered project directory inside allowedRoots.
type ProjectInfo struct {
	Name         string `json:"name"`
	Path         string `json:"path"`
	GitBranch    string `json:"git_branch"`
	IsGitRepo    bool   `json:"is_git_repo"`
	DirtyFiles   int    `json:"dirty_files"`
	AddedLines   int    `json:"added_lines"`
	RemovedLines int    `json:"removed_lines"`
}

// ChangedFile represents a single modified, staged, deleted, renamed, or untracked file.
type ChangedFile struct {
	Path      string `json:"path"`
	Status    string `json:"status"`
	Untracked bool   `json:"untracked"`
	Binary    bool   `json:"binary"`
	Added     int    `json:"added"`
	Removed   int    `json:"removed"`
}

// FileDiff holds the unified diff (or binary/truncation markers) for one file.
type FileDiff struct {
	Path        string `json:"path"`
	Binary      bool   `json:"binary"`
	Truncated   bool   `json:"truncated"`
	UnifiedDiff string `json:"unified_diff"`
}

// Service enforces workspace containment and serves project/git/attachment queries.
type Service struct {
	allowedRoots   []string
	attachDir      string
	maxAttachBytes int64
}

// NewService constructs a workspace Service with symlink-resolved allowedRoots,
// an attachment vault directory, and a per-attachment byte cap.
func NewService(allowedRoots []string, attachDir string, maxAttachBytes int64) (*Service, error) {
	if len(allowedRoots) == 0 {
		allowedRoots = []string{DefaultAllowedRoot()}
	}

	seen := make(map[string]struct{}, len(allowedRoots))
	resolvedRoots := make([]string, 0, len(allowedRoots))
	for _, root := range allowedRoots {
		if strings.TrimSpace(root) == "" || strings.ContainsRune(root, 0) {
			return nil, errors.New("workspace: allowed root must not be empty")
		}
		absRoot, err := filepath.Abs(root)
		if err != nil {
			return nil, fmt.Errorf("workspace: resolve root %q: %w", root, err)
		}
		resolved, err := resolveSymlinkPath(absRoot, nil)
		if err != nil {
			return nil, fmt.Errorf("workspace: resolve root %q: %w", root, err)
		}
		if _, dup := seen[resolved]; !dup {
			seen[resolved] = struct{}{}
			resolvedRoots = append(resolvedRoots, resolved)
		}
	}

	if strings.TrimSpace(attachDir) == "" {
		attachDir = filepath.Join(os.TempDir(), "agy-remote-attachments")
	}
	if strings.ContainsRune(attachDir, 0) {
		return nil, errors.New("workspace: invalid attachment directory")
	}
	absAttach, err := filepath.Abs(attachDir)
	if err != nil {
		return nil, fmt.Errorf("workspace: resolve attachDir: %w", err)
	}
	resolvedAttach, err := resolveSymlinkPath(absAttach, nil)
	if err != nil {
		return nil, fmt.Errorf("workspace: resolve attachDir: %w", err)
	}

	if maxAttachBytes <= 0 {
		maxAttachBytes = DefaultMaxAttachBytes
	}

	return &Service{
		allowedRoots:   resolvedRoots,
		attachDir:      resolvedAttach,
		maxAttachBytes: maxAttachBytes,
	}, nil
}

// ValidatePath cleans p, resolves all symlink components (including dangling
// symlinks and non-existent leaf segments), and verifies containment inside allowedRoots.
func (s *Service) ValidatePath(p string) (string, error) {
	if strings.TrimSpace(p) == "" || strings.ContainsRune(p, 0) {
		return "", ErrPathOutsideWorkspace
	}
	if !filepath.IsAbs(p) {
		return "", ErrPathOutsideWorkspace
	}

	resolved, err := resolveSymlinkPath(p, s.allowedRoots)
	if err != nil {
		if errors.Is(err, ErrPathOutsideWorkspace) {
			return "", ErrPathOutsideWorkspace
		}
		return "", err
	}
	if !isWithinAnyRoot(s.allowedRoots, resolved) {
		return "", ErrPathOutsideWorkspace
	}
	return resolved, nil
}

// ListProjects discovers projects inside allowedRoots, returning git metadata
// for repositories and skipping dot-entries, files, and escaping symlinks.
func (s *Service) ListProjects(ctx context.Context) ([]ProjectInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	seen := make(map[string]struct{})
	projects := make([]ProjectInfo, 0)

	addProject := func(projPath string) error {
		if _, exists := seen[projPath]; exists {
			return nil
		}
		seen[projPath] = struct{}{}
		info, err := s.inspectProject(ctx, projPath)
		if err != nil {
			return err
		}
		projects = append(projects, info)
		return nil
	}

	for _, root := range s.allowedRoots {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if isGitRepo(root) {
			if err := addProject(root); err != nil {
				return nil, err
			}
			continue
		}

		entries, err := os.ReadDir(root)
		if err != nil {
			return nil, fmt.Errorf("workspace: read root %q: %w", root, err)
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			name := entry.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}

			candidate := filepath.Join(root, name)
			resolved, err := s.ValidatePath(candidate)
			if err != nil {
				// Skip symlinks pointing outside allowedRoots.
				if errors.Is(err, ErrPathOutsideWorkspace) {
					continue
				}
				return nil, err
			}
			stat, err := os.Stat(resolved)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return nil, err
			}
			if !stat.IsDir() {
				continue
			}
			if err := addProject(resolved); err != nil {
				return nil, err
			}
		}
	}

	sort.Slice(projects, func(i, j int) bool {
		li := strings.ToLower(projects[i].Name)
		lj := strings.ToLower(projects[j].Name)
		if li != lj {
			return li < lj
		}
		return projects[i].Path < projects[j].Path
	})

	return projects, nil
}

func (s *Service) inspectProject(ctx context.Context, projPath string) (ProjectInfo, error) {
	info := ProjectInfo{
		Name: filepath.Base(projPath),
		Path: projPath,
	}
	if !isGitRepo(projPath) {
		return info, nil
	}

	info.IsGitRepo = true
	branch, err := gitBranch(ctx, projPath)
	if err == nil {
		info.GitBranch = branch
	}

	changed, err := listChangedFilesResolved(ctx, projPath)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return ProjectInfo{}, ctx.Err()
		}
		return info, nil
	}
	info.DirtyFiles = len(changed)
	for _, cf := range changed {
		info.AddedLines += cf.Added
		info.RemovedLines += cf.Removed
	}
	return info, nil
}

// SearchFiles searches projectPath for files matching query (respecting
// .gitignore via git ls-files when inside a git repo, or walking while skipping
// .git and node_modules otherwise).
func (s *Service) SearchFiles(ctx context.Context, projectPath, query string, limit int) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	resolvedProject, err := s.ValidatePath(projectPath)
	if err != nil {
		return nil, err
	}
	stat, err := os.Stat(resolvedProject)
	if err != nil {
		return nil, fmt.Errorf("workspace: stat project: %w", err)
	}
	if !stat.IsDir() {
		return nil, fmt.Errorf("workspace: project path is not a directory: %s", resolvedProject)
	}

	if limit <= 0 {
		limit = defaultSearchLimit
	}

	var files []string
	if isGitRepo(resolvedProject) {
		files, err = gitListSearchFiles(ctx, resolvedProject)
		if err != nil {
			files = nil
		}
	}
	if files == nil {
		files, err = walkSearchFiles(ctx, resolvedProject)
		if err != nil {
			return nil, err
		}
	}

	return filterAndRankFiles(files, query, limit), nil
}

func walkSearchFiles(ctx context.Context, root string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

func filterAndRankFiles(files []string, query string, limit int) []string {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		out := append([]string(nil), files...)
		sort.Strings(out)
		if len(out) > limit {
			out = out[:limit]
		}
		return out
	}

	tokens := strings.Fields(q)
	type scored struct {
		path string
		rank int
	}
	matches := make([]scored, 0)
	for _, f := range files {
		lowerPath := strings.ToLower(f)
		matched := true
		for _, tok := range tokens {
			if !strings.Contains(lowerPath, tok) {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}

		lowerBase := strings.ToLower(filepath.Base(f))
		rank := 3
		switch {
		case lowerBase == q:
			rank = 0
		case strings.HasPrefix(lowerBase, q):
			rank = 1
		case strings.Contains(lowerBase, q):
			rank = 2
		}
		matches = append(matches, scored{path: f, rank: rank})
	}

	sort.Slice(matches, func(i, j int) bool {
		if matches[i].rank != matches[j].rank {
			return matches[i].rank < matches[j].rank
		}
		if len(matches[i].path) != len(matches[j].path) {
			return len(matches[i].path) < len(matches[j].path)
		}
		return matches[i].path < matches[j].path
	})

	if len(matches) > limit {
		matches = matches[:limit]
	}
	out := make([]string, len(matches))
	for i, m := range matches {
		out[i] = m.path
	}
	return out
}

// SaveAttachment validates sessionID, sanitizes filename, enforces maxAttachBytes,
// and persists data into a 0700 session directory with a 0600 non-colliding file.
func (s *Service) SaveAttachment(sessionID, filename string, data []byte) (string, error) {
	if int64(len(data)) > s.maxAttachBytes {
		return "", ErrAttachmentTooLarge
	}
	if !isValidSessionID(sessionID) {
		return "", ErrInvalidSessionID
	}

	safeName := sanitizeAttachmentName(filename)
	prefix, err := randomHex(8)
	if err != nil {
		return "", fmt.Errorf("workspace: generate attachment prefix: %w", err)
	}
	storedName := prefix + "-" + safeName

	if err := os.MkdirAll(s.attachDir, 0o700); err != nil {
		return "", fmt.Errorf("workspace: create attach root: %w", err)
	}
	if err := os.Chmod(s.attachDir, 0o700); err != nil {
		return "", fmt.Errorf("workspace: chmod attach root: %w", err)
	}

	sessionDir := filepath.Join(s.attachDir, sessionID)
	if !isWithinRoot(s.attachDir, sessionDir) {
		return "", ErrInvalidSessionID
	}
	if err := os.MkdirAll(sessionDir, 0o700); err != nil {
		return "", fmt.Errorf("workspace: create session attach dir: %w", err)
	}
	if linfo, lErr := os.Lstat(sessionDir); lErr != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.IsDir() {
		return "", errors.New("workspace: unsafe session attachment directory")
	}
	if err := os.Chmod(sessionDir, 0o700); err != nil {
		return "", fmt.Errorf("workspace: chmod session attach dir: %w", err)
	}

	destPath := filepath.Join(sessionDir, storedName)
	f, err := os.OpenFile(destPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("workspace: create attachment file: %w", err)
	}

	writeErr := writeAll(f, data)
	chmodErr := f.Chmod(0o600)
	closeErr := f.Close()
	if writeErr != nil || chmodErr != nil || closeErr != nil {
		_ = os.Remove(destPath)
		if writeErr != nil {
			return "", fmt.Errorf("workspace: write attachment: %w", writeErr)
		}
		if chmodErr != nil {
			return "", fmt.Errorf("workspace: chmod attachment: %w", chmodErr)
		}
		return "", fmt.Errorf("workspace: close attachment: %w", closeErr)
	}

	return destPath, nil
}

func writeAll(f *os.File, data []byte) error {
	for len(data) > 0 {
		n, err := f.Write(data)
		if err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

func isASCIIAlphaNum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func isValidSessionID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	if id == "." || id == ".." || strings.HasPrefix(id, ".") || strings.Contains(id, "..") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !isASCIIAlphaNum(c) && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func sanitizeAttachmentName(raw string) string {
	// Normalize both POSIX and Windows separators before taking basename.
	normalized := strings.ReplaceAll(raw, `\`, "/")
	base := filepath.Base(normalized)

	var b strings.Builder
	b.Grow(len(base))
	for i := 0; i < len(base); i++ {
		c := base[i]
		if c < 0x20 || c == 0x7f {
			continue
		}
		if isASCIIAlphaNum(c) || c == '.' || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}

	cleaned := strings.TrimLeft(b.String(), ". ")
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return "attachment.bin"
	}
	if len(cleaned) > 100 {
		ext := filepath.Ext(cleaned)
		if len(ext) > 0 && len(ext) < 20 {
			stem := cleaned[:100-len(ext)]
			cleaned = stem + ext
		} else {
			cleaned = cleaned[:100]
		}
	}
	return cleaned
}

func randomHex(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// resolveSymlinkPath walks absPath left-to-right resolving symlinks (including
// dangling symlinks and symlink + ".." combinations) and supporting missing tails.
// When allowedRoots is non-nil, permission/notdir errors on paths that cannot
// reach any allowedRoot return ErrPathOutsideWorkspace.
func resolveSymlinkPath(absPath string, allowedRoots []string) (string, error) {
	vol := filepath.VolumeName(absPath)
	rootPrefix := vol + string(filepath.Separator)
	cur := rootPrefix

	rest := strings.TrimPrefix(absPath, rootPrefix)
	queue := splitPathSegments(rest)
	missingDepth := 0
	symlinksFollowed := 0

	for len(queue) > 0 {
		seg := queue[0]
		queue = queue[1:]

		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			if cur != rootPrefix {
				cur = filepath.Dir(cur)
				if missingDepth > 0 {
					missingDepth--
				}
			}
			continue
		}

		next := filepath.Join(cur, seg)
		if missingDepth > 0 {
			missingDepth++
			cur = next
			continue
		}

		info, err := os.Lstat(next)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				missingDepth = 1
				cur = next
				continue
			}
			if len(allowedRoots) > 0 && !canReachAnyRoot(allowedRoots, cur) {
				return "", ErrPathOutsideWorkspace
			}
			return "", err
		}

		if info.Mode()&os.ModeSymlink != 0 {
			symlinksFollowed++
			if symlinksFollowed > maxSymlinkHops {
				return "", fmt.Errorf("workspace: %w", syscall.ELOOP)
			}
			target, rErr := os.Readlink(next)
			if rErr != nil {
				if len(allowedRoots) > 0 && !canReachAnyRoot(allowedRoots, cur) {
					return "", ErrPathOutsideWorkspace
				}
				return "", rErr
			}

			var targetSegs []string
			if filepath.IsAbs(target) {
				tVol := filepath.VolumeName(target)
				tRoot := tVol + string(filepath.Separator)
				cur = tRoot
				targetSegs = splitPathSegments(strings.TrimPrefix(target, tRoot))
			} else {
				targetSegs = splitPathSegments(target)
			}

			newQueue := make([]string, 0, len(targetSegs)+len(queue))
			newQueue = append(newQueue, targetSegs...)
			newQueue = append(newQueue, queue...)
			queue = newQueue
			continue
		}

		cur = next
	}

	return filepath.Clean(cur), nil
}

func splitPathSegments(rel string) []string {
	if rel == "" {
		return nil
	}
	parts := strings.Split(rel, string(filepath.Separator))
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func canReachAnyRoot(allowedRoots []string, resolvedAncestor string) bool {
	for _, root := range allowedRoots {
		if isWithinRoot(root, resolvedAncestor) || isWithinRoot(resolvedAncestor, root) {
			return true
		}
	}
	return false
}

func isWithinAnyRoot(roots []string, candidate string) bool {
	for _, root := range roots {
		if isWithinRoot(root, candidate) {
			return true
		}
	}
	return false
}

func isWithinRoot(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	if filepath.IsAbs(rel) {
		return false
	}
	return true
}
