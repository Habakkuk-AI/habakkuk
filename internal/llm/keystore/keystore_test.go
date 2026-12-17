package keystore

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/habakkuk-ai/habakkuk/internal/core/store"
)

func openTest(t *testing.T, dir string, master []byte) *Store {
	t.Helper()
	// control.db's earlier versions belong to other packages.
	var ms []store.Migration
	for v := 1; v < Migrations[0].Version; v++ {
		ms = append(ms, store.Migration{Version: v, SQL: "SELECT 1;"})
	}
	db, err := store.Open(context.Background(), filepath.Join(dir, "control.db"), append(ms, Migrations...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s, err := Open(context.Background(), db, master)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPutGetSurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	master := bytes.Repeat([]byte{7}, 32)
	s := openTest(t, dir, master)
	m, err := s.Put(context.Background(), "anthropic", "  sk-ant-secret-WXYZ \n", "")
	if err != nil {
		t.Fatal(err)
	}
	if m.Last4 != "WXYZ" || m.Source != SourcePasted {
		t.Fatalf("meta = %+v", m)
	}
	if got := s.Get("anthropic"); got != "sk-ant-secret-WXYZ" {
		t.Fatalf("Get = %q", got)
	}

	// The database never holds the key in the clear.
	var sealed []byte
	if err := s.db.QueryRow(`SELECT sealed FROM provider_keys WHERE provider = 'anthropic'`).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("sk-ant-secret")) {
		t.Fatal("key stored in the clear")
	}

	again, err := Open(context.Background(), s.db, master)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.Get("anthropic"); got != "sk-ant-secret-WXYZ" {
		t.Fatalf("after reopen Get = %q", got)
	}
}

func TestWrongMasterKeyIsUnreadable(t *testing.T) {
	dir := t.TempDir()
	s := openTest(t, dir, bytes.Repeat([]byte{1}, 32))
	if _, err := s.Put(context.Background(), "openai", "sk-proj-1234", ""); err != nil {
		t.Fatal(err)
	}
	other, err := Open(context.Background(), s.db, bytes.Repeat([]byte{2}, 32))
	if err != nil {
		t.Fatal(err)
	}
	if other.Get("openai") != "" {
		t.Fatal("a wrong master key opened the key")
	}
	if m, ok := other.Meta("openai"); !ok || !m.Unreadable || m.Last4 != "1234" {
		t.Fatalf("meta = %+v, %v", m, ok)
	}
}

func TestSealedKeyIsBoundToItsProvider(t *testing.T) {
	dir := t.TempDir()
	master := bytes.Repeat([]byte{3}, 32)
	s := openTest(t, dir, master)
	ctx := context.Background()
	if _, err := s.Put(ctx, "openai", "sk-openai-key", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, "openrouter", "sk-or-key", SourceOAuth); err != nil {
		t.Fatal(err)
	}
	// Copy openai's sealed value onto openrouter's row.
	if _, err := s.db.Exec(`UPDATE provider_keys SET sealed = (SELECT sealed FROM provider_keys WHERE provider = 'openai') WHERE provider = 'openrouter'`); err != nil {
		t.Fatal(err)
	}
	again, _ := Open(ctx, s.db, master)
	if again.Get("openrouter") != "" {
		t.Fatal("a key sealed for openai opened as openrouter's")
	}
}

func TestDelete(t *testing.T) {
	s := openTest(t, t.TempDir(), bytes.Repeat([]byte{4}, 32))
	ctx := context.Background()
	s.Put(ctx, "anthropic", "sk-ant-1", "")
	if ok, err := s.Delete(ctx, "anthropic"); err != nil || !ok {
		t.Fatalf("Delete = %v, %v", ok, err)
	}
	if s.Get("anthropic") != "" || len(s.List()) != 0 {
		t.Fatal("key still there")
	}
	if ok, _ := s.Delete(ctx, "anthropic"); ok {
		t.Fatal("second delete reported a key")
	}
}

func TestMasterKey(t *testing.T) {
	dir := t.TempDir()
	k1, err := MasterKey(dir, func(string) string { return "" })
	if err != nil || len(k1) != 32 {
		t.Fatalf("MasterKey = %d bytes, %v", len(k1), err)
	}
	fi, err := os.Stat(filepath.Join(dir, MasterKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("secret.key mode %v is readable by others", fi.Mode())
	}
	k2, _ := MasterKey(dir, nil)
	if !bytes.Equal(k1, k2) {
		t.Fatal("the master key changed between calls")
	}
	env := bytes.Repeat([]byte{9}, 32)
	k3, err := MasterKey(dir, func(n string) string {
		if n == EnvMasterKey {
			return base64.StdEncoding.EncodeToString(env)
		}
		return ""
	})
	if err != nil || !bytes.Equal(k3, env) {
		t.Fatalf("env master key not used: %v", err)
	}
	if _, err := MasterKey(dir, func(string) string { return "too-short" }); err == nil {
		t.Fatal("a bad HABAKKUK_SECRET_KEY was accepted")
	}
}

func TestLast4(t *testing.T) {
	for in, want := range map[string]string{"sk-abcdef": "cdef", "abc": "•••", " sk-xyz9 ": "xyz9"} {
		if got := Last4(in); got != want {
			t.Errorf("Last4(%q) = %q, want %q", in, got, want)
		}
	}
}
