package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- 模拟 DAV 服务器 ----

type fakeDavFile struct {
	data []byte
	etag string
}

type fakeDavServer struct {
	mu                     sync.Mutex
	files                  map[string]*fakeDavFile
	collections            map[string]bool
	noETag                 bool // 不返回 ETag 且忽略条件头，模拟不支持 CAS 的服务器
	quotaUsed              int64
	etagSeq                int
	methodCount            map[string]int
	propfindDepths         []string
	propfindStatuses       map[string]int
	rejectInfinitePropfind bool
	afterGet               func(path string) // GET 响应之后触发，模拟并发写
	afterPut               func(path string) // PUT 成功之后触发，模拟无 ETag 场景的并发写
	username               string
	password               string
}

func newFakeDavServer() *fakeDavServer {
	return &fakeDavServer{
		files:            map[string]*fakeDavFile{},
		collections:      map[string]bool{"/": true},
		quotaUsed:        -1,
		methodCount:      map[string]int{},
		propfindStatuses: map[string]int{},
		username:         "alice",
		password:         "secret",
	}
}

func parentOf(path string) string {
	index := strings.LastIndex(strings.TrimRight(path, "/"), "/")
	if index <= 0 {
		return "/"
	}
	return path[:index]
}

// setFile 直接改写服务器上的文件（模拟另一台设备的并发写入）
func (s *fakeDavServer) setFile(path string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.etagSeq++
	s.files[path] = &fakeDavFile{data: data, etag: fmt.Sprintf("%q", fmt.Sprintf("v%d", s.etagSeq))}
}

func (s *fakeDavServer) setPropfindStatus(path string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if status == 0 {
		delete(s.propfindStatuses, path)
		return
	}
	s.propfindStatuses[path] = status
}

func (s *fakeDavServer) setRejectInfinitePropfind(reject bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rejectInfinitePropfind = reject
}

func (s *fakeDavServer) propfindDepthSnapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.propfindDepths...)
}

func (s *fakeDavServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	user, pass, ok := r.BasicAuth()
	if !ok || user != s.username || pass != s.password {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	s.mu.Lock()
	s.methodCount[r.Method]++
	s.mu.Unlock()

	path := r.URL.Path
	switch r.Method {
	case "MKCOL":
		s.handleMkcol(w, path)
	case http.MethodGet, http.MethodHead:
		s.handleGet(w, r, path)
	case http.MethodPut:
		s.handlePut(w, r, path)
	case http.MethodDelete:
		s.handleDelete(w, path)
	case "PROPFIND":
		s.handlePropfind(w, r, path)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *fakeDavServer) handleMkcol(w http.ResponseWriter, path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.collections[path] || s.files[path] != nil {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !s.collections[parentOf(path)] {
		w.WriteHeader(http.StatusConflict)
		return
	}
	s.collections[path] = true
	w.WriteHeader(http.StatusCreated)
}

func (s *fakeDavServer) handleGet(w http.ResponseWriter, r *http.Request, path string) {
	s.mu.Lock()
	file := s.files[path]
	hook := s.afterGet
	noETag := s.noETag
	s.mu.Unlock()
	if file == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if !noETag {
		w.Header().Set("ETag", file.etag)
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(file.data)
	}
	if hook != nil && r.Method == http.MethodGet {
		hook(path)
	}
}

func (s *fakeDavServer) handlePut(w http.ResponseWriter, r *http.Request, path string) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	if !s.collections[parentOf(path)] {
		s.mu.Unlock()
		w.WriteHeader(http.StatusConflict)
		return
	}
	existing := s.files[path]
	if !s.noETag {
		if r.Header.Get("If-None-Match") == "*" && existing != nil {
			s.mu.Unlock()
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		if match := r.Header.Get("If-Match"); match != "" && (existing == nil || existing.etag != match) {
			s.mu.Unlock()
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
	}
	s.etagSeq++
	s.files[path] = &fakeDavFile{data: body, etag: fmt.Sprintf("%q", fmt.Sprintf("v%d", s.etagSeq))}
	hook := s.afterPut
	s.mu.Unlock()
	w.WriteHeader(http.StatusCreated)
	if hook != nil {
		hook(path)
	}
}

func (s *fakeDavServer) handleDelete(w http.ResponseWriter, path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files[path] != nil {
		delete(s.files, path)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if s.collections[path] {
		// WebDAV 语义：删除集合即递归删除全部子项
		delete(s.collections, path)
		prefix := path + "/"
		for key := range s.files {
			if strings.HasPrefix(key, prefix) {
				delete(s.files, key)
			}
		}
		for key := range s.collections {
			if strings.HasPrefix(key, prefix) {
				delete(s.collections, key)
			}
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func (s *fakeDavServer) handlePropfind(w http.ResponseWriter, r *http.Request, path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	depth := r.Header.Get("Depth")
	s.propfindDepths = append(s.propfindDepths, depth)
	if s.rejectInfinitePropfind && depth == "infinity" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if status := s.propfindStatuses[path]; status != 0 {
		w.WriteHeader(status)
		return
	}
	isCollection := s.collections[path]
	file := s.files[path]
	if !isCollection && file == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	var builder strings.Builder
	builder.WriteString(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">`)
	if isCollection {
		writeFakeDavCollectionProp(&builder, path, s.quotaUsed)
	} else {
		writeFakeDavFileProp(&builder, path, file, !s.noETag)
	}
	if (depth == "1" || depth == "infinity") && isCollection {
		prefix := path + "/"
		for key := range s.collections {
			if key == path || !strings.HasPrefix(key, prefix) {
				continue
			}
			if depth == "1" && parentOf(key) != path {
				continue
			}
			writeFakeDavCollectionProp(&builder, key, -1)
		}
		for key, entry := range s.files {
			if !strings.HasPrefix(key, prefix) {
				continue
			}
			if depth == "1" && parentOf(key) != path {
				continue
			}
			writeFakeDavFileProp(&builder, key, entry, !s.noETag)
		}
	}
	builder.WriteString(`</d:multistatus>`)

	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = io.WriteString(w, builder.String())
}

func writeFakeDavCollectionProp(builder *strings.Builder, path string, quotaUsed int64) {
	builder.WriteString(`<d:response><d:href>` + path + `</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype><d:collection/></d:resourcetype>`)
	if quotaUsed >= 0 {
		fmt.Fprintf(builder, `<d:quota-used-bytes>%d</d:quota-used-bytes>`, quotaUsed)
	}
	builder.WriteString(`</d:prop></d:propstat></d:response>`)
}

func writeFakeDavFileProp(builder *strings.Builder, path string, file *fakeDavFile, includeETag bool) {
	fmt.Fprintf(builder, `<d:response><d:href>%s</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype/><d:getcontentlength>%d</d:getcontentlength>`, path, len(file.data))
	if includeETag {
		fmt.Fprintf(builder, `<d:getetag>%s</d:getetag>`, file.etag)
	}
	builder.WriteString(`</d:prop></d:propstat></d:response>`)
}

// ---- 测试辅助 ----

func newTestWebdavClient(t *testing.T, serverURL string) *WebdavClient {
	t.Helper()
	client, err := NewWebdavClient(StorageAccount{
		WebdavURL:      serverURL,
		WebdavUsername: "alice",
		WebdavPassword: "secret",
		WebdavRoot:     "GameSync",
	})
	if err != nil {
		t.Fatalf("NewWebdavClient failed: %v", err)
	}
	return client
}

func startFakeDav(t *testing.T) (*fakeDavServer, *httptest.Server) {
	t.Helper()
	fake := newFakeDavServer()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return fake, server
}

const fakeCatalogPath = "/GameSync/catalog/catalog.json"

// ---- 测试用例 ----

func TestWebdavEnsureSchemaIdempotent(t *testing.T) {
	fake, server := startFakeDav(t)
	ctx := context.Background()

	client := newTestWebdavClient(t, server.URL)
	if err := client.EnsureSchema(ctx); err != nil {
		t.Fatalf("first EnsureSchema failed: %v", err)
	}
	for _, path := range []string{"/GameSync", "/GameSync/catalog", "/GameSync/manifests", "/GameSync/objects"} {
		if !fake.collections[path] {
			t.Fatalf("collection %s not created", path)
		}
	}

	// 目录已存在时服务器对 MKCOL 返回 405，新客户端重跑必须幂等成功
	second := newTestWebdavClient(t, server.URL)
	if err := second.EnsureSchema(ctx); err != nil {
		t.Fatalf("second EnsureSchema failed (405 should be tolerated): %v", err)
	}
}

func TestWebdavSaveRemoteCatalogRevisionAndConflictHandling(t *testing.T) {
	fake, server := startFakeDav(t)
	ctx := context.Background()
	client := newTestWebdavClient(t, server.URL)

	// 文件不存在时读空目录 / revision 0
	if revision, err := client.LoadCatalogRevision(ctx); err != nil || revision != 0 {
		t.Fatalf("empty revision = %d, err = %v; want 0, nil", revision, err)
	}
	emptyCatalog, emptyCreds, err := client.LoadRemoteCatalog(ctx)
	if err != nil || len(emptyCatalog.Games) != 0 || len(emptyCreds) != 0 {
		t.Fatalf("empty catalog load = %+v creds %v err %v", emptyCatalog, emptyCreds, err)
	}

	catalog := RemoteCatalog{
		Games: []Game{{ID: "g1", Name: "游戏一", CatalogUpdatedAt: time.Now()}},
		Accounts: []StorageAccount{{
			ID: "acc1", Name: "主账号", IsPrimary: true,
			WebdavURL: "https://dav.example.test", WebdavUsername: "user",
			WebdavPassword: "plain-secret-password", CatalogUpdatedAt: time.Now(),
		}},
		Preferences: &RemotePreferences{
			AutoSyncOnLaunch:              true,
			StartupSyncMode:               "cloud-first",
			ConflictPolicy:                "manual",
			BackgroundSyncIntervalSeconds: 30,
			SyncSettingsUpdatedAt:         time.Now(),
			GameCardMode:                  GameCardModeOverlayHover,
			GameCardModeUpdatedAt:         time.Now(),
			RawgAPIKey:                    "rawg-preference-secret",
			RawgAPIKeyUpdatedAt:           time.Now(),
			SteamGridDBAPIKey:             "sgdb-preference-secret",
			SteamGridDBAPIKeyUpdatedAt:    time.Now(),
		},
	}
	credentials := map[string]EncryptedCredentialBlob{
		"acc1":           {Version: 1, KDF: "argon2id", Ciphertext: "cipher-a"},
		"legacy-account": {Version: 1, KDF: "argon2id", Ciphertext: "stale-cipher"},
	}
	device := DeviceInfo{ID: "dev1", Name: "机器A"}

	revision, err := client.SaveRemoteCatalog(ctx, catalog, credentials, device)
	if err != nil || revision != 1 {
		t.Fatalf("first save revision = %d, err = %v; want 1", revision, err)
	}
	revision, err = client.SaveRemoteCatalog(ctx, catalog, credentials, device)
	if err != nil || revision != 2 {
		t.Fatalf("second save revision = %d, err = %v; want 2", revision, err)
	}

	// 明文密钥不得进入远端目录文件
	stored := string(fake.files[fakeCatalogPath].data)
	if strings.Contains(stored, "plain-secret-password") {
		t.Fatalf("stored catalog leaks plaintext api token: %s", stored)
	}
	if !strings.Contains(stored, "rawg-preference-secret") || !strings.Contains(stored, "sgdb-preference-secret") {
		t.Fatalf("stored catalog omitted synchronized preference keys: %s", stored)
	}
	if !strings.Contains(stored, "cipher-a") {
		t.Fatalf("stored catalog missing encrypted credentials: %s", stored)
	}
	if strings.Contains(stored, "stale-cipher") {
		t.Fatalf("stored catalog retained credentials for a removed account: %s", stored)
	}

	// 本次未提供的密文保留旧值
	revision, err = client.SaveRemoteCatalog(ctx, catalog, map[string]EncryptedCredentialBlob{}, device)
	if err != nil || revision != 3 {
		t.Fatalf("third save revision = %d, err = %v; want 3", revision, err)
	}
	_, loadedCreds, err := client.LoadRemoteCatalog(ctx)
	if err != nil || loadedCreds["acc1"].Ciphertext != "cipher-a" {
		t.Fatalf("credentials not retained across saves: %v, err %v", loadedCreds, err)
	}

	// 412 冲突必须交给上层重新拉取合并，不能拿旧目录换新 ETag 后覆盖并发写入。
	var once sync.Once
	fake.afterGet = func(path string) {
		if path != fakeCatalogPath {
			return
		}
		once.Do(func() {
			fake.setFile(fakeCatalogPath, []byte(`{"revision":9,"catalog":{"accounts":[],"games":[]}}`))
		})
	}
	revision, err = client.SaveRemoteCatalog(ctx, catalog, credentials, device)
	if err == nil || revision != 0 {
		t.Fatalf("conflicted save revision = %d, err = %v; want conflict", revision, err)
	}
	fake.afterGet = nil
	concurrent, _, err := client.LoadRemoteCatalog(ctx)
	if err != nil || concurrent.Revision != 9 || len(concurrent.Games) != 0 {
		t.Fatalf("conflicting write was overwritten: %+v, err = %v", concurrent, err)
	}
	revision, err = client.SaveRemoteCatalog(ctx, catalog, credentials, device)
	if err != nil || revision != 10 {
		t.Fatalf("explicit retry revision = %d, err = %v; want 10", revision, err)
	}

	if revision, err := client.IncrementCatalogRevision(ctx); err != nil || revision != 11 {
		t.Fatalf("IncrementCatalogRevision = %d, err = %v; want 11", revision, err)
	}
	if revision, err := client.LoadCatalogRevision(ctx); err != nil || revision != 11 {
		t.Fatalf("LoadCatalogRevision = %d, err = %v; want 11", revision, err)
	}

	loaded, _, err := client.LoadRemoteCatalog(ctx)
	if err != nil || len(loaded.Games) != 1 || loaded.Games[0].ID != "g1" || loaded.Revision != 11 {
		t.Fatalf("LoadRemoteCatalog = %+v, err = %v", loaded, err)
	}
	if loaded.Preferences == nil || loaded.Preferences.BackgroundSyncIntervalSeconds != 30 ||
		loaded.Preferences.GameCardMode != GameCardModeOverlayHover ||
		loaded.Preferences.RawgAPIKey != "rawg-preference-secret" || loaded.Preferences.SteamGridDBAPIKey != "sgdb-preference-secret" {
		t.Fatalf("LoadRemoteCatalog preferences = %+v", loaded.Preferences)
	}
}

func TestSanitizeRemoteCatalogOmitsRetiredAccountAndCredential(t *testing.T) {
	deletedAt := time.Now()
	retired := StorageAccount{
		ID: "retired", WebdavURL: "https://dav.example.test", WebdavUsername: "user", WebdavPassword: "local-only-secret",
		CredentialRevision: "credential-revision", CatalogUpdatedAt: deletedAt.Add(-time.Minute),
	}
	catalog := sanitizeRemoteCatalog(RemoteCatalog{
		Accounts:   []StorageAccount{retired},
		Tombstones: CatalogTombstones{Accounts: map[string]time.Time{retired.ID: deletedAt}},
	})
	if len(catalog.Accounts) != 0 {
		t.Fatalf("retired local credential row leaked into remote catalog: %+v", catalog.Accounts)
	}
	credentials := mergeWebdavCredentials(
		map[string]EncryptedCredentialBlob{retired.ID: {AccountRevision: retired.CredentialRevision, Ciphertext: "old-ciphertext"}},
		nil,
		catalog.Accounts,
	)
	if len(credentials) != 0 {
		t.Fatalf("retired account credential blob was preserved remotely: %+v", credentials)
	}

	readded := retired
	readded.CatalogUpdatedAt = deletedAt.Add(time.Minute)
	catalog = sanitizeRemoteCatalog(RemoteCatalog{
		Accounts:   []StorageAccount{readded},
		Tombstones: CatalogTombstones{Accounts: map[string]time.Time{retired.ID: deletedAt}},
	})
	if len(catalog.Accounts) != 1 || catalog.Accounts[0].ID != retired.ID {
		t.Fatalf("newer explicit account re-add was suppressed: %+v", catalog.Accounts)
	}
}

func TestWebdavStorageHandoffCompareAndSwap(t *testing.T) {
	fake := newFakeDavServer()
	server := httptest.NewServer(fake)
	defer server.Close()
	client := newTestWebdavClient(t, server.URL)
	ctx := context.Background()

	prepared := StorageHandoff{
		TransactionID: "tx-1", SourceAccountID: "source", TargetAccountID: "target",
		State: StorageHandoffPrepared, Generation: 1,
	}
	if err := client.SaveStorageHandoffIfGeneration(ctx, prepared, 0); err != nil {
		t.Fatal(err)
	}
	loaded, err := client.LoadStorageHandoff(ctx)
	if err != nil || loaded.TransactionID != prepared.TransactionID || loaded.State != StorageHandoffPrepared {
		t.Fatalf("loaded handoff = %+v, err = %v", loaded, err)
	}

	competing := StorageHandoff{
		TransactionID: "tx-2", SourceAccountID: "source", TargetAccountID: "other",
		State: StorageHandoffCommitted, Generation: 1,
	}
	if err := client.SaveStorageHandoffIfGeneration(ctx, competing, 1); !errors.Is(err, ErrStorageHandoffChanged) {
		t.Fatalf("competing handoff error = %v", err)
	}

	committed := prepared
	committed.State = StorageHandoffCommitted
	committed.CommittedAt = time.Now()
	if err := client.SaveStorageHandoffIfGeneration(ctx, committed, 1); err != nil {
		t.Fatal(err)
	}
	loaded, err = client.LoadStorageHandoff(ctx)
	if err != nil || loaded.State != StorageHandoffCommitted || loaded.Generation != 1 {
		t.Fatalf("committed handoff = %+v, err = %v", loaded, err)
	}

	stale := committed
	stale.TransactionID = "tx-stale"
	stale.Generation = 2
	if err := client.SaveStorageHandoffIfGeneration(ctx, stale, 0); !errors.Is(err, ErrStorageHandoffChanged) {
		t.Fatalf("stale generation error = %v", err)
	}
}

func TestWebdavSaveRemoteManifestIfVersion(t *testing.T) {
	_, server := startFakeDav(t)
	ctx := context.Background()
	client := newTestWebdavClient(t, server.URL)

	record := func(version int, hash string) RemoteManifestRecord {
		return RemoteManifestRecord{
			GameID:          "g1",
			Version:         version,
			Manifest:        SyncManifest{Version: version, Hash: hash, TotalBytes: 10},
			UpdatedAt:       time.Now(),
			UpdatedByDevice: "dev1",
		}
	}

	// 文件不存在且 expected != 0 → 冲突
	if err := client.SaveRemoteManifestIfVersion(ctx, record(4, "h4"), 3); !errors.Is(err, ErrRemoteManifestChanged) {
		t.Fatalf("missing manifest with expected 3: err = %v; want ErrRemoteManifestChanged", err)
	}
	// expected 0 新建
	if err := client.SaveRemoteManifestIfVersion(ctx, record(1, "h1"), 0); err != nil {
		t.Fatalf("create manifest failed: %v", err)
	}
	// expected 与当前一致 → 覆盖
	if err := client.SaveRemoteManifestIfVersion(ctx, record(2, "h2"), 1); err != nil {
		t.Fatalf("update manifest failed: %v", err)
	}
	// 版本不符 → ErrRemoteManifestChanged
	if err := client.SaveRemoteManifestIfVersion(ctx, record(3, "h3"), 1); !errors.Is(err, ErrRemoteManifestChanged) {
		t.Fatalf("stale expected version: err = %v; want ErrRemoteManifestChanged", err)
	}
	// expected 0 但文件已存在 → If-None-Match 412 → 冲突
	if err := client.SaveRemoteManifestIfVersion(ctx, record(1, "h1"), 0); !errors.Is(err, ErrRemoteManifestChanged) {
		t.Fatalf("recreate over existing: err = %v; want ErrRemoteManifestChanged", err)
	}

	loaded, err := client.LoadRemoteManifest(ctx, "g1")
	if err != nil || loaded.Version != 2 || loaded.Manifest.Hash != "h2" || loaded.Manifest.Version != 2 {
		t.Fatalf("LoadRemoteManifest = %+v, err = %v; want version 2 hash h2", loaded, err)
	}

	// ClearGameRecords 删除清单；重复删除（404）也成功
	if err := client.ClearGameRecords(ctx, "g1"); err != nil {
		t.Fatalf("ClearGameRecords failed: %v", err)
	}
	if err := client.ClearGameRecords(ctx, "g1"); err != nil {
		t.Fatalf("ClearGameRecords on missing manifest failed: %v", err)
	}
	if loaded, err := client.LoadRemoteManifest(ctx, "g1"); err != nil || loaded.Version != 0 {
		t.Fatalf("manifest not cleared: %+v, err %v", loaded, err)
	}
}

func TestMergeWebdavCredentialsDropsBlobFromOldAccountRevision(t *testing.T) {
	oldBlob := EncryptedCredentialBlob{Version: 1, AccountRevision: "revision-1", Ciphertext: "old"}
	current := StorageAccount{ID: "account-1", CredentialRevision: "revision-2"}

	merged := mergeWebdavCredentials(
		map[string]EncryptedCredentialBlob{current.ID: oldBlob}, nil, []StorageAccount{current},
	)

	if _, exists := merged[current.ID]; exists {
		t.Fatalf("stale credential blob was preserved: %+v", merged[current.ID])
	}
}

func TestWebdavRejectsServerWithoutConditionalETagWrites(t *testing.T) {
	fake, server := startFakeDav(t)
	fake.noETag = true
	ctx := context.Background()
	client := newTestWebdavClient(t, server.URL)

	if err := client.ValidateAccess(ctx); err == nil || !strings.Contains(err.Error(), "ETag") {
		t.Fatalf("ValidateAccess error = %v; want conditional ETag rejection", err)
	}

	catalog := RemoteCatalog{Games: []Game{{ID: "g1", CatalogUpdatedAt: time.Now()}}}
	if revision, err := client.SaveRemoteCatalog(ctx, catalog, nil, DeviceInfo{ID: "dev1"}); err == nil || revision != 0 || !strings.Contains(err.Error(), "ETag") {
		t.Fatalf("no-etag catalog save = %d, err = %v; want rejection", revision, err)
	}
}

func TestWebdavListRemoteManifestHeadsUsesETags(t *testing.T) {
	fake, server := startFakeDav(t)
	client := newTestWebdavClient(t, server.URL)
	ctx := context.Background()
	for _, record := range []RemoteManifestRecord{
		{GameID: "game-2", Version: 4, Manifest: SyncManifest{Version: 4, Hash: "h4"}},
		{GameID: "game-1", Version: 2, Manifest: SyncManifest{Version: 2, Hash: "h2"}},
	} {
		if err := client.SaveRemoteManifest(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	fake.mu.Lock()
	fake.methodCount = map[string]int{}
	fake.mu.Unlock()

	heads, err := client.ListRemoteManifestHeads(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	propfinds := fake.methodCount["PROPFIND"]
	gets := fake.methodCount[http.MethodGet]
	fake.mu.Unlock()
	if len(heads) != 2 || heads[0].GameID != "game-1" || !strings.HasPrefix(heads[0].Token, "etag:") || heads[1].GameID != "game-2" {
		t.Fatalf("heads = %+v", heads)
	}
	if propfinds != 1 || gets != 0 {
		t.Fatalf("requests: PROPFIND=%d GET=%d", propfinds, gets)
	}
	for _, head := range heads {
		record, err := client.LoadRemoteManifest(ctx, head.GameID)
		if err != nil || record.Token != head.Token {
			t.Fatalf("manifest token is not bound to its GET response: record=%+v head=%+v err=%v", record, head, err)
		}
	}
}

func TestWebdavListRemoteManifestHeadsFallsBackToContentToken(t *testing.T) {
	fake, server := startFakeDav(t)
	fake.noETag = true
	client := newTestWebdavClient(t, server.URL)
	record := RemoteManifestRecord{GameID: "game-1", Version: 7, Manifest: SyncManifest{Version: 7, Hash: "h7"}, UpdatedByDevice: "device-a"}
	if err := client.SaveRemoteManifest(context.Background(), record); err != nil {
		t.Fatal(err)
	}

	heads, err := client.ListRemoteManifestHeads(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(heads) != 1 || heads[0].Version != 7 || !strings.HasPrefix(heads[0].Token, "body:") || heads[0].UpdatedByDevice != "device-a" {
		t.Fatalf("heads = %+v", heads)
	}
}

func TestWebdavObjectRoundtrip(t *testing.T) {
	fake, server := startFakeDav(t)
	ctx := context.Background()
	client := newTestWebdavClient(t, server.URL)

	dir := t.TempDir()
	source := filepath.Join(dir, "save.dat")
	if err := os.WriteFile(source, []byte("hello save"), 0o644); err != nil {
		t.Fatal(err)
	}

	key := "games/g1/objects/sha-abc"
	if err := client.PutObjectFromFile(ctx, key, source); err != nil {
		t.Fatalf("PutObjectFromFile failed: %v", err)
	}
	stored := fake.files["/GameSync/objects/games/g1/objects/sha-abc"]
	if stored == nil || string(stored.data) != "hello save" {
		t.Fatalf("object not stored at expected path: %+v", fake.files)
	}

	// 旧格式使用固定键，因此同 key 必须允许覆盖；新格式由调用方使用内容寻址键。
	other := filepath.Join(dir, "other.dat")
	if err := os.WriteFile(other, []byte("different"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := client.PutObjectFromFile(ctx, key, other); err != nil {
		t.Fatalf("re-put failed: %v", err)
	}
	if string(fake.files["/GameSync/objects/games/g1/objects/sha-abc"].data) != "different" {
		t.Fatal("existing object was not replaced")
	}

	data, err := client.GetObjectBytes(ctx, key)
	if err != nil || string(data) != "different" {
		t.Fatalf("GetObjectBytes = %q, err = %v", data, err)
	}

	destination := filepath.Join(dir, "nested", "restored.dat")
	if err := client.DownloadObjectToFile(ctx, key, destination); err != nil {
		t.Fatalf("DownloadObjectToFile failed: %v", err)
	}
	restored, err := os.ReadFile(destination)
	if err != nil || string(restored) != "different" {
		t.Fatalf("restored content = %q, err = %v", restored, err)
	}

	if err := client.DeleteObject(ctx, key); err != nil {
		t.Fatalf("DeleteObject failed: %v", err)
	}
	// 重复删除（404）成功
	if err := client.DeleteObject(ctx, key); err != nil {
		t.Fatalf("DeleteObject on missing failed: %v", err)
	}
	if _, err := client.GetObjectBytes(ctx, key); err == nil {
		t.Fatal("GetObjectBytes after delete should fail")
	}

	// ClearPrefix / ClearGameFiles 递归删除目录，404 视为成功
	for _, extra := range []string{"games/g2/objects/a", "games/g2/objects/b", "games/g3/objects/c"} {
		if err := client.PutObjectFromFile(ctx, extra, source); err != nil {
			t.Fatalf("put %s failed: %v", extra, err)
		}
	}
	if err := client.ClearPrefix(ctx, "games/g2/"); err != nil {
		t.Fatalf("ClearPrefix failed: %v", err)
	}
	if _, err := client.GetObjectBytes(ctx, "games/g2/objects/a"); err == nil {
		t.Fatal("objects under cleared prefix should be gone")
	}
	if _, err := client.GetObjectBytes(ctx, "games/g3/objects/c"); err != nil {
		t.Fatalf("sibling prefix should survive: %v", err)
	}
	if err := client.ClearGameFiles(ctx, "g3"); err != nil {
		t.Fatalf("ClearGameFiles failed: %v", err)
	}
	if err := client.ClearPrefix(ctx, "games/none/"); err != nil {
		t.Fatalf("ClearPrefix on missing dir should succeed: %v", err)
	}
}

func TestWebdavListObjectsRecursesWithDepthOneAndPreservesKeys(t *testing.T) {
	fake, server := startFakeDav(t)
	fake.setRejectInfinitePropfind(true)
	ctx := context.Background()
	client := newTestWebdavClient(t, server.URL)

	testCases := []struct {
		key     string
		content string
	}{
		{key: "backups/game-1/backup_manual_same.zip", content: "legacy"},
		{key: "backups/game-1/device-a/backup_manual_same.zip", content: "device-a"},
		{key: "backups/game-1/device-b/backup_auto_other.zip", content: "device-b-content"},
	}
	for index, testCase := range testCases {
		source := filepath.Join(t.TempDir(), fmt.Sprintf("backup-%d.zip", index))
		if err := os.WriteFile(source, []byte(testCase.content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := client.PutObjectFromFile(ctx, testCase.key, source); err != nil {
			t.Fatalf("put %s failed: %v", testCase.key, err)
		}
	}

	objects, err := client.ListObjects(ctx, "backups/game-1/")
	if err != nil {
		t.Fatalf("ListObjects failed: %v", err)
	}
	got := make(map[string]int64, len(objects))
	for _, object := range objects {
		got[object.Key] = object.Size
	}
	if len(got) != len(testCases) {
		t.Fatalf("objects = %+v; want %d complete keys", objects, len(testCases))
	}
	for _, testCase := range testCases {
		if size, ok := got[testCase.key]; !ok || size != int64(len(testCase.content)) {
			t.Errorf("object %q = (size %d, exists %v); want size %d", testCase.key, size, ok, len(testCase.content))
		}
	}

	depths := fake.propfindDepthSnapshot()
	if len(depths) != 3 {
		t.Fatalf("PROPFIND depths = %v; want one request for game and each device collection", depths)
	}
	for _, depth := range depths {
		if depth != "1" {
			t.Fatalf("PROPFIND depths = %v; recursive listing must use only Depth: 1", depths)
		}
	}
}

func TestWebdavListObjectsIgnoresDuplicateAndOutOfPrefixCollections(t *testing.T) {
	var mu sync.Mutex
	var requested []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requested = append(requested, r.URL.Path)
		mu.Unlock()
		if r.Method != "PROPFIND" || r.Header.Get("Depth") != "1" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusMultiStatus)
		switch r.URL.Path {
		case "/GameSync/objects/backups/game-1":
			_, _ = io.WriteString(w, `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">
				<d:response><d:href>/GameSync/objects/backups/game-1/</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>
				<d:response><d:href>/GameSync/objects/backups/game-1/device-a/</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>
				<d:response><d:href>/GameSync/objects/backups/game-1/device-a/</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>
				<d:response><d:href>/GameSync/objects/backups/game-10/device-b/</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>
			</d:multistatus>`)
		case "/GameSync/objects/backups/game-1/device-a":
			_, _ = io.WriteString(w, `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">
				<d:response><d:href>/GameSync/objects/backups/game-1/device-a/</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>
				<d:response><d:href>/GameSync/objects/backups/game-1/device-a/backup.zip</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype/><d:getcontentlength>7</d:getcontentlength></d:prop></d:propstat></d:response>
				<d:response><d:href>/GameSync/objects/backups/game-1/device-a/backup.zip</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype/><d:getcontentlength>7</d:getcontentlength></d:prop></d:propstat></d:response>
			</d:multistatus>`)
		default:
			_, _ = io.WriteString(w, `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"/>`)
		}
	}))
	t.Cleanup(server.Close)

	client := newTestWebdavClient(t, server.URL)
	objects, err := client.ListObjects(context.Background(), "backups/game-1/")
	if err != nil {
		t.Fatal(err)
	}
	if len(objects) != 1 || objects[0].Key != "backups/game-1/device-a/backup.zip" || objects[0].Size != 7 {
		t.Fatalf("objects = %+v; want one in-prefix object", objects)
	}
	mu.Lock()
	gotRequests := append([]string(nil), requested...)
	mu.Unlock()
	if len(gotRequests) != 2 || gotRequests[0] != "/GameSync/objects/backups/game-1" || gotRequests[1] != "/GameSync/objects/backups/game-1/device-a" {
		t.Fatalf("PROPFIND paths = %v; want only unique in-prefix collections", gotRequests)
	}
}

func TestWebdavListObjectsHandlesMissingCollectionsAndPropagatesErrors(t *testing.T) {
	fake, server := startFakeDav(t)
	ctx := context.Background()
	client := newTestWebdavClient(t, server.URL)

	objects, err := client.ListObjects(ctx, "backups/missing/")
	if err != nil || len(objects) != 0 {
		t.Fatalf("missing prefix objects = %+v, err = %v; want empty result", objects, err)
	}

	source := filepath.Join(t.TempDir(), "backup.zip")
	if err := os.WriteFile(source, []byte("backup"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := client.PutObjectFromFile(ctx, "backups/game-1/device-a/backup.zip", source); err != nil {
		t.Fatal(err)
	}
	childPath := "/GameSync/objects/backups/game-1/device-a"
	fake.setPropfindStatus(childPath, http.StatusNotFound)
	if _, err := client.ListObjects(ctx, "backups/game-1/"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("vanished child error = %v; want incomplete 404", err)
	}

	fake.setPropfindStatus(childPath, http.StatusForbidden)
	if _, err := client.ListObjects(ctx, "backups/game-1/"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("child 403 error = %v; want propagated 403", err)
	}
}

func TestWebdavListObjectsRejectsIncompleteMultistatusEntries(t *testing.T) {
	tests := []struct {
		name     string
		response string
		want     string
	}{
		{
			name: "in-prefix propstat forbidden",
			response: `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">
				<d:response><d:href>/GameSync/objects/backups/game-1</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>
				<d:response><d:href>/GameSync/objects/backups/game-1/backup.zip</d:href><d:propstat><d:status>HTTP/1.1 403 Forbidden</d:status><d:prop><d:resourcetype/></d:prop></d:propstat></d:response>
			</d:multistatus>`,
			want: "403",
		},
		{
			name: "invalid href",
			response: `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">
				<d:response><d:href>/GameSync/objects/backups/game-1</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>
				<d:response><d:href>/GameSync/objects/backups/game-1/%zz</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype/></d:prop></d:propstat></d:response>
			</d:multistatus>`,
			want: "href",
		},
		{
			name: "resource type unavailable",
			response: `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">
				<d:response><d:href>/GameSync/objects/backups/game-1</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>
				<d:response><d:href>/GameSync/objects/backups/game-1/device-a</d:href>
					<d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:getlastmodified>Thu, 27 Aug 2026 00:00:00 GMT</d:getlastmodified></d:prop></d:propstat>
					<d:propstat><d:status>HTTP/1.1 404 Not Found</d:status><d:prop><d:resourcetype/></d:prop></d:propstat>
				</d:response>
			</d:multistatus>`,
			want: "resourcetype",
		},
		{
			name: "current collection response missing",
			response: `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">
				<d:response><d:href>/GameSync/objects/backups/game-1/backup.zip</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype/><d:getcontentlength>7</d:getcontentlength></d:prop></d:propstat></d:response>
			</d:multistatus>`,
			want: "当前集合",
		},
		{
			name: "content length missing",
			response: `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">
				<d:response><d:href>/GameSync/objects/backups/game-1</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>
				<d:response><d:href>/GameSync/objects/backups/game-1/backup.zip</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype/></d:prop></d:propstat></d:response>
			</d:multistatus>`,
			want: "getcontentlength",
		},
		{
			name: "content length invalid",
			response: `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">
				<d:response><d:href>/GameSync/objects/backups/game-1</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>
				<d:response><d:href>/GameSync/objects/backups/game-1/backup.zip</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype/><d:getcontentlength>not-a-number</d:getcontentlength></d:prop></d:propstat></d:response>
			</d:multistatus>`,
			want: "getcontentlength",
		},
		{
			name: "content length property failed",
			response: `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">
				<d:response><d:href>/GameSync/objects/backups/game-1</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>
				<d:response><d:href>/GameSync/objects/backups/game-1/backup.zip</d:href>
					<d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype/></d:prop></d:propstat>
					<d:propstat><d:status>HTTP/1.1 404 Not Found</d:status><d:prop><d:getcontentlength/></d:prop></d:propstat>
				</d:response>
			</d:multistatus>`,
			want: "getcontentlength",
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "PROPFIND" || r.Header.Get("Depth") != "1" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/xml; charset=utf-8")
				w.WriteHeader(http.StatusMultiStatus)
				_, _ = io.WriteString(w, testCase.response)
			}))
			t.Cleanup(server.Close)

			client := newTestWebdavClient(t, server.URL)
			if _, err := client.ListObjects(context.Background(), "backups/game-1/"); err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(testCase.want)) {
				t.Fatalf("ListObjects error = %v; want %q", err, testCase.want)
			}
		})
	}
}

func TestWebdavValidateAccessAndUsage(t *testing.T) {
	fake, server := startFakeDav(t)
	ctx := context.Background()
	client := newTestWebdavClient(t, server.URL)

	if err := client.ValidateAccess(ctx); err != nil {
		t.Fatalf("ValidateAccess failed: %v", err)
	}
	if err := client.ValidateObjectAccess(ctx); err != nil {
		t.Fatalf("ValidateObjectAccess failed: %v", err)
	}
	// 探针文件写后即删，不残留
	for path := range fake.files {
		if strings.Contains(path, ".gamesync-probe") {
			t.Fatalf("probe file left behind: %s", path)
		}
	}
	if fake.methodCount[http.MethodPut] == 0 || fake.methodCount[http.MethodDelete] == 0 {
		t.Fatalf("validate should write and delete a probe, methods = %v", fake.methodCount)
	}

	// 服务器提供 quota-used-bytes 时直接使用
	fake.quotaUsed = 12345
	if used, err := client.FetchAccountUsageBytes(ctx); err != nil || used != 12345 {
		t.Fatalf("quota usage = %d, err = %v; want 12345", used, err)
	}

	// 不支持配额时回退 Depth:infinity 求和
	fake.quotaUsed = -1
	fake.setFile("/GameSync/objects/a", []byte("12345"))
	fake.setFile("/GameSync/objects/b", []byte("1234567"))
	if used, err := client.FetchAccountUsageBytes(ctx); err != nil || used != 12 {
		t.Fatalf("summed usage = %d, err = %v; want 12", used, err)
	}

	// 认证失败给出中文提示
	badClient, err := NewWebdavClient(StorageAccount{
		WebdavURL:      server.URL,
		WebdavUsername: "alice",
		WebdavPassword: "wrong",
	})
	if err != nil {
		t.Fatalf("NewWebdavClient failed: %v", err)
	}
	if err := badClient.ValidateAccess(ctx); err == nil || !strings.Contains(err.Error(), "认证失败") {
		t.Fatalf("auth failure error = %v; want 认证失败 message", err)
	}

	// VerifyWebdavAccount 成功回填 usedBytes，失败回填 lastError
	fake.quotaUsed = 4096
	verified, err := VerifyWebdavAccount(ctx, StorageAccount{
		WebdavURL:      server.URL,
		WebdavUsername: "alice",
		WebdavPassword: "secret",
	})
	if err != nil || verified.LastError != "" || verified.UsedBytes != 4096 || verified.LastVerifiedAt == nil {
		t.Fatalf("VerifyWebdavAccount = %+v, err = %v", verified, err)
	}
	failed, err := VerifyWebdavAccount(ctx, StorageAccount{
		WebdavURL:      server.URL,
		WebdavUsername: "alice",
		WebdavPassword: "wrong",
	})
	if err == nil || failed.LastError == "" {
		t.Fatalf("VerifyWebdavAccount with bad password = %+v, err = %v; want error", failed, err)
	}
}

func TestVerifyWebdavAccountPreservesPasswordWhitespace(t *testing.T) {
	fake := newFakeDavServer()
	fake.password = " secret "
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	account := StorageAccount{
		WebdavURL: server.URL, WebdavUsername: "alice", WebdavPassword: " secret ", WebdavRoot: "GameSync",
	}

	verified, err := VerifyWebdavAccount(context.Background(), account)
	if err != nil {
		t.Fatal(err)
	}
	if verified.WebdavPassword != account.WebdavPassword {
		t.Fatalf("verified password = %q, want exact input", verified.WebdavPassword)
	}
}

func TestWebdavObjectOperationsRejectUnsafeKeys(t *testing.T) {
	_, server := startFakeDav(t)
	client := newTestWebdavClient(t, server.URL)
	ctx := context.Background()
	localPath := filepath.Join(t.TempDir(), "object.bin")
	if err := os.WriteFile(localPath, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}

	unsafeKeys := []string{"", ".", "..", "games/../catalog/catalog.json", "games//object", `games\\object`}
	for _, key := range unsafeKeys {
		t.Run(strings.ReplaceAll(key, "/", "_"), func(t *testing.T) {
			operations := []func() error{
				func() error { return client.PutObjectFromFile(ctx, key, localPath) },
				func() error { return client.DownloadObjectToFile(ctx, key, filepath.Join(t.TempDir(), "download")) },
				func() error { _, err := client.GetObjectBytes(ctx, key); return err },
				func() error { return client.DeleteObject(ctx, key) },
				func() error { return client.ClearPrefix(ctx, key) },
				func() error { _, err := client.ListObjects(ctx, key); return err },
			}
			for index, operation := range operations {
				if err := operation(); err == nil || !strings.Contains(err.Error(), "对象键") {
					t.Fatalf("operation %d with key %q error = %v; want unsafe key rejection", index, key, err)
				}
			}
		})
	}
}

func TestIsStrongWebdavETagAcceptsOnlySingleQuotedEntityTag(t *testing.T) {
	tests := []struct {
		etag string
		want bool
	}{
		{etag: `"revision-1"`, want: true},
		{etag: `""`, want: true},
		{etag: ` "opaque,tag" `, want: true},
		{etag: ""},
		{etag: "*"},
		{etag: `W/"revision-1"`},
		{etag: `revision-1`},
		{etag: `"old", "new"`},
		{etag: `"old", *`},
		{etag: "\"line\nfeed\""},
		{etag: `"embedded"quote"`},
	}
	for _, test := range tests {
		if got := isStrongWebdavETag(test.etag); got != test.want {
			t.Errorf("isStrongWebdavETag(%q) = %v; want %v", test.etag, got, test.want)
		}
	}
}

func TestSingleWebdavETagHeaderRejectsMultipleFields(t *testing.T) {
	header := http.Header{}
	header.Add("ETag", `"revision-1"`)
	if got := singleWebdavETagHeader(header); got != `"revision-1"` {
		t.Fatalf("single ETag = %q", got)
	}
	header.Add("ETag", `"revision-2"`)
	if got := singleWebdavETagHeader(header); got != "" {
		t.Fatalf("multiple ETags = %q; want rejection", got)
	}
}

func TestWebdavClearGameFilesRejectsUnsafeGameIDs(t *testing.T) {
	_, server := startFakeDav(t)
	client := newTestWebdavClient(t, server.URL)
	ctx := context.Background()
	for _, gameID := range []string{"", ".", "..", "/", "g1/", "/g1", "games/g1", `..\\outside`, " g1"} {
		if err := client.ClearGameFiles(ctx, gameID); err == nil || !strings.Contains(err.Error(), "游戏 ID") {
			t.Errorf("ClearGameFiles(%q) error = %v; want unsafe game ID rejection", gameID, err)
		}
	}
}

func TestWebdavManifestOperationsRejectUnsafeGameIDs(t *testing.T) {
	_, server := startFakeDav(t)
	client := newTestWebdavClient(t, server.URL)
	ctx := context.Background()
	for _, gameID := range []string{"", ".", "..", "../outside", `..\\outside`, "game/child"} {
		operations := []func() error{
			func() error { _, err := client.LoadRemoteManifest(ctx, gameID); return err },
			func() error { return client.SaveRemoteManifest(ctx, RemoteManifestRecord{GameID: gameID}) },
			func() error { return client.SaveRemoteManifestIfVersion(ctx, RemoteManifestRecord{GameID: gameID}, 0) },
			func() error { return client.ClearGameRecords(ctx, gameID) },
		}
		for index, operation := range operations {
			if err := operation(); err == nil {
				t.Errorf("manifest operation %d accepted unsafe game ID %q", index, gameID)
			}
		}
	}
}

func TestNewWebdavClientValidation(t *testing.T) {
	if _, err := NewWebdavClient(StorageAccount{}); err == nil || err.Error() != msgWebdavConfigIncomplete {
		t.Fatalf("missing fields err = %v; want %s", err, msgWebdavConfigIncomplete)
	}
	if _, err := NewWebdavClient(StorageAccount{
		WebdavURL:      "ftp://example.com/dav",
		WebdavUsername: "u",
		WebdavPassword: "p",
	}); err == nil || err.Error() != msgWebdavURLInvalid {
		t.Fatalf("invalid url err = %v; want %s", err, msgWebdavURLInvalid)
	}
	// 默认根目录 GameSync；自定义多级根目录逐段生效
	client, err := NewWebdavClient(StorageAccount{
		WebdavURL:      "https://dav.example.com/remote.php/dav/files/user/",
		WebdavUsername: "u",
		WebdavPassword: "p",
	})
	if err != nil {
		t.Fatalf("NewWebdavClient failed: %v", err)
	}
	if got := client.resourceURL("catalog", "catalog.json"); got != "https://dav.example.com/remote.php/dav/files/user/GameSync/catalog/catalog.json" {
		t.Fatalf("resourceURL = %s", got)
	}
	nested, err := NewWebdavClient(StorageAccount{
		WebdavURL:      "https://dav.example.com",
		WebdavUsername: "u",
		WebdavPassword: "p",
		WebdavRoot:     "apps/game sync",
	})
	if err != nil {
		t.Fatalf("NewWebdavClient failed: %v", err)
	}
	if got := nested.resourceURL(); got != "https://dav.example.com/apps/game%20sync" {
		t.Fatalf("nested root resourceURL = %s", got)
	}
}
