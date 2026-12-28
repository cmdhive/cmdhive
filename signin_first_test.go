package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A new install where nobody is signed in: the first tab still has an account
// to show, signing in to it works, and the tab then runs on it, all without a
// restart.
func TestFirstTabSignedOut(t *testing.T) {
	root, home := tempRoot(t), t.TempDir()
	t.Setenv("AIT_FAKE_CLI", "1")
	t.Setenv("AIT_FAKE_HOME", filepath.Join(home, ".claude"))
	store, _ := newStoreAt(root, home)
	registry["claude"] = fakeChat{registry["claude"].(*claude)}
	app := NewApp(store)
	done := make(chan map[string]any, 8)
	app.emit = func(name string, d ...any) {
		if name == "signin" {
			if e := d[0].(map[string]any); e["done"] == true {
				done <- e
			}
		}
	}
	if n := len(store.AccountsOf("claude")); n != 0 {
		t.Fatalf("a new install starts with %d accounts", n)
	}
	for id := 1; id <= 2; id++ { // a second tab must not add a second account
		if _, err := app.Open(OpenRequest{ID: id, Profile: "claude", Cols: 80, Rows: 24}); err != nil {
			t.Fatal(err)
		}
		defer app.Close(id)
	}
	claudeRow := func() AccountView {
		t.Helper()
		var rows []AccountView
		for _, v := range app.Accounts(1) {
			if v.Provider == "claude" {
				rows = append(rows, v)
			}
		}
		if len(rows) != 1 || !rows[0].Current {
			t.Fatalf("accounts of the tab: %+v", rows)
		}
		return rows[0]
	}
	v := claudeRow()
	if v.Status != "signed out" {
		t.Fatalf("status before signing in: %+v", v)
	}
	os.MkdirAll(store.Home(Account{ID: v.ID, Provider: "claude"}), 0o755)
	if err := app.SignIn(v.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-done:
		if e["ok"] != true {
			t.Fatalf("sign-in: %v", e)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("sign-in never finished")
	}
	if err := app.Switch(1, v.ID); err != nil {
		t.Fatal(err)
	}
	if v = claudeRow(); v.Status != "ready" {
		t.Fatalf("status after signing in: %+v", v)
	}
}

// An agent login the user removed from Cmdhive is not saved again by a tab.
func TestEnsureMainKeepsRemovedLoginOut(t *testing.T) {
	store, _ := newStoreAt(tempRoot(t), t.TempDir())
	p := fakeChat{registry["claude"].(*claude)}
	a := store.ensureMain(p)
	if err := store.RemoveAccount(a.ID); err != nil {
		t.Fatal(err)
	}
	store.ensureMain(p)
	if got := store.AccountsOf("claude"); len(got) != 0 {
		t.Fatalf("the removed login came back: %+v", got)
	}
}
