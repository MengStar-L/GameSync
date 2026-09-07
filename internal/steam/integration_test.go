package steam

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestDiscoveryServiceWithInstalledSteam(t *testing.T) {
	root := os.Getenv("GAMESYNC_STEAM_TEST_ROOT")
	if root == "" {
		t.Skip("set GAMESYNC_STEAM_TEST_ROOT to run the read-only local Steam integration test")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	service := NewDiscoveryService()
	service.locateRoot = func() (string, error) { return root, nil }

	result, err := service.Discover(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Found || len(result.Items) == 0 {
		t.Fatalf("no installed Steam items found: %#v", result)
	}
	for _, item := range result.Items {
		installInfo, statErr := os.Stat(item.InstallDir)
		if statErr != nil || !installInfo.IsDir() {
			t.Fatalf("invalid installation directory %q: %v", item.InstallDir, statErr)
		}
		if item.CoverPath != "" {
			coverInfo, coverErr := os.Stat(item.CoverPath)
			if coverErr != nil || !coverInfo.Mode().IsRegular() {
				t.Fatalf("invalid cover path %q: %v", item.CoverPath, coverErr)
			}
		}
	}

	candidates, err := service.ListExecutableCandidates(context.Background(), result.Items[0].AppID)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) > maxExecutableCandidates {
		t.Fatalf("candidate count = %d", len(candidates))
	}
	for _, candidate := range candidates {
		if !PathWithinAssociationDirectory(candidate.Path, result.Items[0].InstallDir) {
			t.Fatalf("candidate escaped installation directory: %#v", candidate)
		}
	}
	t.Logf("discovered %d items, skipped %d manifests, classification=%t, candidates=%d", len(result.Items), result.SkippedManifests, result.ClassificationAvailable, len(candidates))
}
