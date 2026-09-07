package main

import (
	"os"
	"strings"
	"testing"
)

func TestProductionStorageWiringIsWebdavOnly(t *testing.T) {
	var combined strings.Builder
	for _, path := range []string{
		"app.go",
		"app_storage_migration.go",
		"app_background_sync.go",
		"app_sync_coordinator.go",
		"app_catalog_credentials.go",
	} {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		combined.Write(content)
	}
	source := combined.String()
	for _, forbidden := range []string{
		"CloudflareAccount",
		"ProviderCloudflare",
		"ProviderWebdav",
		"AccountProvider(",
		"NewD1Client",
		"NewR2Client",
		"VerifyCloudflareAccount",
		"NewSplitCloudflareGateway",
		"R2Bucket",
		"R2AccessKeyID",
		"R2SecretAccessKey",
		"D1DatabaseID",
		"APIToken",
		"r2cover",
	} {
		if strings.Contains(source, forbidden) {
			t.Fatalf("production storage wiring still contains %q", forbidden)
		}
	}
	for _, required := range []string{
		"core.StorageAccount",
		"core.NormalizeStorageAccount",
		"core.NewWebdavClient",
		"core.VerifyWebdavAccount",
	} {
		if !strings.Contains(source, required) {
			t.Fatalf("production storage wiring is missing %q", required)
		}
	}
}

func TestGeneratedWailsStorageBindingsAreWebdavOnly(t *testing.T) {
	var combined strings.Builder
	for _, path := range []string{
		"frontend/wailsjs/go/models.ts",
		"frontend/wailsjs/go/main/App.d.ts",
	} {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		combined.Write(content)
	}
	source := combined.String()
	for _, forbidden := range []string{
		"CloudflareAccount",
		"D1DatabaseID",
		"R2Bucket",
		"R2AccessKeyID",
		"R2SecretAccessKey",
	} {
		if strings.Contains(source, forbidden) {
			t.Fatalf("generated Wails bindings still contain %q; regenerate bindings", forbidden)
		}
	}
	for _, required := range []string{"class StorageAccount", "SaveAccount(arg1:core.StorageAccount)"} {
		if !strings.Contains(source, required) {
			t.Fatalf("generated Wails bindings are missing %q", required)
		}
	}
}
