package steam

import (
	"bytes"
	"encoding/binary"
	"io/fs"
	"testing"
	"time"
)

func TestSteamAppInfoParsesV40AndV41Types(t *testing.T) {
	for _, test := range []struct {
		name    string
		version int
	}{
		{name: "v40", version: 40},
		{name: "v41", version: 41},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseAppTypes(buildAppInfoFixture(t, test.version, map[uint32]string{
				42: "game",
				84: "Tool",
			}))
			if err != nil {
				t.Fatal(err)
			}
			if got["42"] != "game" || got["84"] != "tool" {
				t.Fatalf("types = %#v", got)
			}
		})
	}
}

func TestSteamAppInfoRejectsCorruptInputs(t *testing.T) {
	valid := buildAppInfoFixture(t, 41, map[uint32]string{42: "game"})
	for _, test := range []struct {
		name string
		data []byte
	}{
		{name: "unknown magic", data: []byte{1, 2, 3, 4, 0, 0, 0, 0}},
		{name: "truncated entry", data: valid[:30]},
		{name: "string table outside file", data: corruptAppInfoStringTableOffset(valid)},
		{name: "invalid string table key", data: buildAppInfoV41InvalidKeyFixture(t)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := parseAppTypes(test.data); err == nil {
				t.Fatal("corrupt appinfo was accepted")
			}
		})
	}
}

func TestSteamAppInfoCacheUsesPathSizeAndModTime(t *testing.T) {
	now := time.Unix(100, 0)
	info := appInfoFixtureInfo{size: 100, modTime: now}
	readCalls := 0
	cache := newAppInfoCache()
	cache.stat = func(string) (fs.FileInfo, error) { return info, nil }
	cache.readFile = func(string) ([]byte, error) {
		readCalls++
		return buildAppInfoFixture(t, 40, map[uint32]string{42: "game"}), nil
	}

	for range 2 {
		got, err := cache.load("appinfo.vdf")
		if err != nil || got["42"] != "game" {
			t.Fatalf("types = %#v, err = %v", got, err)
		}
	}
	if readCalls != 1 {
		t.Fatalf("unchanged cache read %d times", readCalls)
	}

	info.modTime = now.Add(time.Second)
	if _, err := cache.load("appinfo.vdf"); err != nil {
		t.Fatal(err)
	}
	if readCalls != 2 {
		t.Fatalf("changed cache read %d times", readCalls)
	}
}

type appInfoFixtureInfo struct {
	size    int64
	modTime time.Time
}

func (i appInfoFixtureInfo) Name() string       { return "appinfo.vdf" }
func (i appInfoFixtureInfo) Size() int64        { return i.size }
func (i appInfoFixtureInfo) Mode() fs.FileMode  { return 0o644 }
func (i appInfoFixtureInfo) ModTime() time.Time { return i.modTime }
func (i appInfoFixtureInfo) IsDir() bool        { return false }
func (i appInfoFixtureInfo) Sys() any           { return nil }

func buildAppInfoFixture(t *testing.T, version int, entries map[uint32]string) []byte {
	t.Helper()
	buffer := new(bytes.Buffer)
	if version == 40 {
		writeBinary(t, buffer, uint32(0x07564428))
		writeBinary(t, buffer, uint32(1))
	} else {
		writeBinary(t, buffer, uint32(0x07564429))
		writeBinary(t, buffer, uint32(1))
		writeBinary(t, buffer, uint64(0))
	}

	for appID, appType := range entries {
		payload := new(bytes.Buffer)
		payload.WriteByte(0)
		if version == 41 {
			writeBinary(t, payload, uint32(0))
		} else {
			writeCString(payload, "common")
		}
		payload.WriteByte(1)
		if version == 41 {
			writeBinary(t, payload, uint32(1))
		} else {
			writeCString(payload, "type")
		}
		writeCString(payload, appType)
		payload.WriteByte(8)
		payload.WriteByte(8)

		writeBinary(t, buffer, appID)
		writeBinary(t, buffer, uint32(60+payload.Len()))
		buffer.Write(make([]byte, 60))
		buffer.Write(payload.Bytes())
	}
	writeBinary(t, buffer, uint32(0))

	if version == 41 {
		data := buffer.Bytes()
		binary.LittleEndian.PutUint64(data[8:16], uint64(len(data)))
		writeBinary(t, buffer, uint32(2))
		writeCString(buffer, "common")
		writeCString(buffer, "type")
	}
	return buffer.Bytes()
}

func buildAppInfoV41InvalidKeyFixture(t *testing.T) []byte {
	data := buildAppInfoFixture(t, 41, map[uint32]string{42: "game"})
	// First VDF key starts after the 16-byte file header and 68-byte app header.
	binary.LittleEndian.PutUint32(data[85:89], 99)
	return data
}

func corruptAppInfoStringTableOffset(data []byte) []byte {
	copyData := append([]byte(nil), data...)
	binary.LittleEndian.PutUint64(copyData[8:16], uint64(len(copyData)+100))
	return copyData
}

func writeCString(buffer *bytes.Buffer, value string) {
	buffer.WriteString(value)
	buffer.WriteByte(0)
}

func writeBinary(t *testing.T, buffer *bytes.Buffer, value any) {
	t.Helper()
	if err := binary.Write(buffer, binary.LittleEndian, value); err != nil {
		t.Fatal(err)
	}
}
