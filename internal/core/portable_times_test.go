package core

import (
	"testing"
	"time"
)

func TestPortableFileTimesPreservesSourceAndRehashesPublishedFiles(t *testing.T) {
	m := SyncManifest{Version: 5, Files: []ManifestFile{
		{Path: "precise", ModifiedAt: time.Unix(1700000000, 123456789).UTC()},
		{Path: "exact", ModifiedAt: time.Unix(1700000000, 234567800).UTC()},
	}}
	m.Hash = hashManifestFiles(m.Files)
	got := portableFileTimes(m)
	if got.Files[0].ModifiedAt.Nanosecond() != 123456700 || got.Files[1] != m.Files[1] ||
		got.Hash != hashManifestFiles(got.Files) || got.Hash == m.Hash || got.Version != 5 ||
		m.Files[0].ModifiedAt.Nanosecond() != 123456789 || m.Hash != hashManifestFiles(m.Files) {
		t.Fatalf("source=%+v portable=%+v", m, got)
	}
}
