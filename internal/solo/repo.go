package solo

import (
	"os"
	"path/filepath"
)

func discoverRepoRoot(start string) (string, error) {
	cur, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	for {
		gitPath := filepath.Join(cur, ".git")
		if _, err := os.Stat(gitPath); err == nil {
			return cur, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", errNotRepo()
		}
		cur = parent
	}
}

// discoverLedgerRoot keeps all linked worktrees in the same local Solo ledger.
// discoverRepoRoot still returns the current checkout for Git inspection.
func discoverLedgerRoot(start string) (string, error) {
	root, err := discoverRepoRoot(start)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(filepath.Join(root, ".git"))
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return root, nil
	}
	common, stderr, err := gitRun(root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", errGitError(stderr)
	}
	// Only a normal main checkout has a working directory alongside the
	// common .git directory. Never silently create a second worktree ledger.
	main := filepath.Dir(common)
	mainInfo, err := os.Stat(filepath.Join(main, ".git"))
	if filepath.Base(common) != ".git" || err != nil || !mainInfo.IsDir() {
		return "", errWith("UNSUPPORTED_WORKTREE", "Cannot locate the main checkout for this linked worktree.", false, "Run Solo in the main checkout")
	}
	return main, nil
}
