package solo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

func normalizeScopes(scopes []string) ([]string, error) {
	out := make([]string, 0, len(scopes))
	seen := map[string]bool{}
	for _, raw := range scopes {
		p := strings.TrimSpace(raw)
		clean := path.Clean(p)
		if p == "" || strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\\:\x00\r\n*?[") ||
			clean == "." || strings.Contains("/"+p+"/", "/../") {
			return nil, ErrInvalidArgument(fmt.Sprintf("invalid scope %q: use a repository-relative file or directory, not a glob", raw))
		}
		if !seen[clean] {
			out = append(out, clean)
			seen[clean] = true
		}
	}
	sort.Strings(out)
	return out, nil
}

// SQLite uses ASCII case folding here so portable scopes also coordinate in
// ordinary case-insensitive checkouts. Compare complete path segments.
const scopeJoin = `
	JOIN tasks held ON held.id=r.task_id
	JOIN json_each(held.change_scope) h
	JOIN json_each(%s) p
	WHERE r.active=1 AND r.task_id<>%s
	AND (lower(rtrim(h.value,'/'))=lower(rtrim(p.value,'/'))
		OR instr(lower(rtrim(h.value,'/')),lower(rtrim(p.value,'/'))||'/')=1
		OR instr(lower(rtrim(p.value,'/')),lower(rtrim(h.value,'/'))||'/')=1)`

func checkScopeConflict(ctx context.Context, conn *sql.Conn, taskID string, scopes []string) error {
	if len(scopes) == 0 {
		return nil
	}
	var owner, worker, held, requested string
	q := `SELECT r.task_id,r.worker_id,h.value,p.value FROM reservations r ` +
		fmt.Sprintf(scopeJoin, "?", "?") + ` ORDER BY r.task_id,h.value,p.value LIMIT 1`
	err := conn.QueryRowContext(ctx, q, mustJSON(scopes), taskID).Scan(&owner, &worker, &held, &requested)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return errWith("SCOPE_CONFLICT", fmt.Sprintf("Scope %q overlaps %q held by %s (%s).", requested, held, owner, worker),
		false, "Choose non-overlapping work or wait for the reservation to be released")
}

func (a *App) AddSessionScopes(taskID string, added []string) (map[string]any, error) {
	if len(added) == 0 {
		return nil, ErrInvalidArgument("--paths is required")
	}
	return a.withDB(func(db *sql.DB) (map[string]any, error) {
		ctx := context.Background()
		var scopes []string
		err := withImmediateTx(ctx, db, func(conn *sql.Conn) error {
			var raw, worker string
			err := conn.QueryRowContext(ctx, `SELECT t.change_scope,r.worker_id FROM tasks t
				JOIN reservations r ON r.task_id=t.id AND r.active=1
				JOIN sessions s ON s.reservation_id=r.id AND s.ended_at IS NULL AND s.worktree_path IS NOT NULL
				WHERE t.id=?`, taskID).Scan(&raw, &worker)
			if errors.Is(err, sql.ErrNoRows) {
				return errNoActiveSession(taskID)
			}
			if err != nil {
				return err
			}
			old, err := parseJSONList[string](raw)
			if err != nil {
				return err
			}
			scopes, err = normalizeScopes(append(old, added...))
			if err != nil {
				return err
			}
			if err := checkScopeConflict(ctx, conn, taskID, scopes); err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `UPDATE tasks SET change_scope=?,version=version+1 WHERE id=?`, mustJSON(scopes), taskID); err != nil {
				return err
			}
			return writeAudit(ctx, conn, taskID, "session.scope.add", "agent", worker, map[string]any{"change_scope": old}, map[string]any{"change_scope": scopes})
		})
		return map[string]any{"task_id": taskID, "change_scope": scopes}, err
	})
}

func verifyScopeChanges(worktree, base string, scopes []string) ([]string, error) {
	if len(scopes) == 0 {
		return nil, nil
	}
	// Refuse to accidentally inspect the enclosing main checkout if the
	// managed worktree has been removed.
	_, markerErr := os.Stat(filepath.Join(worktree, ".git"))
	if worktree == "" || base == "" || markerErr != nil {
		return nil, errWith("SCOPE_CHECK_FAILED", "Cannot verify the task worktree or its original base.", false, "Inspect the task worktree before completing it")
	}
	gitPaths := [][]string{
		{"diff", "--no-ext-diff", "--no-renames", "--name-only", "-z", base, "HEAD", "--"},
		{"diff", "--no-ext-diff", "--no-renames", "--name-only", "-z", "--cached", "--"},
		{"diff", "--no-ext-diff", "--no-renames", "--name-only", "-z", "--"},
		{"ls-files", "--others", "--exclude-standard", "-z", "--"},
	}
	seen := map[string]bool{}
	for _, args := range gitPaths {
		cmd := exec.Command("git", args...)
		cmd.Dir = worktree
		raw, err := cmd.Output()
		if err != nil {
			return nil, errWith("SCOPE_CHECK_FAILED", fmt.Sprintf("Cannot inspect task changes: %v", err), false, "Inspect the task worktree and its base before retrying")
		}
		for _, name := range strings.Split(string(raw), "\x00") {
			if name != "" {
				seen[name] = true
			}
		}
	}
	files := make([]string, 0, len(seen))
	for name := range seen {
		files = append(files, name)
	}
	sort.Strings(files)
	for _, name := range files {
		covered := false
		for _, prefix := range scopes {
			if name == prefix || strings.HasPrefix(name, prefix+"/") {
				covered = true
				break
			}
		}
		if !covered {
			return nil, errWith("OUT_OF_SCOPE_CHANGES", fmt.Sprintf("Changed path %q is outside this task's reserved scope.", name), false,
				"Move unrelated changes to another task, or add a non-conflicting scope with solo session scope-add")
		}
	}
	return files, nil
}
