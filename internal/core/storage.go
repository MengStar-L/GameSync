package core

import (
	"context"
	"errors"
	"time"
)

var (
	ErrStorageHandoffChanged = errors.New("remote storage handoff changed")
	ErrRemoteCatalogChanged  = errors.New("remote catalog changed during operation; please retry")
	ErrRemoteManifestChanged = errors.New("remote manifest changed during sync; please retry")
)

// RemoteObjectInfo 按前缀列举云端对象时返回的元信息
type RemoteObjectInfo struct {
	Key          string
	Size         int64
	LastModified time.Time
}

// ObjectLister 是 ObjectStore 的可选扩展能力：按前缀列举对象。
// 云端备份列表与旧自动备份清理依赖它；WebDAV 后端实现此能力。
type ObjectLister interface {
	ListObjects(ctx context.Context, prefix string) ([]RemoteObjectInfo, error)
}

// RemoteManifestHeadLister is an optional lightweight capability used by the
// background coordinator to discover changed manifests without loading them.
type RemoteManifestHeadLister interface {
	ListRemoteManifestHeads(ctx context.Context) ([]RemoteManifestHead, error)
}

// CatalogStore 承载目录索引与游戏清单，WebDAV 使用 JSON 文件和 ETag CAS 实现。
type CatalogStore interface {
	EnsureSchema(ctx context.Context) error
	SaveRemoteCatalog(ctx context.Context, catalog RemoteCatalog, encryptedCredentials map[string]EncryptedCredentialBlob, device DeviceInfo) (int64, error)
	SaveRemoteCatalogIfRevision(ctx context.Context, catalog RemoteCatalog, encryptedCredentials map[string]EncryptedCredentialBlob, device DeviceInfo, expectedRevision int64) (int64, error)
	LoadRemoteCatalog(ctx context.Context) (RemoteCatalog, map[string]EncryptedCredentialBlob, error)
	LoadCatalogRevision(ctx context.Context) (int64, error)
	IncrementCatalogRevision(ctx context.Context) (int64, error)
	LoadStorageHandoff(ctx context.Context) (StorageHandoff, error)
	SaveStorageHandoffIfGeneration(ctx context.Context, handoff StorageHandoff, expectedGeneration int64) error
	ClearPreparedStorageHandoff(ctx context.Context, prepared StorageHandoff, previous StorageHandoff) error
	LoadRemoteManifest(ctx context.Context, gameID string) (RemoteManifestRecord, error)
	SaveRemoteManifest(ctx context.Context, record RemoteManifestRecord) error
	SaveRemoteManifestIfVersion(ctx context.Context, record RemoteManifestRecord, expectedVersion int) error
	ClearGameRecords(ctx context.Context, gameID string) error
	ValidateAccess(ctx context.Context) error
}

// PreparedStorageCatalogPublisher is deliberately separate from CatalogStore:
// ordinary catalog saves preserve committed handoffs and are rejected while a
// prepared handoff holds the target transaction lock. Migration publication is
// the only operation allowed to install a prepared handoff.
type PreparedStorageCatalogPublisher interface {
	SavePreparedRemoteCatalogIfRevision(ctx context.Context, catalog RemoteCatalog, encryptedCredentials map[string]EncryptedCredentialBlob, device DeviceInfo, expectedRevision int64) (int64, error)
}

// RevisionGuardedStorageHandoffPublisher atomically checks the source catalog
// snapshot while committing a migration handoff. A generation-only check would
// allow a newer catalog to be redirected to a target built from an older one.
type RevisionGuardedStorageHandoffPublisher interface {
	SaveStorageHandoffIfGenerationAndRevision(ctx context.Context, handoff StorageHandoff, expectedGeneration, expectedRevision int64) error
}

// ObjectStore 承载存档对象、备份 zip 和封面。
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

// WebDAV 是唯一生产存储实现，必须同时满足目录与对象契约。
var (
	_ CatalogStore                           = (*WebdavClient)(nil)
	_ PreparedStorageCatalogPublisher        = (*WebdavClient)(nil)
	_ RevisionGuardedStorageHandoffPublisher = (*WebdavClient)(nil)
	_ RemoteManifestHeadLister               = (*WebdavClient)(nil)
	_ ObjectStore                            = (*WebdavClient)(nil)
)
