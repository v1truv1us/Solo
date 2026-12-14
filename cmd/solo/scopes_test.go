package main

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"solo/internal/solo"
)

func TestScopeWorkflow(t *testing.T) {
	withSetup(t, func(app *solo.App, root string) {
		runOK := func(args ...string) map[string]any {
			t.Helper()
			raw, err := runCapture(app, args)
			if err != nil {
				t.Fatalf("%v: %v\n%s", args, err, raw)
			}
			return parseResponse(t, raw)["data"].(map[string]any)
		}
		runErr := func(code string, args ...string) {
			t.Helper()
			raw, err := runCapture(app, args)
			var resp *solo.Error
			if !errors.As(err, &resp) || resp.Code != code {
				t.Fatalf("%v: want %s, got %v\n%s", args, code, err, raw)
			}
		}
		makeTask := func(title, scope string) string {
			resp := runOK("task", "create", "--title", title, "--scope", scope)
			id := resp["task"].(map[string]any)["id"].(string)
			runOK("task", "ready", id, "--version", "1")
			return id
		}
		first := makeTask("account recovery", "internal/auth/")
		overlap := makeTask("rename sessions", "internal/auth/session.go")
		disjoint := makeTask("author page", "internal/authors")
		runErr("INVALID_ARGUMENT", "task", "create", "--title", "bad path", "--scope", "internal/../README.md")
		claim := runOK("session", "start", first, "--worker", "claude-code")
		if got := runOK("task", "list", "--available")["total"]; got != float64(1) {
			t.Fatalf("available total = %v", got)
		}
		runErr("SCOPE_CONFLICT", "session", "start", overlap, "--worker", "opencode")
		runOK("session", "start", disjoint, "--worker", "opencode")
		wt := filepath.Join(root, claim["worktree_path"].(string))
		t.Chdir(wt)
		runOK("task", "show", first)
		runErr("SCOPE_CONFLICT", "session", "scope-add", first, "--paths", "internal/authors")
		runOK("session", "scope-add", first, "--paths", "docs/auth.md", "--json")
		put := func(p string) {
			t.Helper()
			p = filepath.Join(wt, p)
			if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("changed\n"), 0644); err != nil {
				t.Fatal(err)
			}
		}
		put("internal/auth/new.go")
		mustGit(t, wt, "add", "internal/auth/new.go")
		mustGit(t, wt, "commit", "-m", "within scope")
		put("docs/auth.md")
		mustGit(t, wt, "add", "docs/auth.md")
		put("README.md")
		runErr("OUT_OF_SCOPE_CHANGES", "session", "end", first, "--result", "completed", "--files", "internal/auth/new.go")
		runErr("OUT_OF_SCOPE_CHANGES", "handoff", "create", first, "--summary", "would release the claim")
		runErr("SCOPE_CONFLICT", "session", "start", overlap, "--worker", "opencode")
		mustGit(t, wt, "restore", "README.md")
		put("outside.txt")
		runErr("OUT_OF_SCOPE_CHANGES", "session", "end", first, "--result", "completed")
		if err := os.Remove(filepath.Join(wt, "outside.txt")); err != nil {
			t.Fatal(err)
		}
		runOK("session", "end", first, "--result", "completed")
		runOK("session", "start", overlap, "--worker", "opencode")
	})
}

func TestScopedClaimsRace(t *testing.T) {
	withSetup(t, func(app *solo.App, _ string) {
		for _, scope := range []string{"internal/auth", "internal/auth/session.go"} {
			r, err := app.CreateTask(solo.CreateTaskInput{Title: scope, ChangeScope: []string{scope}})
			if err != nil {
				t.Fatal(err)
			}
			id := r["task"].(map[string]any)["id"].(string)
			if _, err := app.ForceReady(id, 1); err != nil {
				t.Fatal(err)
			}
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		results := make(chan error, 2)
		for _, id := range []string{"T-1", "T-2"} {
			wg.Add(1)
			go func() { defer wg.Done(); <-start; _, err := app.StartSession(id, id, 0, 0); results <- err }()
		}
		close(start)
		wg.Wait()
		close(results)
		ok, blocked := 0, 0
		for err := range results {
			var resp *solo.Error
			switch {
			case err == nil:
				ok++
			case errors.As(err, &resp) && resp.Code == "SCOPE_CONFLICT":
				blocked++
			default:
				t.Fatal(err)
			}
		}
		if ok != 1 || blocked != 1 {
			t.Fatalf("want 1 claim and 1 scope conflict: got %d, %d", ok, blocked)
		}
	})
}

func TestScopedHandoffReusesWorktree(t *testing.T) {
	withSetup(t, func(app *solo.App, root string) {
		task, err := app.CreateTask(solo.CreateTaskInput{Title: "write docs", ChangeScope: []string{"docs"}})
		if err != nil {
			t.Fatal(err)
		}
		id := task["task"].(map[string]any)["id"].(string)
		if _, err := app.ForceReady(id, 1); err != nil {
			t.Fatal(err)
		}
		first, err := app.StartSession(id, "claude-code", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		wt := filepath.Join(root, first["worktree_path"].(string))
		t.Chdir(wt)
		if err := os.Mkdir("docs", 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile("docs/guide.md", []byte("unfinished\n"), 0644); err != nil {
			t.Fatal(err)
		}
		handoff, err := app.CreateHandoff(id, "Started a guide", "Review examples", "opencode", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := app.StartSession(id, "codex", 0, 0); err == nil {
			t.Fatal("unexpected worker claimed named handoff")
		}
		resumed, err := app.StartSession(id, "opencode", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if resumed["worktree_path"] != first["worktree_path"] {
			t.Fatal("handoff replaced the worktree")
		}
		b, err := os.ReadFile("docs/guide.md")
		if err != nil || string(b) != "unfinished\n" {
			t.Fatalf("handoff lost edits: %q %v", b, err)
		}
		h, err := app.ShowHandoff(handoff["handoff_id"].(string))
		if err != nil || h["handoff"].(map[string]any)["status"] != "accepted" {
			t.Fatalf("handoff not accepted: %v %v", h, err)
		}
		if _, err := app.EndSession(id, "completed", "", nil, nil, ""); err != nil {
			t.Fatal(err)
		}
	})
}
