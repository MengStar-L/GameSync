package steam

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestSteamAppInfoV42Shard(t *testing.T) {
	v41 := buildAppInfoFixture(t, 41, map[uint32]string{42: "game"})
	kv := v41[16+68 : binary.LittleEndian.Uint64(v41[8:])-4]
	table := []byte("common\x00type\x00")
	raw := make([]byte, 44+80)
	for offset, value := range map[int]int{0: 0x0756442a, 4: 1, 12: 256, 16: 1, 20: 80, 24: 2, 28: len(table), 32: 20 + len(kv), 44: 42, 52: 20 + len(kv)} {
		binary.LittleEndian.PutUint32(raw[offset:], uint32(value))
	}
	raw = append(raw, table...)
	raw = append(raw, make([]byte, 20)...)
	raw = append(raw, kv...)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "appinfo"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "appinfo", "appinfo_2a.vdf"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := newAppInfoCache().load(filepath.Join(dir, "appinfo.vdf"))
	if err != nil || got["42"] != "game" {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, offset := range []int{16, 20, 24, 28, 32, 48, 52} {
		broken := append([]byte(nil), raw...)
		binary.LittleEndian.PutUint32(broken[offset:], 0xffffffff)
		if _, err := parseAppTypes(broken); err == nil {
			t.Fatalf("bad field %d accepted", offset)
		}
	}
}
