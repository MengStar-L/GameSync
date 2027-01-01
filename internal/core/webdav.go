package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	webdavDefaultRoot = "GameSync"
	// 412 并发冲突时的重读重试上限
	webdavCasRetries = 3
	// Depth:infinity 求和统计的文件数上限，超过则放弃统计，避免大目录拖慢验证
	webdavUsageSumLimit = 2000
)

const (
	webdavPropfindQuotaBody = `<?xml version="1.0" encoding="utf-8"?><d:propfind xmlns:d="DAV:"><d:prop><d:quota-used-bytes/></d:prop></d:propfind>`
	webdavPropfindUsageBody = `<?xml version="1.0" encoding="utf-8"?><d:propfind xmlns:d="DAV:"><d:prop><d:getcontentlength/><d:resourcetype/></d:prop></d:propfind>`
	webdavPropfindListBody  = `<?xml version="1.0" encoding="utf-8"?><d:propfind xmlns:d="DAV:"><d:prop><d:getcontentlength/><d:getlastmodified/><d:getetag/><d:resourcetype/></d:prop></d:propfind>`
)

// WebdavClient 用一个 WebDAV 目录同时承载目录索引（JSON 文件 + ETag CAS）与存档对象，
// 实现 CatalogStore 与 ObjectStore 双接口。服务器布局（相对 WebdavURL + WebdavRoot）：
//
//	catalog/catalog.json    目录索引整体文档
//	manifests/<gameID>.json 每游戏清单记录
//	objects/<key>           对象按现有 key 的路径层级存放
type WebdavClient struct {
	base         string // 规范化后的服务器地址（无结尾斜杠）
	rootSegments []string
	username     string
	password     string
	httpClient   *http.Client

	mu          sync.Mutex
	schemaReady bool
	ensuredDirs map[string]bool
}

var (
	_ CatalogStore             = (*WebdavClient)(nil)
	_ RemoteManifestHeadLister = (*WebdavClient)(nil)
	_ ObjectStore              = (*WebdavClient)(nil)
)

// webdavCatalogDocument 对应 catalog/catalog.json 的存储结构
type webdavCatalogDocument struct {
	Revision    int64                              `json:"revision"`
	Catalog     RemoteCatalog                      `json:"catalog"`
	Credentials map[string]EncryptedCredentialBlob `json:"credentials,omitempty"`
	Device      DeviceInfo                         `json:"device"`
}

func NewWebdavClient(account StorageAccount) (*WebdavClient, error) {
	urlText := strings.TrimSpace(account.WebdavURL)
	username := strings.TrimSpace(account.WebdavUsername)
	password := account.WebdavPassword
	if urlText == "" || username == "" || strings.TrimSpace(password) == "" {
		return nil, errors.New(msgWebdavConfigIncomplete)
	}
	parsed, err := url.Parse(urlText)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, errors.New(msgWebdavURLInvalid)
	}

	root := strings.Trim(strings.TrimSpace(account.WebdavRoot), "/")
	if root == "" {
		root = webdavDefaultRoot
	}
	segments := make([]string, 0, 2)
	for _, segment := range strings.Split(root, "/") {
		if segment = strings.TrimSpace(segment); segment != "" {
			segments = append(segments, segment)
		}
	}

	return &WebdavClient{
		base:         strings.TrimRight(urlText, "/"),
		rootSegments: segments,
		username:     username,
		password:     password,
		httpClient:   &http.Client{Timeout: 30 * time.Second},
		ensuredDirs:  map[string]bool{},
	}, nil
}

// absoluteURL 拼接 base 与路径段；所有段逐一 PathEscape
func (c *WebdavClient) absoluteURL(segments []string) string {
	parts := make([]string, 0, len(segments))
	for _, segment := range segments {
		parts = append(parts, url.PathEscape(segment))
	}
	return c.base + "/" + strings.Join(parts, "/")
}

// resourceURL 返回 root 之下资源的完整 URL
func (c *WebdavClient) resourceURL(segments ...string) string {
	return c.absoluteURL(append(append([]string{}, c.rootSegments...), segments...))
}

func (c *WebdavClient) do(ctx context.Context, method string, resource string, headers map[string]string, body io.Reader, contentLength int64) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, resource, body)
	if err != nil {
		return nil, fmt.Errorf("构造 WebDAV 请求失败: %w", err)
	}
	request.SetBasicAuth(c.username, c.password)
	if contentLength > 0 {
		request.ContentLength = contentLength
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	response, err := c.httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("连接 WebDAV 服务器失败: %w", err)
	}
	return response, nil
}

func webdavStatusError(operation string, statusCode int) error {
	switch {
	case statusCode == http.StatusUnauthorized:
		return fmt.Errorf("%s失败：%s", operation, msgWebdavAuthFailed)
	case statusCode == http.StatusForbidden:
		return fmt.Errorf("%s失败：服务器拒绝访问（403），请检查目录权限", operation)
	case statusCode == http.StatusNotFound:
		return fmt.Errorf("%s失败：远端资源不存在（404）", operation)
	case statusCode == http.StatusInsufficientStorage:
		return fmt.Errorf("%s失败：服务器存储空间不足（507）", operation)
	case statusCode >= 500:
		return fmt.Errorf("%s失败：服务器错误（%d）", operation, statusCode)
	default:
		return fmt.Errorf("%s失败：请求被拒绝（%d）", operation, statusCode)
	}
}

func discardBody(response *http.Response) {
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
}

// EnsureSchema 递归 MKCOL 建 root 与 catalog/manifests/objects 子集合；405 视为已存在
func (c *WebdavClient) EnsureSchema(ctx context.Context) error {
	c.mu.Lock()
	ready := c.schemaReady
	c.mu.Unlock()
	if ready {
		return nil
	}

	targets := make([][]string, 0, len(c.rootSegments)+3)
	cumulative := make([]string, 0, len(c.rootSegments))
	for _, segment := range c.rootSegments {
		cumulative = append(cumulative, segment)
		targets = append(targets, append([]string{}, cumulative...))
	}
	for _, child := range []string{"catalog", "manifests", "objects"} {
		targets = append(targets, append(append([]string{}, c.rootSegments...), child))
	}
	for _, target := range targets {
		if err := c.mkcol(ctx, target); err != nil {
			return err
		}
	}

	c.mu.Lock()
	c.schemaReady = true
	c.mu.Unlock()
	return nil
}

func (c *WebdavClient) mkcol(ctx context.Context, segments []string) error {
	key := strings.Join(segments, "/")
	c.mu.Lock()
	done := c.ensuredDirs[key]
	c.mu.Unlock()
	if done {
		return nil
	}

	response, err := c.do(ctx, "MKCOL", c.absoluteURL(segments), nil, nil, 0)
	if err != nil {
		return err
	}
	discardBody(response)
	// 201 新建成功；405 表示集合已存在，幂等成功
	if response.StatusCode != http.StatusCreated && response.StatusCode != http.StatusMethodNotAllowed {
		return webdavStatusError("创建 WebDAV 目录", response.StatusCode)
	}

	c.mu.Lock()
	c.ensuredDirs[key] = true
	c.mu.Unlock()
	return nil
}

// getResource 读取资源内容与 ETag；404 返回 exists=false 且无错误
func (c *WebdavClient) getResource(ctx context.Context, resource string, operation string) ([]byte, string, bool, error) {
	response, err := c.do(ctx, http.MethodGet, resource, nil, nil, 0)
	if err != nil {
		return nil, "", false, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return nil, "", false, nil
	}
	if response.StatusCode >= 300 {
		return nil, "", false, webdavStatusError(operation, response.StatusCode)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, "", false, fmt.Errorf("读取 WebDAV 响应失败: %w", err)
	}
	return body, singleWebdavETagHeader(response.Header), true, nil
}

func singleWebdavETagHeader(header http.Header) string {
	values := header.Values("ETag")
	if len(values) != 1 {
		return ""
	}
	return strings.TrimSpace(values[0])
}

func isStrongWebdavETag(etag string) bool {
	etag = strings.TrimSpace(etag)
	if len(etag) < 2 || etag[0] != '"' || etag[len(etag)-1] != '"' {
		return false
	}
	for index := 1; index < len(etag)-1; index++ {
		value := etag[index]
		if value == 0x21 || (value >= 0x23 && value <= 0x7e) || value >= 0x80 {
			continue
		}
		return false
	}
	return true
}

// casPut 条件写：新建用 If-None-Match: *，覆盖用 If-Match: <etag>；412 返回 conflict=true。
// 需要并发保护的写入必须有强 ETag。写后读只能校验内容，不能替代 CAS。
func (c *WebdavClient) casPut(ctx context.Context, resource string, payload []byte, etag string, exists bool, operation string, verify func([]byte) bool) (bool, error) {
	if exists && verify != nil && !isStrongWebdavETag(etag) {
		return false, errors.New(msgWebdavCASUnsupported)
	}
	headers := map[string]string{"Content-Type": "application/json"}
	if !exists {
		headers["If-None-Match"] = "*"
	} else if etag != "" {
		headers["If-Match"] = etag
	}
	response, err := c.do(ctx, http.MethodPut, resource, headers, bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		return false, err
	}
	discardBody(response)
	if response.StatusCode == http.StatusPreconditionFailed {
		return true, nil
	}
	if response.StatusCode >= 300 {
		return false, webdavStatusError(operation, response.StatusCode)
	}
	if verify != nil {
		readBack, readETag, readExists, err := c.getResource(ctx, resource, operation)
		if err != nil {
			return false, err
		}
		if !readExists || !verify(readBack) {
			return true, nil
		}
		if !isStrongWebdavETag(readETag) {
			return false, errors.New(msgWebdavCASUnsupported)
		}
	}
	return false, nil
}

func (c *WebdavClient) deleteResource(ctx context.Context, resource string, operation string) error {
	response, err := c.do(ctx, http.MethodDelete, resource, nil, nil, 0)
	if err != nil {
		return err
	}
	discardBody(response)
	// 404 视为已删除
	if response.StatusCode < 300 || response.StatusCode == http.StatusNotFound {
		return nil
	}
	return webdavStatusError(operation, response.StatusCode)
}

// ---- CatalogStore ----

func (c *WebdavClient) catalogResource() string {
	return c.resourceURL("catalog", "catalog.json")
}

func (c *WebdavClient) loadCatalogDocument(ctx context.Context) (webdavCatalogDocument, string, bool, error) {
	body, etag, exists, err := c.getResource(ctx, c.catalogResource(), "读取云端目录")
	if err != nil || !exists {
		return webdavCatalogDocument{}, "", exists, err
	}
	var document webdavCatalogDocument
	if err := json.Unmarshal(body, &document); err != nil {
		return webdavCatalogDocument{}, "", false, fmt.Errorf("解析云端目录失败: %w", err)
	}
	return document, etag, true, nil
}

// sanitizeRemoteCatalog 统一清除远端目录不应包含的密码和本地路径。
func sanitizeRemoteCatalog(catalog RemoteCatalog) RemoteCatalog {
	sanitized := catalog
	sanitized.Games = make([]Game, 0, len(catalog.Games))
	for _, game := range catalog.Games {
		sanitized.Games = append(sanitized.Games, remoteCatalogGame(game, catalogTimestamp(game.CatalogUpdatedAt)))
	}
	sanitized.Accounts = make([]StorageAccount, 0, len(catalog.Accounts))
	for _, account := range catalog.Accounts {
		// A tombstoned account can be retained in local state solely so pending
		// cleanup work can still use its credentials. Never publish that retired
		// row or preserve its encrypted credential blob in the remote catalog.
		if tombstoneDeletes(account.CatalogUpdatedAt, catalog.Tombstones.Accounts[account.ID]) {
			continue
		}
		sanitized.Accounts = append(sanitized.Accounts, remoteCatalogAccount(account, catalogTimestamp(account.CatalogUpdatedAt)))
	}
	sanitized.Preferences = remoteCatalogPreferences(catalog.Preferences)
	if sanitized.Tombstones.Games == nil {
		sanitized.Tombstones.Games = map[string]time.Time{}
	}
	if sanitized.Tombstones.Accounts == nil {
		sanitized.Tombstones.Accounts = map[string]time.Time{}
	}
	return sanitized
}

// mergeWebdavCredentials 保留本次未更新的活动账号密文，避免整文档替换将其清空。
func mergeWebdavCredentials(existing map[string]EncryptedCredentialBlob, updates map[string]EncryptedCredentialBlob, accounts []StorageAccount) map[string]EncryptedCredentialBlob {
	active := make(map[string]StorageAccount, len(accounts))
	for _, account := range accounts {
		if id := strings.TrimSpace(account.ID); id != "" {
			active[id] = account
		}
	}
	merged := make(map[string]EncryptedCredentialBlob, len(active))
	for id, blob := range existing {
		if account, ok := active[id]; ok && account.CredentialRevision == blob.AccountRevision {
			merged[id] = blob
		}
	}
	for id, blob := range updates {
		if account, ok := active[id]; ok && account.CredentialRevision == blob.AccountRevision {
			merged[id] = blob
		}
	}
	return merged
}

func (c *WebdavClient) SaveRemoteCatalog(ctx context.Context, catalog RemoteCatalog, encryptedCredentials map[string]EncryptedCredentialBlob, device DeviceInfo) (int64, error) {
	if err := c.EnsureSchema(ctx); err != nil {
		return 0, err
	}
	sanitized := sanitizeRemoteCatalog(catalog)
	current, etag, exists, err := c.loadCatalogDocument(ctx)
	if err != nil {
		return 0, err
	}
	if webdavCatalogHasPreparedHandoff(current) {
		return 0, ErrStorageHandoffChanged
	}
	next := webdavCatalogDocument{
		Revision:    current.Revision + 1,
		Catalog:     sanitized,
		Credentials: mergeWebdavCredentials(current.Credentials, encryptedCredentials, sanitized.Accounts),
		Device:      device,
	}
	next.Catalog.Handoff = current.Catalog.Handoff
	next.Catalog.StorageGeneration = current.Catalog.StorageGeneration
	next.Catalog.Revision = next.Revision
	payload, err := json.Marshal(next)
	if err != nil {
		return 0, fmt.Errorf("编码云端目录失败: %w", err)
	}
	conflict, err := c.casPut(ctx, c.catalogResource(), payload, etag, exists, "写入云端目录", func(readBack []byte) bool {
		var document webdavCatalogDocument
		return json.Unmarshal(readBack, &document) == nil && document.Revision == next.Revision
	})
	if err != nil {
		return 0, err
	}
	if conflict {
		// 交由上层重新 pull-merge-push；拿新 ETag 重放旧快照会覆盖并发设备刚写入的墓碑。
		return 0, errors.New(msgWebdavCatalogConflict)
	}
	return next.Revision, nil
}

func (c *WebdavClient) SaveRemoteCatalogIfRevision(ctx context.Context, catalog RemoteCatalog, encryptedCredentials map[string]EncryptedCredentialBlob, device DeviceInfo, expectedRevision int64) (int64, error) {
	return c.saveRemoteCatalogIfRevision(ctx, catalog, encryptedCredentials, device, expectedRevision, true)
}

func (c *WebdavClient) SavePreparedRemoteCatalogIfRevision(ctx context.Context, catalog RemoteCatalog, encryptedCredentials map[string]EncryptedCredentialBlob, device DeviceInfo, expectedRevision int64) (int64, error) {
	return c.saveRemoteCatalogIfRevision(ctx, catalog, encryptedCredentials, device, expectedRevision, false)
}

func (c *WebdavClient) saveRemoteCatalogIfRevision(ctx context.Context, catalog RemoteCatalog, encryptedCredentials map[string]EncryptedCredentialBlob, device DeviceInfo, expectedRevision int64, preserveHandoff bool) (int64, error) {
	if err := c.EnsureSchema(ctx); err != nil {
		return 0, err
	}
	sanitized := sanitizeRemoteCatalog(catalog)
	current, etag, exists, err := c.loadCatalogDocument(ctx)
	if err != nil {
		return 0, err
	}
	if current.Revision != expectedRevision {
		return 0, ErrRemoteCatalogChanged
	}
	if preserveHandoff && webdavCatalogHasPreparedHandoff(current) {
		return 0, ErrStorageHandoffChanged
	}
	if !preserveHandoff {
		if sanitized.Handoff == nil || sanitized.Handoff.State != StorageHandoffPrepared ||
			sanitized.StorageGeneration != sanitized.Handoff.Generation {
			return 0, errors.New("prepared storage catalog has an invalid handoff")
		}
		if err := validateStorageHandoffUpdate(
			current.Catalog.Handoff,
			current.Catalog.StorageGeneration,
			*sanitized.Handoff,
			current.Catalog.StorageGeneration,
		); err != nil {
			return 0, err
		}
	}
	next := webdavCatalogDocument{
		Revision:    current.Revision + 1,
		Catalog:     sanitized,
		Credentials: mergeWebdavCredentials(current.Credentials, encryptedCredentials, sanitized.Accounts),
		Device:      device,
	}
	if preserveHandoff {
		next.Catalog.Handoff = current.Catalog.Handoff
		next.Catalog.StorageGeneration = current.Catalog.StorageGeneration
	}
	next.Catalog.Revision = next.Revision
	payload, err := json.Marshal(next)
	if err != nil {
		return 0, fmt.Errorf("编码云端目录失败: %w", err)
	}
	conflict, err := c.casPut(ctx, c.catalogResource(), payload, etag, exists, "按修订号写入云端目录", func(readBack []byte) bool {
		var document webdavCatalogDocument
		return json.Unmarshal(readBack, &document) == nil && document.Revision == next.Revision
	})
	if err != nil {
		return 0, err
	}
	if conflict {
		return 0, ErrRemoteCatalogChanged
	}
	return next.Revision, nil
}

func (c *WebdavClient) LoadRemoteCatalog(ctx context.Context) (RemoteCatalog, map[string]EncryptedCredentialBlob, error) {
	document, _, _, err := c.loadCatalogDocument(ctx)
	if err != nil {
		return RemoteCatalog{}, nil, err
	}
	// 文件不存在时 document 为零值：空目录 + revision 0。
	catalog := document.Catalog
	if catalog.Accounts == nil {
		catalog.Accounts = []StorageAccount{}
	}
	if catalog.Games == nil {
		catalog.Games = []Game{}
	}
	if catalog.Tombstones.Games == nil {
		catalog.Tombstones.Games = map[string]time.Time{}
	}
	if catalog.Tombstones.Accounts == nil {
		catalog.Tombstones.Accounts = map[string]time.Time{}
	}
	catalog.Revision = document.Revision
	encrypted := document.Credentials
	if encrypted == nil {
		encrypted = map[string]EncryptedCredentialBlob{}
	}
	return catalog, encrypted, nil
}

// LaunchRevision reads the handoff and revision from one fresh GET. A
// migration or a missing document always needs full reconciliation.
func (c *WebdavClient) LaunchRevision(ctx context.Context) (int64, error) {
	doc, _, exists, err := c.loadCatalogDocument(ctx)
	if err != nil || !exists || doc.Catalog.Handoff != nil || doc.Catalog.StorageGeneration != 0 {
		return 0, err
	}
	return doc.Revision, nil
}

func (c *WebdavClient) LoadStorageHandoff(ctx context.Context) (StorageHandoff, error) {
	document, _, _, err := c.loadCatalogDocument(ctx)
	if err != nil {
		return StorageHandoff{}, err
	}
	if document.Catalog.Handoff == nil {
		return StorageHandoff{}, nil
	}
	return *document.Catalog.Handoff, nil
}

func (c *WebdavClient) SaveStorageHandoffIfGeneration(ctx context.Context, handoff StorageHandoff, expectedGeneration int64) error {
	return c.saveStorageHandoff(ctx, handoff, expectedGeneration, nil)
}

func (c *WebdavClient) SaveStorageHandoffIfGenerationAndRevision(ctx context.Context, handoff StorageHandoff, expectedGeneration, expectedRevision int64) error {
	if expectedRevision < 0 {
		return ErrRemoteCatalogChanged
	}
	return c.saveStorageHandoff(ctx, handoff, expectedGeneration, &expectedRevision)
}

func (c *WebdavClient) saveStorageHandoff(ctx context.Context, handoff StorageHandoff, expectedGeneration int64, expectedRevision *int64) error {
	if err := c.EnsureSchema(ctx); err != nil {
		return err
	}
	if err := validateStorageHandoff(handoff); err != nil {
		return err
	}
	for attempt := 0; attempt <= webdavCasRetries; attempt++ {
		current, etag, exists, err := c.loadCatalogDocument(ctx)
		if err != nil {
			return err
		}
		if expectedRevision != nil && current.Revision != *expectedRevision {
			return ErrRemoteCatalogChanged
		}
		if err := validateStorageHandoffUpdate(
			current.Catalog.Handoff,
			current.Catalog.StorageGeneration,
			handoff,
			expectedGeneration,
		); err != nil {
			return err
		}
		next := current
		next.Revision = current.Revision + 1
		next.Catalog.Revision = next.Revision
		next.Catalog.StorageGeneration = handoff.Generation
		handoffCopy := handoff
		next.Catalog.Handoff = &handoffCopy
		payload, err := json.Marshal(next)
		if err != nil {
			return fmt.Errorf("encode storage handoff: %w", err)
		}
		conflict, err := c.casPut(ctx, c.catalogResource(), payload, etag, exists, "write storage handoff", func(readBack []byte) bool {
			var document webdavCatalogDocument
			return json.Unmarshal(readBack, &document) == nil && document.Revision == next.Revision &&
				document.Catalog.Handoff != nil && storageHandoffIdentityMatches(*document.Catalog.Handoff, handoff) &&
				document.Catalog.Handoff.State == handoff.State && document.Catalog.StorageGeneration == handoff.Generation
		})
		if err != nil {
			return err
		}
		if !conflict {
			return nil
		}
	}
	return ErrStorageHandoffChanged
}

func (c *WebdavClient) ClearPreparedStorageHandoff(ctx context.Context, prepared StorageHandoff, previous StorageHandoff) error {
	if err := c.EnsureSchema(ctx); err != nil {
		return err
	}
	if err := validateStorageHandoff(prepared); err != nil {
		return err
	}
	if prepared.State != StorageHandoffPrepared {
		return ErrStorageHandoffChanged
	}
	if strings.TrimSpace(previous.TransactionID) == "" {
		if strings.TrimSpace(previous.SourceAccountID) != "" || strings.TrimSpace(previous.TargetAccountID) != "" ||
			strings.TrimSpace(previous.InitiatingDeviceID) != "" || strings.TrimSpace(previous.State) != "" ||
			previous.Generation < 0 || !previous.CommittedAt.IsZero() {
			return ErrStorageHandoffChanged
		}
	} else if validateStorageHandoff(previous) != nil || previous.State != StorageHandoffCommitted {
		return ErrStorageHandoffChanged
	}
	if previous.Generation >= prepared.Generation {
		return ErrStorageHandoffChanged
	}
	current, etag, exists, err := c.loadCatalogDocument(ctx)
	if err != nil {
		return err
	}
	if webdavCatalogHandoffMatches(current, previous) {
		return nil
	}
	if current.Catalog.Handoff == nil ||
		current.Catalog.Handoff.State != StorageHandoffPrepared ||
		!storageHandoffIdentityMatches(*current.Catalog.Handoff, prepared) ||
		current.Catalog.StorageGeneration != prepared.Generation {
		return ErrStorageHandoffChanged
	}
	next := current
	next.Revision = current.Revision + 1
	next.Catalog.Revision = next.Revision
	next.Catalog.StorageGeneration = previous.Generation
	if strings.TrimSpace(previous.TransactionID) == "" {
		next.Catalog.Handoff = nil
	} else {
		previousCopy := previous
		next.Catalog.Handoff = &previousCopy
	}
	payload, err := json.Marshal(next)
	if err != nil {
		return fmt.Errorf("encode storage handoff cleanup: %w", err)
	}
	conflict, err := c.casPut(ctx, c.catalogResource(), payload, etag, exists, "clear prepared storage handoff", func(readBack []byte) bool {
		var document webdavCatalogDocument
		if json.Unmarshal(readBack, &document) != nil || document.Revision != next.Revision {
			return false
		}
		return webdavCatalogHandoffMatches(document, previous)
	})
	if err != nil {
		return err
	}
	if conflict {
		return ErrStorageHandoffChanged
	}
	return nil
}

func webdavCatalogHandoffMatches(document webdavCatalogDocument, expected StorageHandoff) bool {
	if document.Catalog.StorageGeneration != expected.Generation {
		return false
	}
	if strings.TrimSpace(expected.TransactionID) == "" {
		return document.Catalog.Handoff == nil
	}
	return document.Catalog.Handoff != nil && storageHandoffSemanticallyMatches(*document.Catalog.Handoff, expected)
}

func storageHandoffSemanticallyMatches(left, right StorageHandoff) bool {
	return storageHandoffIdentityMatches(left, right) &&
		strings.TrimSpace(left.InitiatingDeviceID) == strings.TrimSpace(right.InitiatingDeviceID) &&
		left.State == right.State && left.CommittedAt.Equal(right.CommittedAt)
}

func webdavCatalogHasPreparedHandoff(document webdavCatalogDocument) bool {
	return document.Catalog.Handoff != nil && document.Catalog.Handoff.State == StorageHandoffPrepared
}

func (c *WebdavClient) rejectPreparedStorageHandoff(ctx context.Context) error {
	document, _, _, err := c.loadCatalogDocument(ctx)
	if err != nil {
		return err
	}
	if webdavCatalogHasPreparedHandoff(document) {
		return ErrStorageHandoffChanged
	}
	return nil
}

func (c *WebdavClient) LoadCatalogRevision(ctx context.Context) (int64, error) {
	document, _, _, err := c.loadCatalogDocument(ctx)
	if err != nil {
		return 0, err
	}
	return document.Revision, nil
}

func (c *WebdavClient) IncrementCatalogRevision(ctx context.Context) (int64, error) {
	if err := c.EnsureSchema(ctx); err != nil {
		return 0, err
	}
	for attempt := 0; attempt <= webdavCasRetries; attempt++ {
		current, etag, exists, err := c.loadCatalogDocument(ctx)
		if err != nil {
			return 0, err
		}
		if webdavCatalogHasPreparedHandoff(current) {
			return 0, ErrStorageHandoffChanged
		}
		next := current
		next.Revision = current.Revision + 1
		next.Catalog.Revision = next.Revision
		payload, err := json.Marshal(next)
		if err != nil {
			return 0, fmt.Errorf("编码云端目录失败: %w", err)
		}
		conflict, err := c.casPut(ctx, c.catalogResource(), payload, etag, exists, "写入云端目录", func(readBack []byte) bool {
			var document webdavCatalogDocument
			return json.Unmarshal(readBack, &document) == nil && document.Revision == next.Revision
		})
		if err != nil {
			return 0, err
		}
		if !conflict {
			return next.Revision, nil
		}
	}
	return 0, errors.New(msgWebdavCatalogConflict)
}

func (c *WebdavClient) manifestResource(gameID string) string {
	return c.resourceURL("manifests", strings.TrimSpace(gameID)+".json")
}

func (c *WebdavClient) LoadRemoteManifest(ctx context.Context, gameID string) (RemoteManifestRecord, error) {
	gameID = strings.TrimSpace(gameID)
	if err := ValidateGameID(gameID); err != nil {
		return RemoteManifestRecord{}, err
	}
	body, etag, exists, err := c.getResource(ctx, c.manifestResource(gameID), "读取云端存档索引")
	if err != nil {
		return RemoteManifestRecord{}, err
	}
	if !exists {
		return RemoteManifestRecord{}, nil
	}
	var record RemoteManifestRecord
	if err := json.Unmarshal(body, &record); err != nil {
		return RemoteManifestRecord{}, fmt.Errorf("解析云端存档索引失败: %w", err)
	}
	record.Manifest.Version = record.Version
	if etag != "" {
		record.Token = "etag:" + etag
	}
	return record, nil
}

func (c *WebdavClient) ListRemoteManifestHeads(ctx context.Context) ([]RemoteManifestHead, error) {
	result, status, err := c.propfind(ctx, c.resourceURL("manifests"), "1", webdavPropfindListBody)
	if err != nil {
		return nil, err
	}
	if result == nil {
		if status == http.StatusNotFound {
			return nil, nil
		}
		return nil, webdavStatusError("列举云端存档索引", status)
	}
	heads := make([]RemoteManifestHead, 0, len(result.Responses))
	for _, entry := range result.Responses {
		for _, propstat := range entry.Propstats {
			if !propstatOK(propstat.Status) || propstat.Prop.ResourceType == nil || propstat.Prop.ResourceType.Collection != nil {
				continue
			}
			gameID := webdavManifestGameID(entry.Href)
			if gameID == "" {
				continue
			}
			if err := ValidateGameID(gameID); err != nil {
				return nil, fmt.Errorf("云端存档索引包含非法游戏 ID: %w", err)
			}
			head := RemoteManifestHead{GameID: gameID}
			etag := strings.TrimSpace(propstat.Prop.GetETag)
			length := strings.TrimSpace(propstat.Prop.GetContentLength)
			modified := strings.TrimSpace(propstat.Prop.GetLastModified)
			if parsed, parseErr := http.ParseTime(modified); parseErr == nil {
				head.UpdatedAt = parsed
			}
			switch {
			case etag != "":
				head.Token = "etag:" + etag
			case modified != "" && length != "":
				head.Token = "meta:" + modified + ":" + length
			default:
				body, _, exists, loadErr := c.getResource(ctx, c.manifestResource(gameID), "读取云端存档索引")
				if loadErr != nil {
					return nil, loadErr
				}
				if !exists {
					continue
				}
				head.Token = fmt.Sprintf("body:%x", sha256.Sum256(body))
				var record RemoteManifestRecord
				if json.Unmarshal(body, &record) == nil {
					head.Version = record.Version
					head.UpdatedByDevice = record.UpdatedByDevice
					if !record.UpdatedAt.IsZero() {
						head.UpdatedAt = record.UpdatedAt
					}
				}
			}
			heads = append(heads, head)
			break
		}
	}
	sort.Slice(heads, func(i, j int) bool { return heads[i].GameID < heads[j].GameID })
	return heads, nil
}

func webdavManifestGameID(href string) string {
	href = strings.TrimSuffix(strings.TrimSpace(href), "/")
	if unescaped, err := url.PathUnescape(href); err == nil {
		href = unescaped
	}
	filename := href
	if index := strings.LastIndex(filename, "/"); index >= 0 {
		filename = filename[index+1:]
	}
	if !strings.HasSuffix(strings.ToLower(filename), ".json") {
		return ""
	}
	return strings.TrimSpace(filename[:len(filename)-len(".json")])
}

func (c *WebdavClient) SaveRemoteManifest(ctx context.Context, record RemoteManifestRecord) error {
	record.GameID = strings.TrimSpace(record.GameID)
	if err := ValidateGameID(record.GameID); err != nil {
		return err
	}
	if err := c.EnsureSchema(ctx); err != nil {
		return err
	}
	if err := c.rejectPreparedStorageHandoff(ctx); err != nil {
		return err
	}
	payload, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("编码云端存档索引失败: %w", err)
	}
	// 无条件覆盖已有远端 manifest。
	if _, err := c.casPut(ctx, c.manifestResource(record.GameID), payload, "", true, "写入云端存档索引", nil); err != nil {
		return err
	}
	return nil
}

func (c *WebdavClient) SaveRemoteManifestIfVersion(ctx context.Context, record RemoteManifestRecord, expectedVersion int) error {
	record.GameID = strings.TrimSpace(record.GameID)
	if err := ValidateGameID(record.GameID); err != nil {
		return err
	}
	if err := c.EnsureSchema(ctx); err != nil {
		return err
	}
	if err := c.rejectPreparedStorageHandoff(ctx); err != nil {
		return err
	}
	resource := c.manifestResource(record.GameID)
	body, etag, exists, err := c.getResource(ctx, resource, "读取云端存档索引")
	if err != nil {
		return err
	}
	if exists {
		var current RemoteManifestRecord
		if err := json.Unmarshal(body, &current); err != nil {
			return fmt.Errorf("解析云端存档索引失败: %w", err)
		}
		if current.Version != expectedVersion {
			return ErrRemoteManifestChanged
		}
	} else if expectedVersion != 0 {
		return ErrRemoteManifestChanged
	}

	payload, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("编码云端存档索引失败: %w", err)
	}
	conflict, err := c.casPut(ctx, resource, payload, etag, exists, "写入云端存档索引", func(readBack []byte) bool {
		var current RemoteManifestRecord
		return json.Unmarshal(readBack, &current) == nil &&
			current.Version == record.Version &&
			current.Manifest.Hash == record.Manifest.Hash
	})
	if err != nil {
		return err
	}
	if conflict {
		return ErrRemoteManifestChanged
	}
	return nil
}

func (c *WebdavClient) ClearGameRecords(ctx context.Context, gameID string) error {
	gameID = strings.TrimSpace(gameID)
	if err := ValidateGameID(gameID); err != nil {
		return err
	}
	if err := c.rejectPreparedStorageHandoff(ctx); err != nil {
		return err
	}
	return c.deleteResource(ctx, c.manifestResource(gameID), "删除云端存档索引")
}

func (c *WebdavClient) ValidateAccess(ctx context.Context) error {
	return c.validateReadWrite(ctx)
}

// ---- ObjectStore ----

func splitObjectKey(key string) ([]string, error) {
	normalized := strings.Trim(strings.TrimSpace(key), "/")
	if normalized == "" {
		return nil, errors.New("对象键为空")
	}
	segments := strings.Split(normalized, "/")
	for _, segment := range segments {
		if segment == "" || segment == "." || segment == ".." || strings.Contains(segment, "\\") {
			return nil, errors.New("对象键包含非法路径段")
		}
	}
	return segments, nil
}

// ensureObjectParents 为对象 key 逐级建目录（root 与 objects 已由 EnsureSchema 保证）
func (c *WebdavClient) ensureObjectParents(ctx context.Context, segments []string) error {
	full := append(append([]string{}, c.rootSegments...), segments...)
	for i := len(c.rootSegments) + 1; i < len(full); i++ {
		if err := c.mkcol(ctx, full[:i]); err != nil {
			return err
		}
	}
	return nil
}

func (c *WebdavClient) resourceExists(ctx context.Context, resource string) (bool, error) {
	response, err := c.do(ctx, http.MethodHead, resource, nil, nil, 0)
	if err != nil {
		return false, err
	}
	discardBody(response)
	if response.StatusCode < 300 {
		return true, nil
	}
	if response.StatusCode == http.StatusNotFound {
		return false, nil
	}
	return false, webdavStatusError("查询云端对象", response.StatusCode)
}

func (c *WebdavClient) PutObjectFromFile(ctx context.Context, key string, path string) error {
	if err := c.EnsureSchema(ctx); err != nil {
		return err
	}
	if err := c.rejectPreparedStorageHandoff(ctx); err != nil {
		return err
	}
	keySegments, err := splitObjectKey(key)
	if err != nil {
		return err
	}
	segments := append([]string{"objects"}, keySegments...)
	resource := c.resourceURL(segments...)

	if err := c.ensureObjectParents(ctx, segments); err != nil {
		return err
	}

	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("打开待上传文件失败: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("读取待上传文件信息失败: %w", err)
	}

	headers := map[string]string{"Content-Type": "application/octet-stream"}
	response, err := c.do(ctx, http.MethodPut, resource, headers, file, info.Size())
	if err != nil {
		return err
	}
	discardBody(response)
	if response.StatusCode >= 300 {
		return webdavStatusError("上传云端对象", response.StatusCode)
	}
	return nil
}

func (c *WebdavClient) DownloadObjectToFile(ctx context.Context, key string, path string) error {
	keySegments, err := splitObjectKey(key)
	if err != nil {
		return err
	}
	resource := c.resourceURL(append([]string{"objects"}, keySegments...)...)
	response, err := c.do(ctx, http.MethodGet, resource, nil, nil, 0)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 {
		return webdavStatusError("下载云端对象", response.StatusCode)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("创建下载目录失败: %w", err)
	}
	file, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("创建下载文件失败: %w", err)
	}
	defer file.Close()
	if _, err := io.Copy(file, response.Body); err != nil {
		return fmt.Errorf("写入下载文件失败: %w", err)
	}
	return nil
}

func (c *WebdavClient) GetObjectBytes(ctx context.Context, key string) ([]byte, error) {
	keySegments, err := splitObjectKey(key)
	if err != nil {
		return nil, err
	}
	resource := c.resourceURL(append([]string{"objects"}, keySegments...)...)
	body, _, exists, err := c.getResource(ctx, resource, "读取云端对象")
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, webdavStatusError("读取云端对象", http.StatusNotFound)
	}
	return body, nil
}

func (c *WebdavClient) DeleteObject(ctx context.Context, key string) error {
	if err := c.rejectPreparedStorageHandoff(ctx); err != nil {
		return err
	}
	keySegments, err := splitObjectKey(key)
	if err != nil {
		return err
	}
	resource := c.resourceURL(append([]string{"objects"}, keySegments...)...)
	return c.deleteResource(ctx, resource, "删除云端对象")
}

// ClearPrefix 删除对象前缀对应的集合（WebDAV DELETE 目录即递归），404 视为成功
func (c *WebdavClient) ClearPrefix(ctx context.Context, prefix string) error {
	if err := c.rejectPreparedStorageHandoff(ctx); err != nil {
		return err
	}
	segments, err := splitObjectKey(prefix)
	if err != nil {
		return err
	}
	resource := c.resourceURL(append([]string{"objects"}, segments...)...)
	return c.deleteResource(ctx, resource, "删除云端对象目录")
}

func (c *WebdavClient) ClearGameFiles(ctx context.Context, gameID string) error {
	segments, err := splitObjectKey(gameID)
	if err != nil || len(segments) != 1 || segments[0] != gameID {
		return errors.New("游戏 ID 包含非法路径段")
	}
	return c.ClearPrefix(ctx, fmt.Sprintf("games/%s/", gameID))
}

// ---- 用量与校验 ----

func decodedWebdavPath(value string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil {
		return "", err
	}
	decoded, err := url.PathUnescape(parsed.EscapedPath())
	if err != nil {
		return "", err
	}
	if decoded == "" {
		return "", errors.New("WebDAV href 路径为空")
	}
	if !strings.HasPrefix(decoded, "/") {
		decoded = "/" + decoded
	}
	return strings.TrimRight(decoded, "/"), nil
}

// ListObjects 实现 ObjectLister：使用重复的 Depth:1 PROPFIND 递归列举前缀对象，
// 避免依赖部分服务器禁用的 Depth:infinity。目录不存在按空列表处理。
func (c *WebdavClient) ListObjects(ctx context.Context, prefix string) ([]RemoteObjectInfo, error) {
	prefixSegments, err := splitObjectKey(prefix)
	if err != nil {
		return nil, err
	}
	normalizedPrefix := strings.Join(prefixSegments, "/")
	objectRootPath, err := decodedWebdavPath(c.resourceURL("objects"))
	if err != nil {
		return nil, fmt.Errorf("解析 WebDAV 对象根路径失败: %w", err)
	}

	collections := []string{normalizedPrefix}
	visited := make(map[string]bool)
	seenObjects := make(map[string]bool)
	var objects []RemoteObjectInfo
	for index := 0; index < len(collections); index++ {
		currentPrefix := collections[index]
		if visited[currentPrefix] {
			continue
		}
		visited[currentPrefix] = true

		currentSegments, err := splitObjectKey(currentPrefix)
		if err != nil {
			return nil, err
		}
		segments := append([]string{"objects"}, currentSegments...)
		result, status, err := c.propfind(ctx, c.resourceURL(segments...), "1", webdavPropfindListBody)
		if err != nil {
			return nil, err
		}
		if result == nil {
			if status == http.StatusNotFound {
				if index == 0 {
					return nil, nil
				}
				return nil, fmt.Errorf("列举云端对象不完整: 已发现的集合 %s 返回 404", currentPrefix)
			}
			return nil, webdavStatusError("列举云端对象", status)
		}

		sawCurrentCollection := false
		for _, entry := range result.Responses {
			hrefPath, err := decodedWebdavPath(entry.Href)
			if err != nil {
				return nil, fmt.Errorf("列举云端对象时解析 href 失败: %w", err)
			}
			objectPathPrefix := objectRootPath + "/"
			if !strings.HasPrefix(hrefPath, objectPathPrefix) {
				continue
			}
			key := strings.TrimPrefix(hrefPath, objectPathPrefix)
			if key != normalizedPrefix && !strings.HasPrefix(key, normalizedPrefix+"/") {
				continue
			}
			var successfulPropstats []webdavPropstat
			var rejectedStatuses []string
			resourceTypeKnown := false
			isCollection := false
			for _, propstat := range entry.Propstats {
				if propstatOK(propstat.Status) {
					successfulPropstats = append(successfulPropstats, propstat)
					if propstat.Prop.ResourceType != nil {
						currentIsCollection := propstat.Prop.ResourceType.Collection != nil
						if resourceTypeKnown && currentIsCollection != isCollection {
							return nil, fmt.Errorf("列举云端对象不完整: %s 的 resourcetype 冲突", key)
						}
						resourceTypeKnown = true
						isCollection = currentIsCollection
					}
				} else if statusText := strings.TrimSpace(propstat.Status); statusText != "" {
					rejectedStatuses = append(rejectedStatuses, statusText)
				}
			}
			if len(successfulPropstats) == 0 {
				statusText := "无可用属性状态"
				if len(rejectedStatuses) > 0 {
					statusText = strings.Join(rejectedStatuses, ", ")
				}
				return nil, fmt.Errorf("列举云端对象不完整: %s 返回 %s", key, statusText)
			}
			if !resourceTypeKnown {
				return nil, fmt.Errorf("列举云端对象不完整: %s 缺少可用的 resourcetype", key)
			}
			if key == currentPrefix {
				if !isCollection {
					return nil, fmt.Errorf("列举云端对象不完整: %s 的当前资源不是集合", currentPrefix)
				}
				sawCurrentCollection = true
				continue
			}
			remainder := strings.TrimPrefix(key, currentPrefix+"/")
			if remainder == key || remainder == "" || strings.Contains(remainder, "/") || remainder == "." || remainder == ".." {
				continue
			}

			if isCollection {
				if !visited[key] {
					collections = append(collections, key)
				}
				continue
			}
			if seenObjects[key] {
				continue
			}
			seenObjects[key] = true
			info := RemoteObjectInfo{Key: key}
			contentLengthKnown := false
			for _, propstat := range successfulPropstats {
				if value := strings.TrimSpace(propstat.Prop.GetContentLength); value != "" {
					size, err := strconv.ParseInt(value, 10, 64)
					if err != nil || size < 0 {
						return nil, fmt.Errorf("列举云端对象不完整: %s 的 getcontentlength 无效", key)
					}
					if contentLengthKnown && info.Size != size {
						return nil, fmt.Errorf("列举云端对象不完整: %s 的 getcontentlength 冲突", key)
					}
					info.Size = size
					contentLengthKnown = true
				}
				if value := strings.TrimSpace(propstat.Prop.GetLastModified); value != "" {
					if parsed, err := http.ParseTime(value); err == nil {
						info.LastModified = parsed
					}
				}
			}
			if !contentLengthKnown {
				return nil, fmt.Errorf("列举云端对象不完整: %s 缺少可用的 getcontentlength", key)
			}
			objects = append(objects, info)
		}
		if !sawCurrentCollection {
			return nil, fmt.Errorf("列举云端对象不完整: 响应未确认当前集合 %s", currentPrefix)
		}
	}
	return objects, nil
}

type webdavMultistatus struct {
	Responses []webdavPropfindEntry `xml:"response"`
}

type webdavPropfindEntry struct {
	Href      string           `xml:"href"`
	Propstats []webdavPropstat `xml:"propstat"`
}

type webdavPropstat struct {
	Status string     `xml:"status"`
	Prop   webdavProp `xml:"prop"`
}

type webdavProp struct {
	QuotaUsedBytes   string              `xml:"quota-used-bytes"`
	GetContentLength string              `xml:"getcontentlength"`
	GetLastModified  string              `xml:"getlastmodified"`
	GetETag          string              `xml:"getetag"`
	ResourceType     *webdavResourceType `xml:"resourcetype"`
}

type webdavResourceType struct {
	Collection *struct{} `xml:"collection"`
}

// propfind 执行 PROPFIND；状态码 >=300 时返回 (nil, status, nil) 由调用方按语义处理
func (c *WebdavClient) propfind(ctx context.Context, resource string, depth string, body string) (*webdavMultistatus, int, error) {
	headers := map[string]string{"Depth": depth, "Content-Type": "application/xml"}
	response, err := c.do(ctx, "PROPFIND", resource, headers, strings.NewReader(body), int64(len(body)))
	if err != nil {
		return nil, 0, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, response.StatusCode, fmt.Errorf("读取 WebDAV 响应失败: %w", err)
	}
	if response.StatusCode >= 300 {
		return nil, response.StatusCode, nil
	}
	var status webdavMultistatus
	if err := xml.Unmarshal(raw, &status); err != nil {
		return nil, response.StatusCode, fmt.Errorf("解析 WebDAV 响应失败: %w", err)
	}
	return &status, response.StatusCode, nil
}

func propstatOK(status string) bool {
	return strings.Contains(status, "200")
}

// quotaUsedBytes 通过 RFC4331 quota-used-bytes 查询用量；ok=false 表示服务器未提供配额
func (c *WebdavClient) quotaUsedBytes(ctx context.Context) (int64, bool, error) {
	result, status, err := c.propfind(ctx, c.resourceURL(), "0", webdavPropfindQuotaBody)
	if err != nil {
		return 0, false, err
	}
	if status == http.StatusNotFound {
		// root 尚未创建，视为无占用
		return 0, true, nil
	}
	if status == http.StatusUnauthorized {
		return 0, false, webdavStatusError("查询云端存储用量", status)
	}
	if result == nil {
		return 0, false, nil
	}
	for _, entry := range result.Responses {
		for _, propstat := range entry.Propstats {
			if !propstatOK(propstat.Status) {
				continue
			}
			value := strings.TrimSpace(propstat.Prop.QuotaUsedBytes)
			if value == "" {
				continue
			}
			// 部分服务器用负数表示配额不可用
			if used, err := strconv.ParseInt(value, 10, 64); err == nil && used >= 0 {
				return used, true, nil
			}
		}
	}
	return 0, false, nil
}

// sumUsageBytes 对 root 做 Depth:infinity PROPFIND 求和；服务器拒绝或条目过多时放弃返回 0
func (c *WebdavClient) sumUsageBytes(ctx context.Context) (int64, error) {
	result, status, err := c.propfind(ctx, c.resourceURL(), "infinity", webdavPropfindUsageBody)
	if err != nil {
		return 0, err
	}
	if status == http.StatusUnauthorized {
		return 0, webdavStatusError("查询云端存储用量", status)
	}
	if result == nil {
		return 0, nil
	}
	var total int64
	count := 0
	for _, entry := range result.Responses {
		for _, propstat := range entry.Propstats {
			if !propstatOK(propstat.Status) || propstat.Prop.ResourceType == nil || propstat.Prop.ResourceType.Collection != nil {
				continue
			}
			value := strings.TrimSpace(propstat.Prop.GetContentLength)
			if value == "" {
				continue
			}
			size, err := strconv.ParseInt(value, 10, 64)
			if err != nil || size < 0 {
				continue
			}
			count++
			if count > webdavUsageSumLimit {
				return 0, nil
			}
			total += size
			break
		}
	}
	return total, nil
}

func (c *WebdavClient) FetchAccountUsageBytes(ctx context.Context) (int64, error) {
	used, ok, err := c.quotaUsedBytes(ctx)
	if err != nil {
		return 0, err
	}
	if ok {
		return used, nil
	}
	return c.sumUsageBytes(ctx)
}

func (c *WebdavClient) validateConditionalWrites(ctx context.Context, resource string) error {
	put := func(payload string, headers map[string]string) (int, error) {
		response, err := c.do(ctx, http.MethodPut, resource, headers, strings.NewReader(payload), int64(len(payload)))
		if err != nil {
			return 0, err
		}
		status := response.StatusCode
		discardBody(response)
		return status, nil
	}

	status, err := put("gamesync-probe-create", map[string]string{"If-None-Match": "*", "Content-Type": "text/plain"})
	if err != nil {
		return err
	}
	if status >= 300 {
		return webdavStatusError("写入 WebDAV 条件探针", status)
	}
	status, err = put("gamesync-probe-duplicate", map[string]string{"If-None-Match": "*", "Content-Type": "text/plain"})
	if err != nil {
		return err
	}
	if status != http.StatusPreconditionFailed {
		return errors.New(msgWebdavCASUnsupported)
	}

	body, firstETag, exists, err := c.getResource(ctx, resource, "读取 WebDAV 条件探针")
	if err != nil {
		return err
	}
	if !exists || string(body) != "gamesync-probe-create" || !isStrongWebdavETag(firstETag) {
		return errors.New(msgWebdavCASUnsupported)
	}
	status, err = put("gamesync-probe-update", map[string]string{"If-Match": firstETag, "Content-Type": "text/plain"})
	if err != nil {
		return err
	}
	if status >= 300 {
		return webdavStatusError("更新 WebDAV 条件探针", status)
	}
	body, secondETag, exists, err := c.getResource(ctx, resource, "读取 WebDAV 条件探针")
	if err != nil {
		return err
	}
	if !exists || string(body) != "gamesync-probe-update" || !isStrongWebdavETag(secondETag) || secondETag == firstETag {
		return errors.New(msgWebdavCASUnsupported)
	}
	status, err = put("gamesync-probe-stale", map[string]string{"If-Match": firstETag, "Content-Type": "text/plain"})
	if err != nil {
		return err
	}
	if status != http.StatusPreconditionFailed {
		return errors.New(msgWebdavCASUnsupported)
	}
	return nil
}

// validateReadWrite 验证连通与认证、可写能力和目录同步所需的条件写语义。
func (c *WebdavClient) validateReadWrite(ctx context.Context) error {
	if err := c.EnsureSchema(ctx); err != nil {
		return err
	}
	_, status, err := c.propfind(ctx, c.resourceURL(), "0", webdavPropfindQuotaBody)
	if err != nil {
		return err
	}
	// 个别服务器不支持 PROPFIND（405）时不阻断，仍以探针写删为准
	if status >= 300 && status != http.StatusMethodNotAllowed {
		return webdavStatusError("访问 WebDAV 目录", status)
	}

	probe := c.resourceURL(fmt.Sprintf(".gamesync-probe-%d", time.Now().UnixNano()))
	defer func() { _ = c.deleteResource(ctx, probe, "删除探针文件") }()
	if err := c.validateConditionalWrites(ctx, probe); err != nil {
		return err
	}
	return nil
}

func (c *WebdavClient) ValidateObjectAccess(ctx context.Context) error {
	return c.validateReadWrite(ctx)
}

// VerifyWebdavAccount 校验连通、可写能力并探测远端用量。
func VerifyWebdavAccount(ctx context.Context, account StorageAccount) (StorageAccount, error) {
	verified := account
	now := time.Now()
	verified.LastVerifiedAt = &now
	verified.LastError = ""

	client, err := NewWebdavClient(account)
	if err != nil {
		verified.LastError = err.Error()
		return verified, err
	}
	if err := client.ValidateAccess(ctx); err != nil {
		verified.LastError = err.Error()
		return verified, err
	}

	usedBytes, err := client.FetchAccountUsageBytes(ctx)
	if err != nil {
		return verified, nil
	}
	verified.UsedBytes = usedBytes
	return verified, nil
}
