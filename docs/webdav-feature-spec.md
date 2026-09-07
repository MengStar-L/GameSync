# WebDAV 单后端功能规范

GameSync 只支持 WebDAV 存储。目录索引、同步清单、存档对象、历史备份和封面均写入用户自己的 WebDAV 根目录。应用允许保存多个 WebDAV 连接，但同一时刻只有一个启用的主连接。

## 1. 接口抽象（internal/core/storage.go，新文件，签名逐字执行）

```go
// CatalogStore 承载目录索引与游戏清单（WebDAV JSON 文件 + ETag CAS）
type CatalogStore interface {
    EnsureSchema(ctx context.Context) error
    SaveRemoteCatalog(ctx context.Context, catalog RemoteCatalog, encryptedCredentials map[string]EncryptedCredentialBlob, device DeviceInfo) (int64, error)
    LoadRemoteCatalog(ctx context.Context) (RemoteCatalog, map[string]EncryptedCredentialBlob, error)
    LoadCatalogRevision(ctx context.Context) (int64, error)
    IncrementCatalogRevision(ctx context.Context) (int64, error)
    LoadRemoteManifest(ctx context.Context, gameID string) (RemoteManifestRecord, error)
    SaveRemoteManifest(ctx context.Context, record RemoteManifestRecord) error
    SaveRemoteManifestIfVersion(ctx context.Context, record RemoteManifestRecord, expectedVersion int) error
    ClearGameRecords(ctx context.Context, gameID string) error
    ValidateAccess(ctx context.Context) error
}

// ObjectStore 承载存档对象、备份 zip 和封面
type ObjectStore interface {
    PutObjectFromFile(ctx context.Context, key string, path string) error
    DownloadObjectToFile(ctx context.Context, key string, path string) error
    GetObjectBytes(ctx context.Context, key string) ([]byte, error)
    DeleteObject(ctx context.Context, key string) error
    ClearPrefix(ctx context.Context, prefix string) error
    ClearGameFiles(ctx context.Context, gameID string) error
    FetchAccountUsageBytes(ctx context.Context) (int64, error)
    ValidateObjectAccess(ctx context.Context) error
}

type StorageGateway struct {
    Catalog CatalogStore
    Objects ObjectStore
}
```

生产运行时只允许 `WebdavClient` 实现这两个接口。接口保留是为了隔离同步领域逻辑、支持错误注入和双服务器迁移测试，不代表仍有可选 provider。

## 2. 账号模型

```go
WebdavURL      string `json:"webdavUrl,omitempty"`       // 例 https://dav.example.com/remote.php/dav/files/user
WebdavUsername string `json:"webdavUsername,omitempty"`
WebdavPassword string `json:"webdavPassword,omitempty"`  // 建议用应用专用密码
WebdavRoot     string `json:"webdavRoot,omitempty"`      // 服务器上的根目录，默认 "GameSync"
```

- 类型统一为 `StorageAccount`，不存在 provider 字段或其他后端凭据字段。
- 稳定 ID 由规范化服务器 URL、根目录和用户名生成。
- `WebdavPassword` 在本机状态中使用系统凭据保护；远端公开目录不写入明文密码。
- 服务器地址、用户名和密码必填，根目录缺省为 `GameSync`。

## 3. WebDAV 实现（internal/core/webdav.go，新文件）

`WebdavClient` 同时实现 `CatalogStore` 与 `ObjectStore`，由 `NewWebdavClient(account StorageAccount)` 构造。

服务器布局（root 相对账号 WebdavURL + WebdavRoot）：
- `catalog/catalog.json` —— {revision int64, catalog RemoteCatalog, credentials map, device}
- `manifests/<gameID>.json` —— RemoteManifestRecord 原样 JSON
- `objects/<key>` —— key 即现有对象键（`games/<id>/objects/<sha>` 等），按路径存文件

语义映射：
- EnsureSchema = 递归 MKCOL 建 root/catalog/manifests/objects（405 视为已存在）。
- CAS：GET 记录强 ETag → PUT 带 If-Match（新建用 If-None-Match: *）；412 = 并发冲突。
  服务器必须返回强 ETag 并正确执行条件写；写后读不能替代 CAS，不满足要求的服务器会在验证阶段被拒绝。
- SaveRemoteCatalog：读 catalog.json（拿 ETag 与旧 revision）→ 写入 revision=旧+1 的新文档
  （If-Match CAS，412 时重读重试 ≤3 次）→ 返回新 revision。
  IncrementCatalogRevision 同法只改 revision；LoadCatalogRevision 只读 revision 字段；
  文件不存在返回 revision 0 / 空目录。
- SaveRemoteManifestIfVersion：读 manifests/<id>.json 校验 Version==expected → If-Match PUT；
  版本不符返回 ErrRemoteManifestChanged（复用现有错误变量）。
- ClearGameRecords = 删 manifests/<id>.json；ClearGameFiles/ClearPrefix = DELETE 对应目录/
  前缀（WebDAV DELETE 目录即递归；对不存在的 404 视为成功）。
- FetchAccountUsageBytes：PROPFIND root 取 RFC4331 quota-used-bytes；服务器不支持时对
  root 做 Depth:infinity PROPFIND 求和（>2000 项则放弃返回 0，避免慢）。
- ValidateAccess/ValidateObjectAccess：PROPFIND root（验证连通+认证）+ 写删探针文件，验证可写、强 ETag、If-Match 和 If-None-Match 语义。
- HTTP：Basic Auth；PROPFIND/MKCOL 用自定义 method 的 http.Request；超时 30s；
  所有路径段 url.PathEscape；4xx/5xx 错误包含中文说明（401→"认证失败，请检查用户名与应用密码"）。
- `VerifyWebdavAccount(ctx, account) (StorageAccount, error)`：连通、可写和配额探测，
  回填 verificationState、usedBytes 和 lastError。

## 4. 应用接线

- `newCatalogStore`、`newObjectStore` 和 `newSplitStorageGateway` 校验账号后直接构造 WebDAV 客户端，不按 provider 分支。
- `VerifyAccount` 只调用 WebDAV 验证。
- 主连接承载目录索引和默认对象存储。停用连接仍可用于读取其历史备份，但不会接收新写入。
- 恢复密码仅用于加密备份其他已保存 WebDAV 连接的密码，不承诺找回当前主连接的登录密码。

## 5. 前端

**welcome.js**：删除存储方式选择，配置云端存储时直接打开 WebDAV 表单；恢复备份和先逛逛入口保留。

**accounts.js**：
- 表单仅包含服务器地址、用户名、密码和根目录，根目录默认 `GameSync`。
- 提交严格使用 WebDAV 字段白名单，不透传服务端验证或主连接状态。
- 连接卡展示服务器、根目录、用户名、空间用量和验证状态。
- “迁移 WebDAV”可选择已有停用连接，也可新建目标连接。

**mock.js**：只提供 WebDAV 示例和 WebDAV 到 WebDAV 的迁移流程。

**settings.js**：架构说明只描述 WebDAV 根目录内的 `catalog/`、`manifests/` 和 `objects/`。

## 6. WebDAV 到 WebDAV 迁移

- 目标连接的规范化 namespace ID 必须与当前主连接不同；服务器、根目录或用户名任一变化均可构成新目标。
- 流程为：验证目标、同步并冻结源端、生成完整清单、复制目录/存档/备份/封面、校验、发布目标目录、CAS 交接、本地原子重挂、停用源连接。
- 失败或取消不会删除源对象，也不会提前改变游戏路由。
- 设置恢复密码只更新凭据状态，不会隐式启动迁移；继续或取消均由用户在持久迁移入口明确触发。
- 主连接及仍被游戏、备份、封面、锚点、迁移或交接引用的备用连接不可删除。
- 成功后目标成为唯一启用的主连接，源连接作为停用连接保留。

## 7. 验收纪律

- go build ./... + go test ./internal/core/... 必须过；新增 webdav_test.go 用 httptest 模拟
  DAV 服务器覆盖：CAS 冲突(412)、无强 ETag/条件写拒绝、EnsureSchema 幂等、Validate 探针。
- 不回退近期修复（脏字段提交、FLIP、增量渲染和同步修复）。用户可见文案中文。
- 生产 Go/JS/CSS、Wails 绑定、前端构建产物和活动文档不得包含可运行的其他存储后端。
- `go mod tidy` 后依赖图不得包含 AWS SDK 或 Smithy。
- 双 WebDAV 测试服务器必须覆盖完整迁移、CAS 冲突、取消和断点恢复。
