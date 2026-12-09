package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	sniffBytes             = 8000
	untrackedLineScanLimit = 16 * 1024 * 1024
)

// ListChangedFiles reports modified, staged, deleted, renamed, and untracked
// files inside projectPath along with binary indicators and line delta counts.
func (s *Service) ListChangedFiles(ctx context.Context, projectPath string) ([]ChangedFile, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	resolvedProject, err := s.ValidatePath(projectPath)
	if err != nil {
		return nil, err
	}
	if !isGitRepo(resolvedProject) {
		return nil, fmt.Errorf("%w: %s", ErrNotGitRepo, resolvedProject)
	}
	return listChangedFilesResolved(ctx, resolvedProject)
}

func listChangedFilesResolved(ctx context.Context, resolvedProject string) ([]ChangedFile, error) {
	statusOut, err := execGit(ctx, resolvedProject, "-c", "core.quotePath=false", "status", "--porcelain=v1", "-z", "-uall")
	if err != nil {
		return nil, err
	}

	entries := parsePorcelainZ(statusOut)
	if len(entries) == 0 {
		return []ChangedFile{}, nil
	}

	baseRef, err := gitBaseRef(ctx, resolvedProject)
	if err != nil {
		return nil, err
	}

	numstatOut, err := execGit(ctx, resolvedProject, "-c", "core.quotePath=false", "diff", "--numstat", "-z", baseRef)
	if err != nil {
		return nil, err
	}
	stats := parseNumstatZ(numstatOut)

	out := make([]ChangedFile, 0, len(entries))
	for _, entry := range entries {
		cf := ChangedFile{
			Path:      entry.path,
			Status:    entry.status,
			Untracked: entry.untracked,
		}
		if entry.untracked {
			fullPath := filepath.Join(resolvedProject, filepath.FromSlash(entry.path))
			binary, added := inspectUntrackedFile(fullPath)
			cf.Binary = binary
			cf.Added = added
		} else if st, ok := stats[entry.path]; ok {
			cf.Binary = st.binary
			cf.Added = st.added
			cf.Removed = st.removed
		}
		out = append(out, cf)
	}
	return out, nil
}

// GetFileDiff returns the unified diff for relFile inside projectPath,
// synthesizing diffs for untracked text files, detecting binary files, and
// capping diff payloads at MaxDiffBytes (512 KB).
func (s *Service) GetFileDiff(ctx context.Context, projectPath, relFile string) (FileDiff, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	resolvedProject, err := s.ValidatePath(projectPath)
	if err != nil {
		return FileDiff{}, err
	}
	if !isGitRepo(resolvedProject) {
		return FileDiff{}, fmt.Errorf("%w: %s", ErrNotGitRepo, resolvedProject)
	}

	gitRel, fullTarget, err := s.validateRepoFile(resolvedProject, relFile)
	if err != nil {
		return FileDiff{}, err
	}

	// Check porcelain status for this single file using `--` to block flag injection.
	statusOut, err := execGit(ctx, resolvedProject, "-c", "core.quotePath=false", "status", "--porcelain=v1", "-z", "-uall", "--", gitRel)
	if err != nil {
		return FileDiff{}, err
	}
	entries := parsePorcelainZ(statusOut)
	for _, entry := range entries {
		if entry.path == gitRel && entry.untracked {
			return synthesizeUntrackedDiff(fullTarget, gitRel)
		}
	}

	baseRef, err := gitBaseRef(ctx, resolvedProject)
	if err != nil {
		return FileDiff{}, err
	}

	numstatOut, err := execGit(ctx, resolvedProject, "-c", "core.quotePath=false", "diff", "--numstat", "-z", baseRef, "--", gitRel)
	if err != nil {
		return FileDiff{}, err
	}
	stats := parseNumstatZ(numstatOut)
	if st, ok := stats[gitRel]; ok && st.binary {
		return FileDiff{Path: gitRel, Binary: true}, nil
	}

	rawDiff, truncated, err := runGitDiffBounded(ctx, resolvedProject, []string{
		"-c", "core.quotePath=false",
		"diff", "--no-ext-diff", baseRef, "--", gitRel,
	}, MaxDiffBytes)
	if err != nil {
		return FileDiff{}, err
	}

	if isGitBinaryDiffOutput(rawDiff) || (!truncated && fileLooksBinary(fullTarget)) {
		return FileDiff{Path: gitRel, Binary: true}, nil
	}

	if len(rawDiff) == 0 {
		// Distinguish unmodified tracked file from completely non-existent file.
		if _, statErr := os.Lstat(fullTarget); errors.Is(statErr, os.ErrNotExist) {
			if _, lsErr := execGit(ctx, resolvedProject, "ls-files", "--error-unmatch", "--", gitRel); lsErr != nil {
				return FileDiff{}, fmt.Errorf("workspace: file not found %q: %w", gitRel, os.ErrNotExist)
			}
		}
	}

	return FileDiff{
		Path:        gitRel,
		Binary:      false,
		Truncated:   truncated,
		UnifiedDiff: string(rawDiff),
	}, nil
}

func (s *Service) validateRepoFile(resolvedProject, relFile string) (gitRel string, leafTarget string, err error) {
	if strings.TrimSpace(relFile) == "" || strings.ContainsRune(relFile, 0) {
		return "", "", ErrInvalidRelativePath
	}
	slashNorm := strings.ReplaceAll(relFile, `\`, "/")
	if strings.HasPrefix(slashNorm, "/") || filepath.IsAbs(relFile) {
		return "", "", ErrPathOutsideWorkspace
	}

	rawSegs := strings.Split(slashNorm, "/")
	segs := make([]string, 0, len(rawSegs))
	for _, seg := range rawSegs {
		if seg != "" {
			segs = append(segs, seg)
		}
	}
	if len(segs) == 0 {
		return "", "", ErrInvalidRelativePath
	}

	// Walk segments left-to-right from resolvedProject without pre-cleaning "..".
	// Intermediate symlinks are resolved and checked for containment inside
	// resolvedProject; the leaf itself is NOT dereferenced so GetFileDiff can
	// inspect internal symlinks, while its resolved target is still verified to
	// stay inside resolvedProject and allowedRoots.
	cur := resolvedProject
	missingDepth := 0

	for i, seg := range segs {
		isLeaf := i == len(segs)-1

		if seg == "." {
			if isLeaf {
				return "", "", ErrInvalidRelativePath
			}
			continue
		}
		if seg == ".." {
			if cur == resolvedProject || !isWithinRoot(resolvedProject, filepath.Dir(cur)) {
				return "", "", ErrPathOutsideWorkspace
			}
			cur = filepath.Dir(cur)
			if missingDepth > 0 {
				missingDepth--
			}
			if isLeaf && cur == resolvedProject {
				return "", "", ErrInvalidRelativePath
			}
			continue
		}

		next := filepath.Join(cur, seg)
		if missingDepth > 0 {
			missingDepth++
			cur = next
			continue
		}

		info, lErr := os.Lstat(next)
		if lErr != nil {
			if errors.Is(lErr, os.ErrNotExist) {
				missingDepth = 1
				cur = next
				continue
			}
			if !isWithinRoot(resolvedProject, cur) {
				return "", "", ErrPathOutsideWorkspace
			}
			return "", "", lErr
		}

		if info.Mode()&os.ModeSymlink != 0 {
			resolvedTarget, rErr := resolveSymlinkPath(next, s.allowedRoots)
			if rErr != nil {
				if errors.Is(rErr, ErrPathOutsideWorkspace) {
					return "", "", ErrPathOutsideWorkspace
				}
				return "", "", rErr
			}
			if !isWithinRoot(resolvedProject, resolvedTarget) || !isWithinAnyRoot(s.allowedRoots, resolvedTarget) {
				return "", "", ErrPathOutsideWorkspace
			}
			if isLeaf {
				// Preserve the unresolved leaf path for GetFileDiff.
				cur = next
			} else {
				cur = resolvedTarget
			}
			continue
		}

		cur = next
	}

	relFromProject, err := filepath.Rel(resolvedProject, cur)
	if err != nil || relFromProject == "." || relFromProject == ".." || strings.HasPrefix(relFromProject, ".."+string(filepath.Separator)) {
		return "", "", ErrPathOutsideWorkspace
	}
	return filepath.ToSlash(relFromProject), cur, nil
}

type porcelainEntry struct {
	path      string
	status    string
	untracked bool
}

func parsePorcelainZ(out []byte) []porcelainEntry {
	var entries []porcelainEntry
	tokens := bytes.Split(out, []byte{0})
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if len(tok) < 4 {
			continue
		}
		xy := string(tok[:2])
		if tok[2] != ' ' {
			continue
		}
		p := filepath.ToSlash(string(tok[3:]))
		x, y := tok[0], tok[1]
		if x == 'R' || x == 'C' || y == 'R' || y == 'C' {
			// Consume source path token emitted immediately after destination path in -z mode.
			if i+1 < len(tokens) {
				i++
			}
		}
		entries = append(entries, porcelainEntry{
			path:      p,
			status:    strings.TrimSpace(xy),
			untracked: xy == "??",
		})
	}
	return entries
}

type numstatEntry struct {
	added   int
	removed int
	binary  bool
}

func parseNumstatZ(out []byte) map[string]numstatEntry {
	stats := make(map[string]numstatEntry)
	tokens := bytes.Split(out, []byte{0})
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if len(tok) == 0 {
			continue
		}
		parts := bytes.SplitN(tok, []byte{'\t'}, 3)
		if len(parts) != 3 {
			continue
		}
		addStr := string(parts[0])
		remStr := string(parts[1])
		pathStr := string(parts[2])

		if pathStr == "" {
			// Rename/copy entry in --numstat -z: empty 3rd field followed by old\0new\0.
			if i+2 >= len(tokens) {
				break
			}
			pathStr = string(tokens[i+2])
			i += 2
		}

		pathStr = filepath.ToSlash(pathStr)
		if addStr == "-" && remStr == "-" {
			stats[pathStr] = numstatEntry{binary: true}
			continue
		}
		added, _ := strconv.Atoi(addStr)
		removed, _ := strconv.Atoi(remStr)
		stats[pathStr] = numstatEntry{added: added, removed: removed}
	}
	return stats
}

func inspectUntrackedFile(fullPath string) (binary bool, addedLines int) {
	linfo, err := os.Lstat(fullPath)
	if err != nil {
		return false, 0
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		// Untracked symlink inside workspace: treat link string as 1 line without reading target.
		return false, 1
	}
	if linfo.IsDir() {
		return false, 0
	}

	f, err := os.Open(fullPath)
	if err != nil {
		return false, 0
	}
	defer f.Close()

	buf := make([]byte, 32*1024)
	var totalRead int64
	var lastByte byte
	firstChunk := true

	for totalRead < untrackedLineScanLimit {
		n, rErr := f.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if bytes.IndexByte(chunk, 0) >= 0 {
				return true, 0
			}
			if firstChunk {
				firstChunk = false
				sniffLen := min(len(chunk), 512)
				ct := http.DetectContentType(chunk[:sniffLen])
				if !strings.HasPrefix(ct, "text/") {
					return true, 0
				}
			}
			addedLines += bytes.Count(chunk, []byte{'\n'})
			lastByte = chunk[n-1]
			totalRead += int64(n)
		}
		if rErr != nil {
			break
		}
	}

	if totalRead > 0 && lastByte != '\n' {
		addedLines++
	}
	return false, addedLines
}

func synthesizeUntrackedDiff(fullPath, gitRel string) (FileDiff, error) {
	linfo, err := os.Lstat(fullPath)
	if err != nil {
		return FileDiff{}, fmt.Errorf("workspace: stat untracked file: %w", err)
	}
	if linfo.IsDir() {
		return FileDiff{}, fmt.Errorf("workspace: %q is a directory", gitRel)
	}

	if linfo.Mode()&os.ModeSymlink != 0 {
		target, rErr := os.Readlink(fullPath)
		if rErr != nil {
			return FileDiff{}, fmt.Errorf("workspace: readlink %q: %w", gitRel, rErr)
		}
		diff := fmt.Sprintf("diff --git a/%s b/%s\nnew file mode 120000\n--- /dev/null\n+++ b/%s\n@@ -0,0 +1 @@\n+%s\n\\ No newline at end of file\n", gitRel, gitRel, gitRel, target)
		return FileDiff{Path: gitRel, UnifiedDiff: diff}, nil
	}

	f, err := os.Open(fullPath)
	if err != nil {
		return FileDiff{}, fmt.Errorf("workspace: open untracked file: %w", err)
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, int64(MaxDiffBytes)+1))
	if err != nil {
		return FileDiff{}, fmt.Errorf("workspace: read untracked file: %w", err)
	}

	hasMore := len(raw) > MaxDiffBytes
	if hasMore {
		raw = raw[:MaxDiffBytes]
	}

	if isBinaryBytes(raw) {
		return FileDiff{Path: gitRel, Binary: true}, nil
	}

	var b strings.Builder
	b.Grow(min(len(raw)+256, MaxDiffBytes+256))
	fmt.Fprintf(&b, "diff --git a/%s b/%s\nnew file mode 100644\n--- /dev/null\n+++ b/%s\n", gitRel, gitRel, gitRel)

	if len(raw) > 0 {
		lines := strings.Split(string(raw), "\n")
		endsWithNewline := raw[len(raw)-1] == '\n'
		if endsWithNewline {
			lines = lines[:len(lines)-1]
		}
		fmt.Fprintf(&b, "@@ -0,0 +1,%d @@\n", len(lines))
		for _, line := range lines {
			b.WriteByte('+')
			b.WriteString(line)
			b.WriteByte('\n')
			if b.Len() > MaxDiffBytes {
				break
			}
		}
		if !endsWithNewline && !hasMore && b.Len() <= MaxDiffBytes {
			b.WriteString("\\ No newline at end of file\n")
		}
	}

	diffStr := b.String()
	truncated := hasMore || len(diffStr) > MaxDiffBytes
	if len(diffStr) > MaxDiffBytes {
		diffStr = string(truncateUTF8([]byte(diffStr), MaxDiffBytes))
	}

	return FileDiff{
		Path:        gitRel,
		Binary:      false,
		Truncated:   truncated,
		UnifiedDiff: diffStr,
	}, nil
}

func isBinaryBytes(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return true
	}
	sniffLen := min(len(data), 512)
	ct := http.DetectContentType(data[:sniffLen])
	return !strings.HasPrefix(ct, "text/")
}

func fileLooksBinary(fullPath string) bool {
	linfo, err := os.Lstat(fullPath)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || linfo.IsDir() {
		return false
	}
	f, err := os.Open(fullPath)
	if err != nil {
		return false
	}
	defer f.Close()

	buf := make([]byte, sniffBytes)
	n, _ := io.ReadFull(f, buf)
	if n == 0 {
		return false
	}
	return isBinaryBytes(buf[:n])
}

func isGitBinaryDiffOutput(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	lines := bytes.Split(raw, []byte{'\n'})
	for _, line := range lines {
		if bytes.HasPrefix(line, []byte("@@ ")) {
			// Real unified diff hunk reached; not a binary summary.
			return false
		}
		if bytes.HasPrefix(line, []byte("Binary files ")) && bytes.HasSuffix(line, []byte(" differ")) {
			return true
		}
		if bytes.Equal(line, []byte("GIT binary patch")) {
			return true
		}
	}
	return false
}

func truncateUTF8(data []byte, maxBytes int) []byte {
	if len(data) <= maxBytes {
		return data
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(data[n]) {
		n--
	}
	if n == 0 {
		return data[:maxBytes]
	}
	return data[:n]
}

func isGitRepo(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

func gitBranch(ctx context.Context, dir string) (string, error) {
	out, err := execGit(ctx, dir, "symbolic-ref", "--short", "HEAD")
	if err == nil {
		if b := strings.TrimSpace(string(out)); b != "" {
			return b, nil
		}
	}
	out, err = execGit(ctx, dir, "rev-parse", "--short", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func gitBaseRef(ctx context.Context, dir string) (string, error) {
	if _, err := execGit(ctx, dir, "rev-parse", "--verify", "HEAD"); err == nil {
		return "HEAD", nil
	}
	out, err := execGit(ctx, dir, "hash-object", "-t", "tree", "/dev/null")
	if err != nil {
		return "", fmt.Errorf("workspace: compute empty tree: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func gitListSearchFiles(ctx context.Context, dir string) ([]string, error) {
	out, err := execGit(ctx, dir, "-c", "core.quotePath=false", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	tokens := bytes.Split(out, []byte{0})
	files := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		if len(tok) == 0 {
			continue
		}
		files = append(files, filepath.ToSlash(string(tok)))
	}
	return files, nil
}

func execGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	fullArgs := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	cmd.Env = append(os.Environ(), "LC_ALL=C.UTF-8")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail != "" {
			return nil, fmt.Errorf("workspace: git %s: %w: %s", strings.Join(args, " "), err, detail)
		}
		return nil, fmt.Errorf("workspace: git %s: %w", strings.Join(args, " "), err)
	}
	return stdout.Bytes(), nil
}

func runGitDiffBounded(ctx context.Context, dir string, args []string, maxBytes int) ([]byte, bool, error) {
	cmdCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	fullArgs := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(cmdCtx, "git", fullArgs...)
	cmd.Env = append(os.Environ(), "LC_ALL=C.UTF-8")

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, fmt.Errorf("workspace: git diff stdout pipe: %w", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return nil, false, fmt.Errorf("workspace: start git diff: %w", err)
	}

	raw, readErr := io.ReadAll(io.LimitReader(stdout, int64(maxBytes)+1))
	truncated := len(raw) > maxBytes
	if truncated {
		cancel()
		_ = stdout.Close()
		_ = cmd.Wait()
		return truncateUTF8(raw, maxBytes), true, nil
	}

	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, false, fmt.Errorf("workspace: read git diff: %w", readErr)
	}
	if waitErr != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail != "" {
			return nil, false, fmt.Errorf("workspace: git diff: %w: %s", waitErr, detail)
		}
		return nil, false, fmt.Errorf("workspace: git diff: %w", waitErr)
	}
	return raw, false, nil
}
