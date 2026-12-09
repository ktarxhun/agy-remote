package workspace

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "LC_ALL=C.UTF-8")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, string(out))
	}
	return string(out)
}

func initTestRepo(t *testing.T, dir string) {
	t.Helper()
	runGit(t, dir, "init")
	runGit(t, dir, "config", "user.email", "tester@example.com")
	runGit(t, dir, "config", "user.name", "Test User")
}

func TestValidatePathBlocksTraversalAndSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	sibling := filepath.Join(base, "root-evil")

	for _, d := range []string{root, outside, sibling} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	secretFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("top-secret\n"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	siblingFile := filepath.Join(sibling, "evil.txt")
	if err := os.WriteFile(siblingFile, []byte("evil\n"), 0o600); err != nil {
		t.Fatalf("write sibling: %v", err)
	}

	insideDir := filepath.Join(root, "proj")
	if err := os.MkdirAll(insideDir, 0o755); err != nil {
		t.Fatalf("mkdir inside: %v", err)
	}
	insideFile := filepath.Join(insideDir, "main.go")
	if err := os.WriteFile(insideFile, []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write inside: %v", err)
	}

	// Symlink inside root pointing to outside directory and file.
	escapeDirLink := filepath.Join(root, "escape-dir")
	if err := os.Symlink(outside, escapeDirLink); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}
	escapeFileLink := filepath.Join(insideDir, "escape-file")
	if err := os.Symlink(secretFile, escapeFileLink); err != nil {
		t.Fatalf("symlink file: %v", err)
	}
	danglingEscape := filepath.Join(root, "dangling-escape")
	if err := os.Symlink(filepath.Join(outside, "missing.txt"), danglingEscape); err != nil {
		t.Fatalf("dangling symlink: %v", err)
	}

	svc, err := NewService([]string{root}, filepath.Join(base, "attach"), 0)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	blocked := []string{
		"",
		"../outside",
		filepath.Join(root, "../outside"),
		filepath.Join(root, "../outside/secret.txt"),
		"/etc/passwd",
		sibling,
		siblingFile,
		escapeDirLink,
		filepath.Join(escapeDirLink, "secret.txt"),
		filepath.Join(escapeDirLink, "new-nonexistent.txt"),
		escapeFileLink,
		danglingEscape,
		escapeDirLink + "/..",
		filepath.Join(root, "missing-dir") + "/../escape-dir/secret.txt",
	}

	for _, p := range blocked {
		got, err := svc.ValidatePath(p)
		if !errors.Is(err, ErrPathOutsideWorkspace) {
			t.Errorf("ValidatePath(%q) = (%q, %v), want ErrPathOutsideWorkspace", p, got, err)
		}
	}

	// Valid paths (existing and non-existent leaf inside root) must succeed.
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("EvalSymlinks(root): %v", err)
	}
	validCases := []struct {
		in   string
		want string
	}{
		{root, resolvedRoot},
		{insideFile, filepath.Join(resolvedRoot, "proj", "main.go")},
		{filepath.Join(insideDir, "future", "file.txt"), filepath.Join(resolvedRoot, "proj", "future", "file.txt")},
	}
	for _, tc := range validCases {
		got, err := svc.ValidatePath(tc.in)
		if err != nil {
			t.Errorf("ValidatePath(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("ValidatePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestGitDiffHandlesModifiedUntrackedBinaryAndLargeFiles(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "ws")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir root: %v", err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	outsideFile := filepath.Join(outside, "leak.txt")
	if err := os.WriteFile(outsideFile, []byte("secret\n"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}

	repo := filepath.Join(root, "sample-repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	initTestRepo(t, repo)

	// Commit baseline files (including a dash-prefixed filename).
	if err := os.WriteFile(filepath.Join(repo, "app.go"), []byte("package main\n\nfunc main() {\n\tprintln(\"hi\")\n}\n"), 0o644); err != nil {
		t.Fatalf("write app.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "-dash.txt"), []byte("before\n"), 0o644); err != nil {
		t.Fatalf("write -dash.txt: %v", err)
	}
	runGit(t, repo, "add", "app.go", "--", "-dash.txt")
	runGit(t, repo, "commit", "-m", "initial")

	// 1. Modify committed files.
	if err := os.WriteFile(filepath.Join(repo, "app.go"), []byte("package main\n\nfunc main() {\n\tprintln(\"hello\")\n\tprintln(\"world\")\n}\n"), 0o644); err != nil {
		t.Fatalf("modify app.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "-dash.txt"), []byte("after\n"), 0o644); err != nil {
		t.Fatalf("modify -dash.txt: %v", err)
	}

	// 2. Untracked text file inside nested subdir.
	nestedDir := filepath.Join(repo, "notes")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatalf("mkdir notes: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nestedDir, "todo.txt"), []byte("first\nsecond\nthird\n"), 0o644); err != nil {
		t.Fatalf("write todo.txt: %v", err)
	}

	// 3. Untracked binary file with NUL bytes.
	binPayload := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x01, 0x02, 0x03}
	if err := os.WriteFile(filepath.Join(repo, "image.bin"), binPayload, 0o644); err != nil {
		t.Fatalf("write image.bin: %v", err)
	}

	// 4. Large untracked text file (> 512 KB) to assert diff truncation.
	largeLine := strings.Repeat("a", 120) + "\n"
	largeText := strings.Repeat(largeLine, 5000) // ~605 KB
	if err := os.WriteFile(filepath.Join(repo, "huge.txt"), []byte(largeText), 0o644); err != nil {
		t.Fatalf("write huge.txt: %v", err)
	}

	// 5. Symlink inside repo pointing outside.
	if err := os.Symlink(outsideFile, filepath.Join(repo, "leak-link.txt")); err != nil {
		t.Fatalf("symlink leak: %v", err)
	}

	svc, err := NewService([]string{root}, filepath.Join(base, "attach"), 0)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	ctx := context.Background()
	changed, err := svc.ListChangedFiles(ctx, repo)
	if err != nil {
		t.Fatalf("ListChangedFiles: %v", err)
	}

	byPath := make(map[string]ChangedFile, len(changed))
	for _, cf := range changed {
		byPath[cf.Path] = cf
	}

	appCF, ok := byPath["app.go"]
	if !ok {
		t.Fatalf("expected app.go in ListChangedFiles, got %+v", changed)
	}
	if appCF.Untracked || appCF.Binary || appCF.Added != 2 || appCF.Removed != 1 || appCF.Status != "M" {
		t.Errorf("app.go ChangedFile = %+v, want Status=M Untracked=false Binary=false Added=2 Removed=1", appCF)
	}

	dashCF, ok := byPath["-dash.txt"]
	if !ok {
		t.Fatalf("expected -dash.txt in ListChangedFiles, got %+v", changed)
	}
	if dashCF.Added != 1 || dashCF.Removed != 1 {
		t.Errorf("-dash.txt ChangedFile = %+v, want Added=1 Removed=1", dashCF)
	}

	todoCF, ok := byPath["notes/todo.txt"]
	if !ok {
		t.Fatalf("expected notes/todo.txt in ListChangedFiles, got %+v", changed)
	}
	if !todoCF.Untracked || todoCF.Binary || todoCF.Added != 3 || todoCF.Removed != 0 || todoCF.Status != "??" {
		t.Errorf("notes/todo.txt ChangedFile = %+v, want Untracked=true Binary=false Added=3 Removed=0 Status=??", todoCF)
	}

	binCF, ok := byPath["image.bin"]
	if !ok {
		t.Fatalf("expected image.bin in ListChangedFiles, got %+v", changed)
	}
	if !binCF.Untracked || !binCF.Binary {
		t.Errorf("image.bin ChangedFile = %+v, want Untracked=true Binary=true", binCF)
	}

	// Modified file diff.
	appDiff, err := svc.GetFileDiff(ctx, repo, "app.go")
	if err != nil {
		t.Fatalf("GetFileDiff(app.go): %v", err)
	}
	if appDiff.Binary || appDiff.Truncated {
		t.Errorf("app.go diff flags = %+v, want Binary=false Truncated=false", appDiff)
	}
	if !strings.Contains(appDiff.UnifiedDiff, "-	println(\"hi\")") || !strings.Contains(appDiff.UnifiedDiff, "+	println(\"hello\")") {
		t.Errorf("unexpected app.go diff:\n%s", appDiff.UnifiedDiff)
	}

	// Dash-prefixed file must not trigger git flag injection.
	dashDiff, err := svc.GetFileDiff(ctx, repo, "-dash.txt")
	if err != nil {
		t.Fatalf("GetFileDiff(-dash.txt): %v", err)
	}
	if !strings.Contains(dashDiff.UnifiedDiff, "-before") || !strings.Contains(dashDiff.UnifiedDiff, "+after") {
		t.Errorf("unexpected -dash.txt diff:\n%s", dashDiff.UnifiedDiff)
	}

	// Untracked text diff synthesis.
	todoDiff, err := svc.GetFileDiff(ctx, repo, "notes/todo.txt")
	if err != nil {
		t.Fatalf("GetFileDiff(notes/todo.txt): %v", err)
	}
	if todoDiff.Binary || todoDiff.Truncated {
		t.Errorf("notes/todo.txt diff flags = %+v, want Binary=false Truncated=false", todoDiff)
	}
	if !strings.Contains(todoDiff.UnifiedDiff, "--- /dev/null") ||
		!strings.Contains(todoDiff.UnifiedDiff, "+++ b/notes/todo.txt") ||
		!strings.Contains(todoDiff.UnifiedDiff, "+first") ||
		!strings.Contains(todoDiff.UnifiedDiff, "+third") {
		t.Errorf("unexpected untracked diff:\n%s", todoDiff.UnifiedDiff)
	}

	// Untracked binary file.
	binDiff, err := svc.GetFileDiff(ctx, repo, "image.bin")
	if err != nil {
		t.Fatalf("GetFileDiff(image.bin): %v", err)
	}
	if !binDiff.Binary {
		t.Errorf("image.bin diff Binary = false, want true")
	}

	// Large file diff truncation (> 512 KB).
	hugeDiff, err := svc.GetFileDiff(ctx, repo, "huge.txt")
	if err != nil {
		t.Fatalf("GetFileDiff(huge.txt): %v", err)
	}
	if !hugeDiff.Truncated {
		t.Errorf("huge.txt diff Truncated = false, want true")
	}
	if len(hugeDiff.UnifiedDiff) > MaxDiffBytes {
		t.Errorf("huge.txt UnifiedDiff len = %d, exceeds %d", len(hugeDiff.UnifiedDiff), MaxDiffBytes)
	}

	// Path traversal and symlink escape in GetFileDiff must fail.
	for _, evil := range []string{"../../etc/passwd", "../outside/leak.txt", "leak-link.txt", "/etc/passwd"} {
		if _, err := svc.GetFileDiff(ctx, repo, evil); !errors.Is(err, ErrPathOutsideWorkspace) {
			t.Errorf("GetFileDiff(%q) err = %v, want ErrPathOutsideWorkspace", evil, err)
		}
	}
}

func TestSaveAttachmentEnforces10MBCapAndSanitizesName(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "ws")
	attachDir := filepath.Join(base, "attachments")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir root: %v", err)
	}

	svc, err := NewService([]string{root}, attachDir, 0)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	// 10 MB + 1 byte must fail with ErrAttachmentTooLarge.
	tooBig := make([]byte, 10*1024*1024+1)
	if _, err := svc.SaveAttachment("thr-01", "big.bin", tooBig); !errors.Is(err, ErrAttachmentTooLarge) {
		t.Fatalf("SaveAttachment(10MB+1) err = %v, want ErrAttachmentTooLarge", err)
	}

	// Exact 10 MB boundary must succeed.
	exactMax := bytes.Repeat([]byte("A"), 10*1024*1024)
	maxPath, err := svc.SaveAttachment("thr-01", "exact.txt", exactMax)
	if err != nil {
		t.Fatalf("SaveAttachment(10MB) unexpected error: %v", err)
	}
	if _, err := os.Stat(maxPath); err != nil {
		t.Fatalf("stat saved 10MB file: %v", err)
	}

	// Traversal filename must be sanitized and stored safely with 0700 dir and 0600 file.
	payload := []byte("png-bytes")
	saved1, err := svc.SaveAttachment("sess_42", "../../evil.png", payload)
	if err != nil {
		t.Fatalf("SaveAttachment(../../evil.png): %v", err)
	}
	saved2, err := svc.SaveAttachment("sess_42", `..\..\evil.png`, []byte("second"))
	if err != nil {
		t.Fatalf("SaveAttachment(win traversal): %v", err)
	}
	if saved1 == saved2 {
		t.Fatalf("expected unique paths for repeated uploads, got %q", saved1)
	}

	resolvedAttachDir, err := filepath.EvalSymlinks(attachDir)
	if err != nil {
		t.Fatalf("EvalSymlinks(attachDir): %v", err)
	}
	expectedSessionDir := filepath.Join(resolvedAttachDir, "sess_42")
	if filepath.Dir(saved1) != expectedSessionDir {
		t.Errorf("saved dir = %q, want %q", filepath.Dir(saved1), expectedSessionDir)
	}
	if !strings.HasSuffix(filepath.Base(saved1), "evil.png") {
		t.Errorf("saved basename = %q, want suffix evil.png", filepath.Base(saved1))
	}
	if strings.Contains(filepath.Base(saved1), "..") {
		t.Errorf("saved basename contains ..: %q", filepath.Base(saved1))
	}

	dirInfo, err := os.Stat(expectedSessionDir)
	if err != nil {
		t.Fatalf("stat session dir: %v", err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Errorf("session dir mode = %o, want 0700", dirInfo.Mode().Perm())
	}

	fileInfo, err := os.Stat(saved1)
	if err != nil {
		t.Fatalf("stat saved file: %v", err)
	}
	if fileInfo.Mode().Perm() != 0o600 {
		t.Errorf("saved file mode = %o, want 0600", fileInfo.Mode().Perm())
	}

	gotBytes, err := os.ReadFile(saved1)
	if err != nil {
		t.Fatalf("read saved file: %v", err)
	}
	if !bytes.Equal(gotBytes, payload) {
		t.Errorf("saved content mismatch")
	}

	// Invalid sessionIDs must be rejected.
	for _, badSess := range []string{"", ".", "..", "../escape", "a/b", `a\b`, "bad\x00id"} {
		if _, err := svc.SaveAttachment(badSess, "ok.txt", []byte("x")); err == nil {
			t.Errorf("SaveAttachment(%q) expected error, got nil", badSess)
		}
	}
}

func TestListProjectsAndSearchFiles(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "ws")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir root: %v", err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}

	// Git project.
	gitProj := filepath.Join(root, "alpha-git")
	if err := os.MkdirAll(filepath.Join(gitProj, "internal"), 0o755); err != nil {
		t.Fatalf("mkdir alpha-git: %v", err)
	}
	initTestRepo(t, gitProj)
	runGit(t, gitProj, "checkout", "-b", "main")
	if err := os.WriteFile(filepath.Join(gitProj, ".gitignore"), []byte("ignored/\n*.log\n"), 0o644); err != nil {
		t.Fatalf("write gitignore: %v", err)
	}
	if err := os.WriteFile(filepath.Join(gitProj, "internal", "service.go"), []byte("package internal\n"), 0o644); err != nil {
		t.Fatalf("write service.go: %v", err)
	}
	runGit(t, gitProj, "add", ".gitignore", "internal/service.go")
	runGit(t, gitProj, "commit", "-m", "init")

	// Dirty changes + ignored artifacts.
	if err := os.WriteFile(filepath.Join(gitProj, "internal", "service.go"), []byte("package internal\n\nvar X = 1\n"), 0o644); err != nil {
		t.Fatalf("modify service.go: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(gitProj, "ignored"), 0o755); err != nil {
		t.Fatalf("mkdir ignored: %v", err)
	}
	if err := os.WriteFile(filepath.Join(gitProj, "ignored", "secret.txt"), []byte("skip\n"), 0o644); err != nil {
		t.Fatalf("write ignored: %v", err)
	}
	if err := os.WriteFile(filepath.Join(gitProj, "debug.log"), []byte("skip\n"), 0o644); err != nil {
		t.Fatalf("write log: %v", err)
	}

	// Non-git project with node_modules.
	plainProj := filepath.Join(root, "beta-plain")
	if err := os.MkdirAll(filepath.Join(plainProj, "node_modules", "pkg"), 0o755); err != nil {
		t.Fatalf("mkdir plain node_modules: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(plainProj, "src"), 0o755); err != nil {
		t.Fatalf("mkdir plain src: %v", err)
	}
	if err := os.WriteFile(filepath.Join(plainProj, "node_modules", "pkg", "index.js"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write nm file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(plainProj, "src", "app.ts"), []byte("export const a = 1;\n"), 0o644); err != nil {
		t.Fatalf("write app.ts: %v", err)
	}

	// Hidden dir, regular file, and symlink pointing outside must all be excluded from ListProjects.
	if err := os.MkdirAll(filepath.Join(root, ".hidden-dir"), 0o755); err != nil {
		t.Fatalf("mkdir hidden: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("hi"), 0o644); err != nil {
		t.Fatalf("write readme: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "outside-link")); err != nil {
		t.Fatalf("symlink outside: %v", err)
	}

	svc, err := NewService([]string{root}, filepath.Join(base, "attach"), 0)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	ctx := context.Background()
	projects, err := svc.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	if len(projects) != 2 {
		t.Fatalf("len(projects) = %d, want 2: %+v", len(projects), projects)
	}

	p0 := projects[0]
	if p0.Name != "alpha-git" || !p0.IsGitRepo || p0.GitBranch != "main" || p0.DirtyFiles != 1 || p0.AddedLines != 2 || p0.RemovedLines != 0 {
		t.Errorf("projects[0] = %+v, want alpha-git main dirty=1 +2/-0", p0)
	}
	p1 := projects[1]
	if p1.Name != "beta-plain" || p1.IsGitRepo || p1.DirtyFiles != 0 {
		t.Errorf("projects[1] = %+v, want beta-plain non-git", p1)
	}

	// SearchFiles on git repo respects .gitignore.
	gitMatches, err := svc.SearchFiles(ctx, gitProj, "", 50)
	if err != nil {
		t.Fatalf("SearchFiles(git): %v", err)
	}
	for _, m := range gitMatches {
		if strings.Contains(m, "ignored/") || strings.HasSuffix(m, ".log") {
			t.Errorf("SearchFiles leaked gitignored path: %q", m)
		}
	}
	srvMatches, err := svc.SearchFiles(ctx, gitProj, "service", 10)
	if err != nil {
		t.Fatalf("SearchFiles(service): %v", err)
	}
	if len(srvMatches) != 1 || srvMatches[0] != "internal/service.go" {
		t.Errorf("SearchFiles(service) = %v, want [internal/service.go]", srvMatches)
	}

	// SearchFiles on non-git repo skips node_modules.
	plainMatches, err := svc.SearchFiles(ctx, plainProj, "", 50)
	if err != nil {
		t.Fatalf("SearchFiles(plain): %v", err)
	}
	if len(plainMatches) != 1 || plainMatches[0] != "src/app.ts" {
		t.Errorf("SearchFiles(plain) = %v, want [src/app.ts]", plainMatches)
	}
}

func TestUnbornRepoStatusAndDiff(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "ws")
	repo := filepath.Join(root, "unborn")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	initTestRepo(t, repo)

	if err := os.WriteFile(filepath.Join(repo, "staged.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatalf("write staged.txt: %v", err)
	}
	runGit(t, repo, "add", "staged.txt")
	if err := os.WriteFile(filepath.Join(repo, "untracked.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write untracked.txt: %v", err)
	}

	svc, err := NewService([]string{root}, filepath.Join(base, "attach"), 0)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	ctx := context.Background()
	projects, err := svc.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	if len(projects) != 1 || !projects[0].IsGitRepo || projects[0].GitBranch == "" || projects[0].DirtyFiles != 2 || projects[0].AddedLines != 3 {
		t.Fatalf("unborn project info = %+v", projects)
	}

	diff, err := svc.GetFileDiff(ctx, repo, "staged.txt")
	if err != nil {
		t.Fatalf("GetFileDiff(staged.txt): %v", err)
	}
	if !strings.Contains(diff.UnifiedDiff, "+one") || !strings.Contains(diff.UnifiedDiff, "+two") {
		t.Errorf("unexpected staged unborn diff:\n%s", diff.UnifiedDiff)
	}
}

func TestGitDiffTrackedBinaryRenameDeleteAndTrackedLargeUTF8(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "ws")
	repo := filepath.Join(root, "edge-repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	initTestRepo(t, repo)

	if err := os.WriteFile(filepath.Join(repo, "clean.txt"), []byte("unchanged\n"), 0o644); err != nil {
		t.Fatalf("write clean.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "old name.txt"), []byte("alpha\nbeta\n"), 0o644); err != nil {
		t.Fatalf("write old name.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "todelete.txt"), []byte("bye\nworld\n"), 0o644); err != nil {
		t.Fatalf("write todelete.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "blob.bin"), []byte{0x00, 0x01, 0x02, 0x03}, 0o644); err != nil {
		t.Fatalf("write blob.bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tracked-big.txt"), []byte("header\n"), 0o644); err != nil {
		t.Fatalf("write tracked-big.txt: %v", err)
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "baseline")

	// Rename + modify file with space in name.
	runGit(t, repo, "mv", "old name.txt", "new name.txt")
	if err := os.WriteFile(filepath.Join(repo, "new name.txt"), []byte("alpha\nbeta\ngamma\n"), 0o644); err != nil {
		t.Fatalf("modify new name.txt: %v", err)
	}
	// Delete committed file.
	if err := os.Remove(filepath.Join(repo, "todelete.txt")); err != nil {
		t.Fatalf("remove todelete.txt: %v", err)
	}
	// Modify committed binary file.
	if err := os.WriteFile(filepath.Join(repo, "blob.bin"), []byte{0x00, 0x09, 0x08, 0x07, 0x06}, 0o644); err != nil {
		t.Fatalf("modify blob.bin: %v", err)
	}
	// Modify committed text file with >512 KB multi-byte UTF-8 Turkish text.
	utfLine := strings.Repeat("ğşüöçİ", 20) + "\n"
	if err := os.WriteFile(filepath.Join(repo, "tracked-big.txt"), []byte(strings.Repeat(utfLine, 3500)), 0o644); err != nil {
		t.Fatalf("modify tracked-big.txt: %v", err)
	}

	svc, err := NewService([]string{root}, filepath.Join(base, "attach"), 0)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	ctx := context.Background()

	changed, err := svc.ListChangedFiles(ctx, repo)
	if err != nil {
		t.Fatalf("ListChangedFiles: %v", err)
	}
	byPath := make(map[string]ChangedFile, len(changed))
	for _, cf := range changed {
		byPath[cf.Path] = cf
	}

	if rn, ok := byPath["new name.txt"]; !ok || rn.Added != 1 || rn.Removed != 0 {
		t.Errorf("renamed file entry = %+v (ok=%v), want new name.txt Added=1 Removed=0", rn, ok)
	}
	if dl, ok := byPath["todelete.txt"]; !ok || dl.Removed != 2 || dl.Status != "D" {
		t.Errorf("deleted file entry = %+v (ok=%v), want Status=D Removed=2", dl, ok)
	}
	if bf, ok := byPath["blob.bin"]; !ok || !bf.Binary {
		t.Errorf("binary file entry = %+v (ok=%v), want Binary=true", bf, ok)
	}

	binDiff, err := svc.GetFileDiff(ctx, repo, "blob.bin")
	if err != nil {
		t.Fatalf("GetFileDiff(blob.bin): %v", err)
	}
	if !binDiff.Binary {
		t.Errorf("blob.bin diff Binary = false, want true")
	}

	delDiff, err := svc.GetFileDiff(ctx, repo, "todelete.txt")
	if err != nil {
		t.Fatalf("GetFileDiff(todelete.txt): %v", err)
	}
	if !strings.Contains(delDiff.UnifiedDiff, "--- a/todelete.txt") || !strings.Contains(delDiff.UnifiedDiff, "+++ /dev/null") || !strings.Contains(delDiff.UnifiedDiff, "-bye") {
		t.Errorf("unexpected deletion diff:\n%s", delDiff.UnifiedDiff)
	}

	bigDiff, err := svc.GetFileDiff(ctx, repo, "tracked-big.txt")
	if err != nil {
		t.Fatalf("GetFileDiff(tracked-big.txt): %v", err)
	}
	if !bigDiff.Truncated {
		t.Errorf("tracked-big.txt Truncated = false, want true")
	}
	if len(bigDiff.UnifiedDiff) > MaxDiffBytes {
		t.Errorf("tracked-big.txt diff length %d exceeds MaxDiffBytes %d", len(bigDiff.UnifiedDiff), MaxDiffBytes)
	}
	if !utf8.ValidString(bigDiff.UnifiedDiff) {
		t.Errorf("tracked-big.txt diff was split mid-UTF-8 rune")
	}

	cleanDiff, err := svc.GetFileDiff(ctx, repo, "clean.txt")
	if err != nil {
		t.Fatalf("GetFileDiff(clean.txt): %v", err)
	}
	if cleanDiff.UnifiedDiff != "" || cleanDiff.Binary || cleanDiff.Truncated {
		t.Errorf("clean.txt diff = %+v, want empty clean FileDiff", cleanDiff)
	}

	if _, err := svc.GetFileDiff(ctx, repo, "does-not-exist.txt"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("GetFileDiff(does-not-exist.txt) err = %v, want os.ErrNotExist", err)
	}
}

func TestRelativeSymlinksLoopDefaultsAndDirectRepoRoot(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "ws")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(filepath.Join(root, "repo", "sub"), 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outside, "ext.txt"), []byte("ext\n"), 0o600); err != nil {
		t.Fatalf("write ext: %v", err)
	}

	repo := filepath.Join(root, "repo")
	initTestRepo(t, repo)
	targetInside := filepath.Join(repo, "target.txt")
	if err := os.WriteFile(targetInside, []byte("ok\n"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	runGit(t, repo, "add", "target.txt")
	runGit(t, repo, "commit", "-m", "init")

	// Relative symlink staying inside workspace vs escaping outside workspace.
	relOK := filepath.Join(repo, "sub", "rel-ok.txt")
	if err := os.Symlink("../target.txt", relOK); err != nil {
		t.Fatalf("symlink rel-ok: %v", err)
	}
	relEscape := filepath.Join(repo, "sub", "rel-escape.txt")
	if err := os.Symlink("../../../outside/ext.txt", relEscape); err != nil {
		t.Fatalf("symlink rel-escape: %v", err)
	}
	// Symlink loop inside workspace.
	loopA := filepath.Join(repo, "loopA")
	loopB := filepath.Join(repo, "loopB")
	if err := os.Symlink(loopB, loopA); err != nil {
		t.Fatalf("symlink loopA: %v", err)
	}
	if err := os.Symlink(loopA, loopB); err != nil {
		t.Fatalf("symlink loopB: %v", err)
	}

	// Unreadable directory outside workspace must return ErrPathOutsideWorkspace.
	lockedOutside := filepath.Join(base, "locked-outside")
	if err := os.MkdirAll(lockedOutside, 0o700); err != nil {
		t.Fatalf("mkdir locked: %v", err)
	}
	if err := os.Chmod(lockedOutside, 0o000); err != nil {
		t.Fatalf("chmod locked: %v", err)
	}
	defer func() { _ = os.Chmod(lockedOutside, 0o700) }()

	// Pass repo itself as allowedRoot to test single-repo root mode.
	svc, err := NewService([]string{repo}, "", 0)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	resolvedOK, err := svc.ValidatePath(relOK)
	if err != nil {
		t.Fatalf("ValidatePath(relOK): %v", err)
	}
	wantTarget, _ := filepath.EvalSymlinks(targetInside)
	if resolvedOK != wantTarget {
		t.Errorf("ValidatePath(relOK) = %q, want %q", resolvedOK, wantTarget)
	}

	if _, err := svc.ValidatePath(relEscape); !errors.Is(err, ErrPathOutsideWorkspace) {
		t.Errorf("ValidatePath(relEscape) err = %v, want ErrPathOutsideWorkspace", err)
	}
	if _, err := svc.ValidatePath(filepath.Join(lockedOutside, "secret")); !errors.Is(err, ErrPathOutsideWorkspace) {
		t.Errorf("ValidatePath(lockedOutside/secret) err = %v, want ErrPathOutsideWorkspace", err)
	}
	if _, err := svc.ValidatePath(loopA); err == nil {
		t.Errorf("ValidatePath(loopA) expected error, got nil")
	}

	projects, err := svc.ListProjects(context.Background())
	if err != nil {
		t.Fatalf("ListProjects(single repo root): %v", err)
	}
	if len(projects) != 1 || projects[0].Name != "repo" || !projects[0].IsGitRepo {
		t.Errorf("single repo root ListProjects = %+v", projects)
	}

	// Verify defaults when NewService receives nil allowedRoots and zero maxAttachBytes.
	defSvc, err := NewService(nil, "", 0)
	if err != nil {
		t.Fatalf("NewService defaults: %v", err)
	}
	if len(defSvc.allowedRoots) != 1 || defSvc.maxAttachBytes != DefaultMaxAttachBytes {
		t.Errorf("defaults = roots:%v maxAttach:%d", defSvc.allowedRoots, defSvc.maxAttachBytes)
	}
}

func TestGitDiffInternalSymlinksAndPreCleanTraversal(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "ws")
	outside := filepath.Join(base, "outside")
	repo := filepath.Join(root, "sym-repo")
	for _, d := range []string{repo, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	initTestRepo(t, repo)

	// Committed clean file and tracked symlink.
	if err := os.WriteFile(filepath.Join(repo, "app.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write app.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "other.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write other.go: %v", err)
	}
	if err := os.Symlink("app.go", filepath.Join(repo, "tracked-link")); err != nil {
		t.Fatalf("symlink tracked-link: %v", err)
	}
	runGit(t, repo, "add", "app.go", "other.go", "tracked-link")
	runGit(t, repo, "commit", "-m", "baseline")

	// Retarget tracked symlink inside repo.
	if err := os.Remove(filepath.Join(repo, "tracked-link")); err != nil {
		t.Fatalf("remove tracked-link: %v", err)
	}
	if err := os.Symlink("other.go", filepath.Join(repo, "tracked-link")); err != nil {
		t.Fatalf("retarget tracked-link: %v", err)
	}

	// Untracked internal symlink pointing to clean committed file app.go.
	if err := os.Symlink("app.go", filepath.Join(repo, "docs-link")); err != nil {
		t.Fatalf("symlink docs-link: %v", err)
	}
	// Untracked internal dangling symlink pointing to non-existent file inside repo.
	if err := os.Symlink("missing.txt", filepath.Join(repo, "broken-link")); err != nil {
		t.Fatalf("symlink broken-link: %v", err)
	}
	// Escaping symlink dir + escaping dangling symlink.
	if err := os.Symlink(outside, filepath.Join(repo, "escape-dir")); err != nil {
		t.Fatalf("symlink escape-dir: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "missing.txt"), filepath.Join(repo, "dangling-escape")); err != nil {
		t.Fatalf("symlink dangling-escape: %v", err)
	}

	svc, err := NewService([]string{root}, filepath.Join(base, "attach"), 0)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	ctx := context.Background()

	changed, err := svc.ListChangedFiles(ctx, repo)
	if err != nil {
		t.Fatalf("ListChangedFiles: %v", err)
	}
	byPath := make(map[string]ChangedFile, len(changed))
	for _, cf := range changed {
		byPath[cf.Path] = cf
	}

	if _, ok := byPath["docs-link"]; !ok {
		t.Fatalf("expected docs-link in ListChangedFiles, got %+v", changed)
	}
	if _, ok := byPath["broken-link"]; !ok {
		t.Fatalf("expected broken-link in ListChangedFiles, got %+v", changed)
	}
	if _, ok := byPath["tracked-link"]; !ok {
		t.Fatalf("expected tracked-link in ListChangedFiles, got %+v", changed)
	}

	// Untracked internal symlink must return its own mode 120000 diff, not target app.go.
	docsDiff, err := svc.GetFileDiff(ctx, repo, "docs-link")
	if err != nil {
		t.Fatalf("GetFileDiff(docs-link): %v", err)
	}
	if docsDiff.Path != "docs-link" {
		t.Errorf("docsDiff.Path = %q, want %q", docsDiff.Path, "docs-link")
	}
	if !strings.Contains(docsDiff.UnifiedDiff, "new file mode 120000") || !strings.Contains(docsDiff.UnifiedDiff, "+app.go") {
		t.Errorf("unexpected docs-link diff:\n%s", docsDiff.UnifiedDiff)
	}

	// Internal dangling symlink must return its own mode 120000 diff without os.ErrNotExist.
	brokenDiff, err := svc.GetFileDiff(ctx, repo, "broken-link")
	if err != nil {
		t.Fatalf("GetFileDiff(broken-link): %v", err)
	}
	if brokenDiff.Path != "broken-link" {
		t.Errorf("brokenDiff.Path = %q, want %q", brokenDiff.Path, "broken-link")
	}
	if !strings.Contains(brokenDiff.UnifiedDiff, "new file mode 120000") || !strings.Contains(brokenDiff.UnifiedDiff, "+missing.txt") {
		t.Errorf("unexpected broken-link diff:\n%s", brokenDiff.UnifiedDiff)
	}

	// Tracked modified symlink must return its own symlink diff, not other.go.
	trackedDiff, err := svc.GetFileDiff(ctx, repo, "tracked-link")
	if err != nil {
		t.Fatalf("GetFileDiff(tracked-link): %v", err)
	}
	if trackedDiff.Path != "tracked-link" {
		t.Errorf("trackedDiff.Path = %q, want %q", trackedDiff.Path, "tracked-link")
	}
	if !strings.Contains(trackedDiff.UnifiedDiff, "-app.go") || !strings.Contains(trackedDiff.UnifiedDiff, "+other.go") {
		t.Errorf("unexpected tracked-link diff:\n%s", trackedDiff.UnifiedDiff)
	}

	// escape-dir/../app.go must NOT pre-clean lexically to app.go; must fail containment.
	if _, err := svc.GetFileDiff(ctx, repo, "escape-dir/../app.go"); !errors.Is(err, ErrPathOutsideWorkspace) {
		t.Errorf("GetFileDiff(escape-dir/../app.go) err = %v, want ErrPathOutsideWorkspace", err)
	}
	if _, err := svc.GetFileDiff(ctx, repo, "dangling-escape"); !errors.Is(err, ErrPathOutsideWorkspace) {
		t.Errorf("GetFileDiff(dangling-escape) err = %v, want ErrPathOutsideWorkspace", err)
	}
}

func TestGetFileDiffUntrackedNestedDirectoryFile(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	repo := filepath.Join(root, "nested-untracked")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	initTestRepo(t, repo)

	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGit(t, repo, "add", "README.md")
	runGit(t, repo, "commit", "-m", "initial")

	nestedDir := filepath.Join(repo, "newdir", "sub")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	nestedFile := filepath.Join(nestedDir, "file.go")
	if err := os.WriteFile(nestedFile, []byte("package sub\n\nfunc Hello() {}\n"), 0o644); err != nil {
		t.Fatalf("write nested file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "newdir", "other.go"), []byte("package newdir\n"), 0o644); err != nil {
		t.Fatalf("write other file: %v", err)
	}

	svc, err := NewService([]string{root}, filepath.Join(root, ".attach"), DefaultMaxAttachBytes)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	diff, err := svc.GetFileDiff(ctx, repo, "newdir/sub/file.go")
	if err != nil {
		t.Fatalf("GetFileDiff(newdir/sub/file.go): %v", err)
	}
	if !strings.Contains(diff.UnifiedDiff, "new file mode 100644") || !strings.Contains(diff.UnifiedDiff, "+func Hello() {}") {
		t.Fatalf("expected synthesized untracked diff for nested file, got:\n%s", diff.UnifiedDiff)
	}
}

func TestListProjectsDegradesGracefullyOnBrokenGitRepo(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()

	goodRepo := filepath.Join(root, "alpha-good")
	if err := os.MkdirAll(goodRepo, 0o755); err != nil {
		t.Fatalf("mkdir goodRepo: %v", err)
	}
	initTestRepo(t, goodRepo)
	if err := os.WriteFile(filepath.Join(goodRepo, "a.txt"), []byte("ok\n"), 0o644); err != nil {
		t.Fatalf("write a.txt: %v", err)
	}
	runGit(t, goodRepo, "add", "a.txt")
	runGit(t, goodRepo, "commit", "-m", "init")

	brokenRepo := filepath.Join(root, "beta-broken")
	if err := os.MkdirAll(filepath.Join(brokenRepo, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir broken .git: %v", err)
	}
	// Empty/corrupt .git directory causes git status to fail; ListProjects must still succeed.

	svc, err := NewService([]string{root}, filepath.Join(root, ".attach"), DefaultMaxAttachBytes)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	projects, err := svc.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects aborted on broken git repo: %v", err)
	}
	if len(projects) != 2 {
		t.Fatalf("projects count = %d, want 2: %+v", len(projects), projects)
	}
	var foundBroken bool
	for _, p := range projects {
		if p.Name == "beta-broken" {
			foundBroken = true
			if !p.IsGitRepo || p.DirtyFiles != 0 || p.AddedLines != 0 || p.RemovedLines != 0 {
				t.Fatalf("unexpected degraded ProjectInfo for broken repo: %+v", p)
			}
		}
	}
	if !foundBroken {
		t.Fatalf("expected beta-broken in projects: %+v", projects)
	}
}

func TestDefaultAllowedRootPrefersProjectsDirAndFallsBackToHome(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)

	// Without $HOME/Projects, falls back to $HOME.
	if got := DefaultAllowedRoot(); got != fakeHome {
		t.Fatalf("DefaultAllowedRoot() without Projects = %q, want %q", got, fakeHome)
	}

	// With $HOME/Projects directory present, prefers $HOME/Projects.
	projectsDir := filepath.Join(fakeHome, "Projects")
	if err := os.MkdirAll(projectsDir, 0o755); err != nil {
		t.Fatalf("mkdir Projects: %v", err)
	}
	if got := DefaultAllowedRoot(); got != projectsDir {
		t.Fatalf("DefaultAllowedRoot() with Projects = %q, want %q", got, projectsDir)
	}
}
