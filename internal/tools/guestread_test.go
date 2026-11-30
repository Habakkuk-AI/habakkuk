package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A guest reads only inside the workspace; the owner reads anywhere.
func TestGuestReadsStayInWorkspace(t *testing.T) {
	r, env := setup(t, ModeFull, nil)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(env.Workspace, "notes.txt"), []byte("team notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(filepath.Dir(env.Workspace), "secret.env")
	if err := os.WriteFile(secret, []byte("TOKEN=hunter2"), 0o600); err != nil {
		t.Fatal(err)
	}
	linked := runtime.GOOS != "windows" && os.Symlink(secret, filepath.Join(env.Workspace, "link.env")) == nil

	// The owner's turn reads outside the workspace as before.
	if res := r.Execute(ctx, env, call("read_file", map[string]any{"path": secret})); res.IsError || !strings.Contains(res.Text, "hunter2") {
		t.Fatalf("owner read outside the workspace: %+v", res)
	}

	env.Policy = &Policy{Channel: "slack", Guest: true}
	if res := r.Execute(ctx, env, call("read_file", map[string]any{"path": "notes.txt"})); res.IsError || !strings.Contains(res.Text, "team notes") {
		t.Fatalf("guest read inside the workspace: %+v", res)
	}
	if res := r.Execute(ctx, env, call("list_dir", map[string]any{})); res.IsError {
		t.Fatalf("guest list_dir of the workspace: %+v", res)
	}

	denied := []struct {
		name  string
		tool  string
		input map[string]any
	}{
		{"absolute path", "read_file", map[string]any{"path": secret}},
		{"dot-dot path", "read_file", map[string]any{"path": "../secret.env"}},
		{"home path", "read_file", map[string]any{"path": "~/.ssh/id_ed25519"}},
		{"list outside", "list_dir", map[string]any{"path": filepath.Dir(env.Workspace)}},
		{"search outside", "search_files", map[string]any{"pattern": "TOKEN", "path": filepath.Dir(env.Workspace)}},
		{"process list", "process_list", map[string]any{}},
	}
	if linked {
		denied = append(denied, struct {
			name  string
			tool  string
			input map[string]any
		}{"link out of the workspace", "read_file", map[string]any{"path": "link.env"}})
	}
	for _, d := range denied {
		res := r.Execute(ctx, env, call(d.tool, d.input))
		if !res.IsError {
			t.Errorf("%s: a guest's %s was allowed: %q", d.name, d.tool, res.Text)
			continue
		}
		if strings.Contains(res.Text, "hunter2") {
			t.Errorf("%s: the secret reached the guest: %q", d.name, res.Text)
		}
	}
}

// A guest of an agent with no workspace reads nothing.
func TestGuestWithoutWorkspaceReadsNothing(t *testing.T) {
	env := &Env{Policy: &Policy{Guest: true}}
	if _, err := env.ReadPath("/etc/hostname"); err == nil {
		t.Fatal("a guest read a file with no workspace set")
	}
}
