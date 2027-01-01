package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"gamesync/internal/core"
)

// Real HTTP and the production desktop client on both sides, with an in-memory
// DAV namespace. In particular, a Pad sync may never PUT the desktop catalog.
type testDAV struct {
	mu      sync.Mutex
	files   map[string][]byte
	tags    map[string]string
	version int
}

func (d *testDAV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if user, pass, _ := r.BasicAuth(); user != "pad" || pass != "test-secret" {
		w.WriteHeader(401)
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	k := r.URL.Path
	tag := d.tags[k]
	switch r.Method {
	case "GET", "HEAD":
		if tag == "" {
			w.WriteHeader(404)
			return
		}
		w.Header().Set("ETag", tag)
		w.Write(d.files[k])
	case "PUT":
		if (tag != "" && r.Header.Get("If-None-Match") == "*") || (r.Header.Get("If-Match") != "" && r.Header.Get("If-Match") != tag) {
			w.WriteHeader(412)
			return
		}
		d.version++
		d.tags[k] = fmt.Sprintf("\"rev-%d\"", d.version)
		d.files[k], _ = io.ReadAll(r.Body)
		w.WriteHeader(201)
	case "DELETE":
		delete(d.files, k)
		delete(d.tags, k)
		w.WriteHeader(204)
	case "MKCOL":
		w.WriteHeader(201)
	default:
		w.WriteHeader(405)
	}
}

func TestPadDesktopRoundTrip(t *testing.T) {
	dav := &testDAV{files: map[string][]byte{}, tags: map[string]string{}}
	srv := httptest.NewServer(dav)
	defer srv.Close()
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	acct, err := core.NormalizeStorageAccount(core.StorageAccount{WebdavURL: srv.URL, WebdavUsername: "pad", WebdavPassword: "test-secret", Enabled: true, IsPrimary: true})
	must(err)
	client, err := core.NewWebdavClient(acct)
	must(err)
	gateway := &core.StorageGateway{Catalog: client, Objects: client}
	data, pc, pad := t.TempDir(), t.TempDir(), t.TempDir()
	game := core.Game{ID: "game1", Name: "测试", StorageAccountID: acct.ID, SavePath: pc, Sync: core.DefaultSyncConfig()}
	game.Sync.ExcludePatterns = []string{"*.log"}
	device := core.DeviceInfo{ID: "pc", Platform: "windows/amd64"}
	catalog := core.RemoteCatalog{Accounts: []core.StorageAccount{acct}, Games: []core.Game{game}}
	_, err = client.SaveRemoteCatalog(ctx, catalog, nil, device)
	must(err)
	catalogKey := "/GameSync/catalog/catalog.json"
	origTag := dav.tags[catalogKey]
	desktop := func() {
		t.Helper()
		summary, anchor, err := core.NewEngine().SyncGameWithGateway(ctx, device, game, gateway, "", nil)
		must(err)
		if summary.Status != "success" {
			t.Fatalf("desktop: %v", summary)
		}
		game.Anchor = anchor
	}
	req := request{Account: acct, Action: "list"}
	do := func(action string) reply {
		t.Helper()
		req.Action = action
		result, err := run(ctx, data, req)
		must(err)
		if action == "preview" {
			req.Token = result.Token
		}
		return result
	}
	check := func(action string) {
		t.Helper()
		r := do("preview")
		if len(r.Changes) != 1 || r.Changes[0].Action != action {
			t.Fatalf("want %s, got %v", action, r.Changes)
		}
	}
	write := func(root, content string) {
		must(os.MkdirAll(filepath.Join(root, "Saves"), 0700))
		must(os.WriteFile(filepath.Join(root, "Saves", "进度.sav"), []byte(content), 0600))
	}
	read := func(root string) string {
		b, err := os.ReadFile(filepath.Join(root, "Saves", "进度.sav"))
		must(err)
		return string(b)
	}
	write(pc, "from pc")
	desktop()
	if rows := do("list").Games; len(rows) != 1 || rows[0].Path != "" {
		t.Fatal(rows)
	}
	req.ID, req.Path = game.ID, pad
	check("download")
	if _, err := os.Stat(filepath.Join(pad, "Saves")); !os.IsNotExist(err) {
		t.Fatal("preview wrote to saves")
	}
	do("apply")
	if read(pad) != "from pc" || do("list").Games[0].Path == "" {
		t.Fatal("first pull or saved binding failed")
	}
	must(os.WriteFile(filepath.Join(pad, "debug.log"), []byte("excluded"), 0600))
	write(pad, "from pad")
	check("upload")
	write(pad, "changed while confirming")
	req.Action = "apply"
	if _, err := run(ctx, data, req); err == nil {
		t.Fatal("stale confirmation accepted")
	}
	check("upload")
	do("apply")
	desktop()
	if read(pc) != "changed while confirming" {
		t.Fatal("desktop did not receive Pad save")
	}
	write(pc, "new PC save")
	desktop()
	write(pad, "different Pad save")
	check("conflict")
	req.Action = "apply"
	if _, err := run(ctx, data, req); err == nil {
		t.Fatal("unresolved conflict accepted")
	}
	req.Choice = "remote"
	check("download")
	result := do("apply")
	if read(pad) != "new PC save" {
		t.Fatal("conflict resolution failed")
	}
	z, err := zip.OpenReader(result.Backup)
	must(err)
	defer z.Close()
	f, err := z.Open("Saves/进度.sav")
	must(err)
	defer f.Close()
	b, err := io.ReadAll(f)
	must(err)
	if string(b) != "different Pad save" {
		t.Fatal("original not backed up")
	}
	req.Choice = ""
	must(os.Remove(filepath.Join(pc, "Saves", "进度.sav")))
	desktop()
	check("delete_local")
	do("apply")
	if _, err := os.Stat(filepath.Join(pad, "Saves", "进度.sav")); !os.IsNotExist(err) {
		t.Fatal("delete failed")
	}
	if dav.tags[catalogKey] != origTag {
		t.Fatal("desktop catalog modified")
	}
	raw, err := os.ReadFile(filepath.Join(data, acct.ID, "bindings.json"))
	must(err)
	if bytes.Contains(raw, []byte(acct.WebdavPassword)) {
		t.Fatal("password persisted")
	}
	write(pc, "new")
	desktop()
	write(pad, "local")
	req.Choice = "local"
	check("upload")
	do("apply")
	desktop()
	if read(pc) != "local" {
		t.Fatal("local resolution failed")
	}
	req.Choice = ""
	req.Path = t.TempDir()
	check("download")
	// A stale selection cannot silently redirect objects to another account.
	catalog.Games[0].StorageAccountID = "elsewhere"
	_, err = client.SaveRemoteCatalog(ctx, catalog, nil, device)
	must(err)
	req.Action = "apply"
	if _, err := run(ctx, data, req); err == nil {
		t.Fatal("route change not rejected")
	}
	req.Action = "list"
	dataJSON, err := json.Marshal(do("list"))
	must(err)
	if strings.Contains(string(dataJSON), "test-secret") {
		t.Fatal("credential exposed")
	}
}

func TestPadProtectsPathsAndRoutes(t *testing.T) {
	root := t.TempDir()
	if _, err := saveDirectory(root, root); err == nil {
		t.Fatal("data dir accepted")
	}
	if _, err := saveDirectory(filepath.Dir(root), root); err == nil {
		t.Fatal("parent of data dir accepted")
	}
	m := func(name string) core.SyncManifest {
		return core.SyncManifest{Files: []core.ManifestFile{{Path: name, SHA256: strings.Repeat("0", 64)}}}
	}
	for _, path := range []string{"../save", "C:/file", "SAVES/a", "saves", "NUL.sav", "a\\b", "bad."} {
		if checkPaths(m("saves/a"), m(path)) == nil {
			t.Errorf("accepted %s", path)
		}
	}
	a, _ := core.NormalizeStorageAccount(core.StorageAccount{WebdavURL: "https://example.invalid", WebdavUsername: "pad", IsPrimary: true, Enabled: true})
	c := core.RemoteCatalog{Revision: 1, Accounts: []core.StorageAccount{a}}
	if _, err := primaryID(c, "wrong"); err == nil {
		t.Fatal("accepted a different namespace")
	}
	c.Handoff = &core.StorageHandoff{State: core.StorageHandoffPrepared, TargetAccountID: a.ID}
	if _, err := primaryID(c, a.ID); err == nil {
		t.Fatal("accepted a prepared migration")
	}
	c.Handoff = &core.StorageHandoff{State: core.StorageHandoffCommitted, TargetAccountID: "other"}
	if _, err := primaryID(c, a.ID); err == nil {
		t.Fatal("accepted a retired source")
	}
}
